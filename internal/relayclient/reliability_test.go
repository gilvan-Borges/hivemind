package relayclient

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/gilvan-Borges/HiveMind/internal/remote"
	"github.com/gilvan-Borges/HiveMind/relaywire"
)

// --- R12: um único poller de código de vínculo ---

type linkRelay struct {
	mu      sync.Mutex
	created int
	polls   map[string]int
}

func (l *linkRelay) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		l.mu.Lock()
		defer l.mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/link-codes":
			l.created++
			code := fmt.Sprintf("CODE%d", l.created)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"code": code, "expiresAt": "2030-01-01T00:00:00Z", "uri": "hivemind://link?code=" + code,
			})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/link-codes/"):
			l.polls[strings.TrimPrefix(r.URL.Path, "/api/v1/link-codes/")]++
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "pending"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

func (l *linkRelay) snapshot() map[string]int {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make(map[string]int, len(l.polls))
	for k, v := range l.polls {
		out[k] = v
	}
	return out
}

func (l *linkRelay) total() int {
	n := 0
	for _, v := range l.snapshot() {
		n += v
	}
	return n
}

func TestCreateLinkCodeKeepsSinglePoller(t *testing.T) {
	fake := &linkRelay{polls: map[string]int{}}
	ts := httptest.NewServer(fake.handler())
	defer ts.Close()

	c, err := Load(Options{ConfigPath: filepath.Join(t.TempDir(), "relay.json")})
	if err != nil {
		t.Fatal(err)
	}
	c.cfg.BaseURL = ts.URL
	c.cfg.RefreshToken = "hmr_rt_fake"
	c.access = "hmr_at_fake"
	c.accessAt = time.Now().Add(time.Hour)
	c.linkPollEvery = 10 * time.Millisecond

	var last LinkCode
	for i := 0; i < 3; i++ {
		last, err = c.CreateLinkCode(context.Background())
		if err != nil {
			t.Fatal(err)
		}
	}
	if last.Code != "CODE3" {
		t.Fatalf("código %q", last.Code)
	}
	// Dá tempo de qualquer requisição em voo dos pollers antigos terminar.
	waitUntil(t, 3*time.Second, func() bool { return fake.snapshot()["CODE3"] >= 3 })
	before := fake.snapshot()
	waitUntil(t, 3*time.Second, func() bool { return fake.snapshot()["CODE3"] >= before["CODE3"]+10 })
	after := fake.snapshot()
	for _, old := range []string{"CODE1", "CODE2"} {
		if after[old] != before[old] {
			t.Fatalf("poller antigo de %s continua vivo: %d -> %d", old, before[old], after[old])
		}
	}

	c.Stop()
	time.Sleep(50 * time.Millisecond) // requisição em voo, se houver
	stopped := fake.total()
	time.Sleep(150 * time.Millisecond)
	if got := fake.total(); got != stopped {
		t.Fatalf("polling continuou depois do Stop: %d -> %d", stopped, got)
	}
	c.mu.Lock()
	leaked := c.linkCancel != nil
	c.mu.Unlock()
	if leaked {
		t.Fatal("Stop deixou o cancel do poller guardado")
	}
}

func TestLinkPollStopsOnLogout(t *testing.T) {
	fake := &linkRelay{polls: map[string]int{}}
	ts := httptest.NewServer(fake.handler())
	defer ts.Close()

	c, err := Load(Options{ConfigPath: filepath.Join(t.TempDir(), "relay.json")})
	if err != nil {
		t.Fatal(err)
	}
	c.cfg.BaseURL = ts.URL
	c.cfg.RefreshToken = "hmr_rt_fake"
	c.access = "hmr_at_fake"
	c.accessAt = time.Now().Add(time.Hour)
	c.linkPollEvery = 10 * time.Millisecond
	if _, err := c.CreateLinkCode(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 3*time.Second, func() bool { return fake.total() >= 2 })
	if _, err := c.Logout(context.Background()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	stopped := fake.total()
	time.Sleep(150 * time.Millisecond)
	if got := fake.total(); got != stopped {
		t.Fatalf("polling continuou depois do Logout: %d -> %d", stopped, got)
	}
}

// --- R11: eventos drenados e não entregues ---

func TestFlushRequeuesUnsentEventsInOrder(t *testing.T) {
	ideKey, _ := relaywire.NewKeyPair()
	appKey, _ := relaywire.NewKeyPair()
	c := &Client{keys: ideKey, peer: appKey.Public, hasPeer: true, ring: newRing()}
	for i := 0; i < 5; i++ {
		c.ring.add(remote.StreamEvent{Type: "lane_event", Data: json.RawMessage(fmt.Sprintf(`{"n":%d}`, i))})
	}
	send := make(chan []byte, 2) // ninguém lê: o terceiro enqueue bloqueia
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.flush(ctx, send)
	}()
	waitUntil(t, 2*time.Second, func() bool { return len(send) == 2 })
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("flush não voltou depois do cancelamento")
	}
	// Um evento novo chega enquanto a sessão está fora: fica depois dos devolvidos.
	c.ring.add(remote.StreamEvent{Type: "lane_event", Data: json.RawMessage(`{"n":5}`)})
	items, _ := c.ring.drain()
	var got []string
	for _, it := range items {
		got = append(got, string(it.Data))
	}
	want := []string{`{"n":2}`, `{"n":3}`, `{"n":4}`, `{"n":5}`}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("anel depois do flush interrompido: %v, esperava %v", got, want)
	}
}

