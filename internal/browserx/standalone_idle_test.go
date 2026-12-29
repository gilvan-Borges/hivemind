package browserx

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// fakeCDP liga s a um servidor CDP falso que responde qualquer chamada depois
// de delay. Não há processo de navegador (cmd fica nil).
func fakeCDP(t *testing.T, delay time.Duration) *standaloneCDP {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		for {
			_, data, err := ws.Read(r.Context())
			if err != nil {
				return
			}
			var req cdpResponse
			_ = json.Unmarshal(data, &req)
			time.Sleep(delay)
			raw, _ := json.Marshal(map[string]any{"id": req.ID, "result": map[string]any{"result": map[string]any{"value": "texto"}}})
			if ws.Write(r.Context(), websocket.MessageText, raw) != nil {
				return
			}
		}
	}))
	t.Cleanup(ts.Close)
	conn, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(ts.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	s := &standaloneCDP{conn: conn}
	t.Cleanup(func() {
		s.mu.Lock()
		s.resetLocked()
		s.mu.Unlock()
	})
	return s
}

func (s *standaloneCDP) up() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conn != nil
}

func TestIdleBrowserIsClosed(t *testing.T) {
	s := fakeCDP(t, 0)
	s.idleAfter = 100 * time.Millisecond
	if _, err := s.execute(context.Background(), "text", nil); err != nil {
		t.Fatal(err)
	}
	if !s.up() {
		t.Fatal("fechou logo depois da chamada")
	}
	deadline := time.Now().Add(5 * time.Second)
	for s.up() {
		if time.Now().After(deadline) {
			t.Fatal("o navegador ocioso continuou no ar")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestIdleTimerDoesNotFireDuringLongCall(t *testing.T) {
	s := fakeCDP(t, 900*time.Millisecond)
	s.idleAfter = 500 * time.Millisecond
	s.mu.Lock()
	s.armIdleLocked()
	s.mu.Unlock()
	if got, err := s.execute(context.Background(), "text", nil); err != nil || got != "texto" {
		t.Fatalf("chamada longa: %q %v", got, err)
	}
	if !s.up() {
		t.Fatal("o timer armado antes da chamada fechou o navegador ao fim dela")
	}
}

// Um timer que disparou e ficou esperando o lock não pode fechar o navegador
// que acabou de ser usado de novo.
func TestStaleIdleCallbackIsIgnored(t *testing.T) {
	s := fakeCDP(t, 0)
	s.mu.Lock()
	s.armIdleLocked()
	stale := s.idleGen
	s.mu.Unlock()
	if _, err := s.execute(context.Background(), "text", nil); err != nil {
		t.Fatal(err)
	}
	s.closeIfIdle(stale)
	if !s.up() {
		t.Fatal("callback antigo fechou o navegador em uso")
	}
	s.mu.Lock()
	current := s.idleGen
	s.mu.Unlock()
	s.closeIfIdle(current)
	if s.up() {
		t.Fatal("callback válido não fechou o navegador")
	}
}

func TestConcurrentCallsWithIdleTimer(t *testing.T) {
	s := fakeCDP(t, 0)
	s.idleAfter = time.Minute
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.execute(context.Background(), "text", nil); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if !s.up() {
		t.Fatal("conexão caiu")
	}
}
