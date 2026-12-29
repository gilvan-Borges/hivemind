package relayclient

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gilvan-Borges/HiveMind/relaywire"
)

type seenRequest struct {
	method, path, workspace, uri string
	bodyLen                      int
}

func bridgeClient(t *testing.T, h http.Handler) *Client {
	t.Helper()
	return &Client{opt: Options{Handler: h}}
}

// Entradas que faziam httptest.NewRequest entrar em pânico dentro de uma
// goroutine sem recover: o processo inteiro caía com um RPC malformado.
func TestCallBridgeNeverPanicsOnMalformedRequestLine(t *testing.T) {
	var mu sync.Mutex
	var seen []seenRequest
	c := bridgeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen = append(seen, seenRequest{
			method: r.Method, path: r.URL.Path, workspace: r.URL.Query().Get("workspace"),
			uri: r.RequestURI, bodyLen: len(body),
		})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))

	cases := []struct {
		name          string
		req           relaywire.RPCRequest
		wantStatus    int
		wantWorkspace string
	}{
		{"normal", relaywire.RPCRequest{Method: "GET", Path: "/api/v1/projects", Query: "workspace=demo"}, 200, "demo"},
		{"espaço na query", relaywire.RPCRequest{Method: "GET", Path: "/api/v1/lanes", Query: "workspace=/a b"}, 200, "/a b"},
		{"espaço antes do método", relaywire.RPCRequest{Method: " GET", Path: "/api/v1/projects"}, 200, ""},
		{"método minúsculo", relaywire.RPCRequest{Method: "get", Path: "/api/v1/projects"}, 200, ""},
		{"espaço no fim do caminho", relaywire.RPCRequest{Method: "GET", Path: "/api/v1/projects "}, 200, ""},
		{"DEL na query", relaywire.RPCRequest{Method: "GET", Path: "/api/v1/lanes", Query: "workspace=a\x7fb"}, 200, "a\x7fb"},
		{"quebra de linha na query", relaywire.RPCRequest{Method: "GET", Path: "/api/v1/lanes", Query: "workspace=a\r\nX-Evil: 1"}, 200, "a\r\nX-Evil: 1"},
		{"query embutida no caminho", relaywire.RPCRequest{Method: "GET", Path: "/api/v1/lanes?workspace=/c d"}, 200, "/c d"},
		{"DEL no caminho", relaywire.RPCRequest{Method: "GET", Path: "/api/v1/projects\x7f"}, 400, ""},
		{"DEL no método", relaywire.RPCRequest{Method: "GET\x7f", Path: "/api/v1/projects"}, 400, ""},
		{"espaço no meio do caminho", relaywire.RPCRequest{Method: "GET", Path: "/api/v1/pro jects"}, 400, ""},
		{"escape inválido na query", relaywire.RPCRequest{Method: "GET", Path: "/api/v1/lanes", Query: "workspace=%zz"}, 400, ""},
		{"rota fora da lista", relaywire.RPCRequest{Method: "GET", Path: "/api/v1/events"}, 400, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			seen = nil
			mu.Unlock()
			res := c.callBridge(context.Background(), tc.req)
			if res.Status != tc.wantStatus {
				t.Fatalf("status %d, esperava %d (%s)", res.Status, tc.wantStatus, res.Body)
			}
			if !json.Valid(res.Body) {
				t.Fatalf("corpo não é JSON: %q", res.Body)
			}
			mu.Lock()
			defer mu.Unlock()
			if tc.wantStatus != 200 {
				if len(seen) != 0 {
					t.Fatalf("requisição recusada chegou ao handler: %+v", seen)
				}
				return
			}
			if len(seen) != 1 {
				t.Fatalf("handler chamado %d vezes", len(seen))
			}
			got := seen[0]
			if got.method != http.MethodGet || got.workspace != tc.wantWorkspace {
				t.Fatalf("handler viu %+v", got)
			}
			if strings.ContainsAny(got.path, " \x7f") || strings.ContainsAny(got.uri, " \r\n\x7f") {
				t.Fatalf("linha de requisição não normalizada: %+v", got)
			}
		})
	}
}