func TestFlushKeepsGapWhenNoticeCannotBeSent(t *testing.T) {
	ideKey, _ := relaywire.NewKeyPair()
	appKey, _ := relaywire.NewKeyPair()
	c := &Client{keys: ideKey, peer: appKey.Public, hasPeer: true, ring: newRing()}
	c.ring.add(remote.StreamEvent{Type: "lane_event", Data: json.RawMessage(`{"n":1}`)})
	c.ring.markGap()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.flush(ctx, make(chan []byte)) // sem buffer e sem leitor: nada sai
	items, gap := c.ring.drain()
	if !gap || len(items) != 1 {
		t.Fatalf("gap=%v itens=%d; o aviso de buraco se perdeu", gap, len(items))
	}
}

func TestRingRequeueCapsAndFlagsTruncation(t *testing.T) {
	r := newRing()
	for i := 0; i < 10; i++ {
		r.add(remote.StreamEvent{Type: "novo"})
	}
	old := make([]remote.StreamEvent, ringCap)
	for i := range old {
		old[i] = remote.StreamEvent{Type: "antigo"}
	}
	r.requeue(old)
	items, gap := r.drain()
	if len(items) != ringCap || !gap {
		t.Fatalf("len=%d gap=%v", len(items), gap)
	}
	if items[len(items)-1].Type != "novo" || items[0].Type != "antigo" {
		t.Fatalf("ordem errada: primeiro=%s último=%s", items[0].Type, items[len(items)-1].Type)
	}
}

