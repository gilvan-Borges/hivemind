package relay

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/gilvan-Borges/HiveMind/relaywire"
)

// stalledSocket devolve o lado servidor de um WebSocket cujo cliente nunca lê,
// nem para responder ao handshake de fechamento.
func stalledSocket(t *testing.T) *websocket.Conn {
	t.Helper()
	got := make(chan *websocket.Conn, 1)
	hold := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		got <- ws
		<-hold
	}))
	peer, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(ts.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = peer.CloseNow()
		close(hold)
		ts.Close()
	})
	return <-got
}

// Um app travado era fechado com o lock da lane na mão, e o handshake de
// fechamento congelava a IDE e os outros apps por 5 a 10 s.
func TestStalledAppDoesNotFreezeTheLane(t *testing.T) {
	hub := NewHub(0)
	ide := newConn(stalledSocket(t), relaywire.RoleIDE, "acct", "dev", "")
	slow := newConn(stalledSocket(t), relaywire.RoleApp, "acct", "dev", "s1")
	healthy := newConn(stalledSocket(t), relaywire.RoleApp, "acct", "dev", "s2")
	for _, c := range []*clientConn{ide, slow, healthy} {
		if err := hub.Attach(c); err != nil {
			t.Fatal(err)
		}
	}
	const total = 100 // bem acima dos 32 lugares da fila de envio
	start := time.Now()
	for i := 0; i < total; i++ {
		hub.ForwardToApps("dev", []byte("x"))
		select {
		case <-healthy.send:
		case <-time.After(time.Second):
			t.Fatalf("o app saudável não recebeu o quadro %d", i)
		}
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("encaminhar com um app travado levou %s", took)
	}
	if !slow.isClosed() || healthy.isClosed() {
		t.Fatalf("lento fechado=%v, saudável fechado=%v", slow.isClosed(), healthy.isClosed())
	}

	start = time.Now()
	hub.KickDevice("dev")
	if took := time.Since(start); took > time.Second {
		t.Fatalf("KickDevice levou %s", took)
	}
	if !ide.isClosed() || !healthy.isClosed() {
		t.Fatal("KickDevice deixou conexão aberta")
	}
}

func createIDE(t *testing.T, base, access string) (id, token string, key *relaywire.KeyPair) {
	t.Helper()
	key, err := relaywire.NewKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	var created struct {
		DeviceToken string `json:"deviceToken"`
		Device      struct {
			ID string `json:"id"`
		} `json:"device"`
	}
	if res := doJSON(t, http.MethodPost, base+"/api/v1/devices", access, map[string]string{
		"name": "pc-teste", "publicKey": key.PublicB64(),
	}, &created); res.StatusCode != http.StatusCreated {
		t.Fatal(res.Status)
	}
	return created.Device.ID, created.DeviceToken, key
}

func TestOversizedUnauthenticatedHelloIsRejected(t *testing.T) {
	ts, _ := newTestServer(t)
	c := dial(t, ts.URL, relaywire.TokenAccessPrefix+"fake")
	pad, _ := json.Marshal(map[string]string{"publicKey": strings.Repeat("A", 1<<20)})
	raw, _ := json.Marshal(relaywire.Envelope{V: 1, ID: "x", Type: relaywire.TypeHello, Role: relaywire.RoleApp, DeviceID: "dev", Payload: pad})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// A escrita pode falhar no meio: o relay fecha assim que passa do teto.
	_ = c.Write(ctx, websocket.MessageText, raw)
	_, data, err := c.Read(ctx)
	if err == nil {
		t.Fatalf("o relay leu o hello inteiro e respondeu %s", data)
	}
	if ctx.Err() != nil {
		t.Fatal("o relay não fechou o socket")
	}
}

func TestFrameLimitRisesAfterHello(t *testing.T) {
	ts, _ := newTestServer(t)
	owner := login(t, ts.URL, "owner@example.com", "senha-inicial-ok")
	id, token, key := createIDE(t, ts.URL, owner.AccessToken)

	payload, _ := json.Marshal(relaywire.Hello{ResumeAfter: 1 << 62, PublicKey: key.PublicB64()})
	hello := relaywire.Envelope{V: 1, ID: "ide", Type: relaywire.TypeHello, Role: relaywire.RoleIDE, DeviceID: id, Payload: payload}
	if raw, _ := json.Marshal(hello); len(raw)*16 > maxHelloFrame {
		t.Fatalf("hello real tem %d bytes; o teto de %d ficou apertado", len(raw), maxHelloFrame)
	}
	ide := dial(t, ts.URL, token)
	writeEnv(t, ide, hello)
	readEnv(t, ide, relaywire.TypeHelloOK)

	// Autenticado, um quadro grande volta a passar (aqui, recusado só pelo tipo).
	big, _ := json.Marshal(strings.Repeat("A", 1<<20))
	writeEnv(t, ide, relaywire.Envelope{Type: "desconhecido", ID: "big", DeviceID: id, Payload: big})
	if got := readEnv(t, ide, relaywire.TypeError); got.ID != "big" {
		t.Fatalf("resposta inesperada: %+v", got)
	}
}

// Depois do kick o par pode ignorar o handshake de fechamento e continuar
// escrevendo; nada disso pode ser roteado.
func TestKickedSocketStopsRouting(t *testing.T) {
	store, err := Open(t.TempDir() + "/relay.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if _, err := store.CreateAccount("owner@example.com", "senha-inicial-ok", "owner", testArgon()); err != nil {
		t.Fatal(err)
	}
	srv, err := New(store, Options{Argon: testArgon(), Limits: testLimits(), PublicURL: "https://relay.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	owner := login(t, ts.URL, "owner@example.com", "senha-inicial-ok")
	id, token, ideKey := createIDE(t, ts.URL, owner.AccessToken)
	appKey, err := relaywire.NewKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	if res := doJSON(t, http.MethodPost, ts.URL+"/api/v1/devices/"+id+"/peer-key", owner.AccessToken, map[string]string{
		"publicKey": appKey.PublicB64(),
	}, nil); res.StatusCode != http.StatusOK {
		t.Fatal(res.Status)
	}
	ide := dial(t, ts.URL, token)
	writeEnv(t, ide, relaywire.Envelope{Type: relaywire.TypeHello, Role: relaywire.RoleIDE, DeviceID: id, ID: "ide"})
	readEnv(t, ide, relaywire.TypeHelloOK)

	srv.hub.KickDevice(id)
	// O cliente não lê (logo não responde ao fechamento) e manda um evento válido.
	raw, _ := json.Marshal(relaywire.Envelope{
		V: 1, ID: "ev", Type: relaywire.TypeEvent, DeviceID: id, Enc: relaywire.EncNaClBox,
		Payload: seal(t, ideKey, appKey.Public, map[string]string{"n": "1"}),
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = ide.Write(ctx, websocket.MessageText, raw)
	time.Sleep(300 * time.Millisecond)
	evs, err := store.EventsAfter(id, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 0 {
		t.Fatalf("o relay roteou %d evento(s) de uma conexão expulsa", len(evs))
	}
}