func TestCallBridgeKeepsBodyAndPostMethod(t *testing.T) {
	var got seenRequest
	c := bridgeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = seenRequest{method: r.Method, path: r.URL.Path, bodyLen: len(body)}
		w.WriteHeader(http.StatusAccepted)
	}))
	res := c.callBridge(context.Background(), relaywire.RPCRequest{
		Method: "post", Path: "/api/v1/runs/start", Body: json.RawMessage(`{"laneId":"l1"}`),
	})
	if res.Status != http.StatusAccepted || string(res.Body) != "null" {
		t.Fatalf("resultado: %d %s", res.Status, res.Body)
	}
	if got.method != http.MethodPost || got.path != "/api/v1/runs/start" || got.bodyLen != len(`{"laneId":"l1"}`) {
		t.Fatalf("handler viu %+v", got)
	}
}

func TestCallBridgeTurnsHandlerPanicInto500(t *testing.T) {
	c := bridgeClient(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("handler quebrado")
	}))
	res := c.callBridge(context.Background(), relaywire.RPCRequest{Method: "GET", Path: "/api/v1/projects"})
	if res.Status != http.StatusInternalServerError || !json.Valid(res.Body) {
		t.Fatalf("resultado: %d %s", res.Status, res.Body)
	}
}

func TestCallBridgeCapsResponseSize(t *testing.T) {
	chunk := []byte(strings.Repeat("a", 1<<20))
	c := bridgeClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for i := 0; i < 11; i++ {
			_, _ = w.Write(chunk)
		}
	}))
	res := c.callBridge(context.Background(), relaywire.RPCRequest{Method: "GET", Path: "/api/v1/projects"})
	if res.Status != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d", res.Status)
	}
}

// Caminho completo do RPC cifrado: a entrada malformada vira um rpc_result
// (ou erro) para o app em vez de derrubar o processo.
func TestHandleRPCSurvivesMalformedAndPanickingRequests(t *testing.T) {
	ideKey, err := relaywire.NewKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	appKey, err := relaywire.NewKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	c := &Client{
		keys: ideKey, peer: appKey.Public, hasPeer: true,
		opt: Options{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("workspace") == "boom" {
				panic("handler quebrado")
			}
			_, _ = w.Write([]byte(`{"ok":true}`))
		})},
	}
	send := make(chan []byte, 4)
	call := func(seq uint64, req relaywire.RPCRequest) relaywire.RPCResult {
		t.Helper()
		req.Seq = seq
		req.IssuedAtUnix = time.Now().Unix()
		sealed, err := appKey.SealJSON(ideKey.Public, req)
		if err != nil {
			t.Fatal(err)
		}
		c.handleRPC(context.Background(), send, relaywire.Envelope{
			V: 1, ID: "rpc", Type: relaywire.TypeRPC, DeviceID: "dev-1", Enc: relaywire.EncNaClBox, Payload: sealed,
		})
		var env relaywire.Envelope
		select {
		case raw := <-send:
			if err := json.Unmarshal(raw, &env); err != nil {
				t.Fatal(err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("sem resposta ao RPC")
		}
		if env.Type != relaywire.TypeRPCResult {
			t.Fatalf("frame %s: %s", env.Type, env.Payload)
		}
		var out relaywire.RPCResult
		if err := ideKeyOpen(appKey, ideKey, env.Payload, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if res := call(1, relaywire.RPCRequest{Method: " GET", Path: "/api/v1/lanes ", Query: "workspace=/a b"}); res.Status != 200 {
		t.Fatalf("query com espaço: %d %s", res.Status, res.Body)
	}
	if res := call(2, relaywire.RPCRequest{Method: "GET", Path: "/api/v1/lanes", Query: "workspace=%zz"}); res.Status != 400 {
		t.Fatalf("query inválida: %d %s", res.Status, res.Body)
	}
	if res := call(3, relaywire.RPCRequest{Method: "GET", Path: "/api/v1/lanes", Query: "workspace=boom"}); res.Status != 500 {
		t.Fatalf("pânico do handler: %d %s", res.Status, res.Body)
	}
	if res := call(4, relaywire.RPCRequest{Method: "GET", Path: "/api/v1/lanes", Query: "workspace=demo"}); res.Status != 200 {
		t.Fatalf("requisição normal depois do pânico: %d %s", res.Status, res.Body)
	}
}

func ideKeyOpen(appKey, ideKey *relaywire.KeyPair, payload json.RawMessage, out any) error {
	return appKey.OpenJSON(ideKey.Public, payload, out)
}