// A sessão cai logo depois de eventos terem sido drenados do anel e escritos
// num relay que não os leu. A sessão seguinte precisa abrir com relay_gap +
// snapshot; antes ela não mandava nada e o app perdia os eventos em silêncio.
func TestSessionDeathWithUndeliveredEventsEmitsRelayGap(t *testing.T) {
	ideKey, err := relaywire.NewKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	appKey, err := relaywire.NewKeyPair()
	if err != nil {
		t.Fatal(err)
	}

	var sessions atomic.Int32
	dropFirst := make(chan struct{})
	second := make(chan *websocket.Conn, 1)
	release := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/ws" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		ctx := r.Context()
		if _, _, err := ws.Read(ctx); err != nil { // hello
			return
		}
		okBody, _ := json.Marshal(relaywire.HelloOK{E2EReady: true})
		raw, _ := json.Marshal(relaywire.Envelope{V: 1, ID: "hello", Type: relaywire.TypeHelloOK, Payload: okBody})
		if err := ws.Write(ctx, websocket.MessageText, raw); err != nil {
			return
		}
		if sessions.Add(1) == 1 {
			// Não lê mais nada e derruba a conexão: o que a IDE escreveu se perde.
			<-dropFirst
			_ = ws.CloseNow()
			return
		}
		second <- ws
		<-release
		_ = ws.CloseNow()
	}))
	defer ts.Close()
	defer close(release)

	c, err := Load(Options{
		ConfigPath: filepath.Join(t.TempDir(), "relay.json"),
		Snapshot: func() []remote.LaneSnapshot {
			return []remote.LaneSnapshot{{Workspace: "/srv/acme/app-mobile", LaneID: "lane-1"}}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	c.cfg.BaseURL = ts.URL
	c.cfg.DeviceID = "dev-1"
	c.cfg.DeviceToken = "hmr_dev_fake"
	c.cfg.Enabled = true
	c.keys = ideKey
	c.peer = appKey.Public
	c.hasPeer = true

	for i := 0; i < 8; i++ {
		c.ring.add(remote.StreamEvent{Type: "lane_event", Data: json.RawMessage(fmt.Sprintf(`{"n":%d}`, i))})
	}
	c.ensureLoop()
	t.Cleanup(c.Stop)

	ringLen := func() int {
		c.ring.mu.Lock()
		defer c.ring.mu.Unlock()
		return len(c.ring.items)
	}
	waitUntil(t, 10*time.Second, func() bool {
		return sessions.Load() == 1 && ringLen() == 0 && c.lastEventAt.Load() != 0
	})
	close(dropFirst)

	var ws *websocket.Conn
	select {
	case ws = <-second:
	case <-time.After(15 * time.Second):
		t.Fatal("a IDE não reconectou")
	}
	var first remote.StreamEvent
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, data, err := ws.Read(ctx)
		cancel()
		if err != nil {
			t.Fatalf("nenhum evento na segunda sessão (os eventos drenados sumiram em silêncio): %v", err)
		}
		var env relaywire.Envelope
		if err := json.Unmarshal(data, &env); err != nil {
			t.Fatalf("quadro inválido: %v", err)
		}
		if env.Type != relaywire.TypeEvent {
			continue
		}
		if err := appKey.OpenJSON(ideKey.Public, env.Payload, &first); err != nil {
			t.Fatalf("abrindo evento: %v", err)
		}
		break
	}
	if first.Type != "relay_gap" {
		t.Fatalf("a segunda sessão deveria abrir com relay_gap, veio %s", first.Type)
	}
	var gap struct {
		Reason string                `json:"reason"`
		Lanes  []remote.LaneSnapshot `json:"lanes"`
	}
	if err := json.Unmarshal(first.Data, &gap); err != nil || gap.Reason != "backlog_truncated" || len(gap.Lanes) != 1 || gap.Lanes[0].LaneID != "lane-1" {
		t.Fatalf("relay_gap inesperado: %s (%v)", first.Data, err)
	}
}

// readyLinkClient devolve um cliente cujo relay responde "ready" com c.mu preso:
// o poller passa da checagem de cancelamento e para na hora de adotar.
func readyLinkClient(t *testing.T) (c *Client, answered chan struct{}) {
	t.Helper()
	answered = make(chan struct{}, 1)
	var once sync.Once
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		once.Do(func() {
			c.mu.Lock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ready","deviceId":"dev-1","deviceToken":"hmr_dt_fake"}`))
			answered <- struct{}{}
		})
	}))
	t.Cleanup(ts.Close)
	c, err := Load(Options{ConfigPath: filepath.Join(t.TempDir(), "relay.json")})
	if err != nil {
		t.Fatal(err)
	}
	c.cfg.BaseURL = ts.URL
	c.cfg.RefreshToken = "hmr_rt_fake"
	c.cfg.Enabled = true
	c.access = "hmr_at_fake"
	c.accessAt = time.Now().Add(time.Hour)
	return c, answered
}

func assertNotLinked(t *testing.T, c *Client) {
	t.Helper()
	time.Sleep(30 * time.Millisecond)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cfg.DeviceToken != "" || c.started {
		t.Fatalf("a IDE foi vinculada depois do cancelamento (conexão ligada = %v)", c.started)
	}
}

func TestCancelledLinkPollDoesNotAdopt(t *testing.T) {
	c, answered := readyLinkClient(t)
	c.startLinkPoll("CODE1")
	<-answered // c.mu está preso pelo relay
	time.Sleep(100 * time.Millisecond)
	c.linkCancel()
	c.mu.Unlock()
	assertNotLinked(t, c)
}

func TestUnlinkRacingReadyLinkStaysUnlinked(t *testing.T) {
	for i := 0; i < 20; i++ {
		c, answered := readyLinkClient(t)
		c.startLinkPoll("CODE1")
		<-answered
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = c.Unlink(context.Background())
		}()
		time.Sleep(5 * time.Millisecond)
		c.mu.Unlock()
		<-done
		assertNotLinked(t, c)
	}
}
