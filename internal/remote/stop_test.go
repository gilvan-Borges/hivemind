package remote

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func hubSubscribers(h *Hub) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subscribers)
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

// openSSE abre o stream como aparelho pareado e consome o evento "connected".
func openSSE(t *testing.T, base string, sess *lanSession) (*http.Response, *bufio.Reader) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, base+"/api/v1/events", bytes.NewReader(sess.seal(t, nil)))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := (&http.Client{Transport: &http.Transport{}}).Do(req)
	if err != nil {
		t.Fatalf("events: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("events deveria ser 200, veio %d", resp.StatusCode)
	}
	rd := bufio.NewReader(resp.Body)
	for {
		line, err := rd.ReadString('\n')
		if err != nil {
			t.Fatalf("lendo o primeiro evento: %v", err)
		}
		if strings.HasPrefix(line, "data: ") {
			break
		}
	}
	return resp, rd
}

// waitEOF devolve quanto tempo o stream levou para terminar.
func waitEOF(t *testing.T, rd *bufio.Reader, limit time.Duration) time.Duration {
	t.Helper()
	start := time.Now()
	done := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, rd)
		done <- err
	}()
	select {
	case <-done:
		return time.Since(start)
	case <-time.After(limit):
		t.Fatalf("o stream SSE continuou aberto depois de %s", limit)
		return 0
	}
}

// Stop só chamava Shutdown, que não interrompe handlers ativos: gastava os 3 s
// inteiros, devolvia DeadlineExceeded e o telefone continuava inscrito.
func TestStopEndsLiveSSEStreams(t *testing.T) {
	srv, hub, _, sess := newTestServer(t)
	srv.cfg.Port = freePort(t)
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Stop(context.Background()) })
	base := fmt.Sprintf("http://127.0.0.1:%d", srv.port)

	_, rd := openSSE(t, base, sess)
	if n := hubSubscribers(hub); n != 1 {
		t.Fatalf("esperava 1 assinante, veio %d", n)
	}

	start := time.Now()
	err := srv.Stop(context.Background())
	took := time.Since(start)
	if err != nil {
		t.Fatalf("Stop devolveu %v", err)
	}
	if took >= time.Second {
		t.Fatalf("Stop levou %s com um stream aberto", took)
	}
	waitEOF(t, rd, 2*time.Second)
	deadline := time.Now().Add(2 * time.Second)
	for hubSubscribers(hub) != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := hubSubscribers(hub); n != 0 {
		t.Fatalf("assinantes depois do Stop: %d", n)
	}

	// O bridge volta a subir na mesma porta (fluxo "rotacionar token").
	if err := srv.Start(); err != nil {
		t.Fatalf("Start depois do Stop: %v", err)
	}
}

// "Rotacionar token / desconectar celulares" precisa derrubar o stream de quem
// já estava conectado, mesmo sem reiniciar o servidor.
func TestRotateSessionEndsLiveSSEStreams(t *testing.T) {
	srv, hub, _, sess := newTestServer(t)
	ts := httptest.NewServer(srv.Handler())
	// Cleanup é LIFO: os corpos abertos por openSSE fecham antes de ts.Close,
	// que espera as requisições em andamento.
	t.Cleanup(ts.Close)

	_, rd := openSSE(t, ts.URL, sess)
	if n := hubSubscribers(hub); n != 1 {
		t.Fatalf("esperava 1 assinante, veio %d", n)
	}
	if _, err := srv.RotateSession(); err != nil {
		t.Fatal(err)
	}
	waitEOF(t, rd, 2*time.Second)
	deadline := time.Now().Add(2 * time.Second)
	for hubSubscribers(hub) != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := hubSubscribers(hub); n != 0 {
		t.Fatalf("assinantes depois da rotação: %d", n)
	}
}

// Um pareamento novo substitui o aparelho anterior; o stream antigo acaba e o
// do aparelho novo abre normalmente.
func TestNewPairingEndsPreviousDeviceStream(t *testing.T) {
	srv, hub, _, old := newTestServer(t)
	ts := httptest.NewServer(srv.Handler())
	// Cleanup é LIFO: os corpos abertos por openSSE fecham antes de ts.Close,
	// que espera as requisições em andamento.
	t.Cleanup(ts.Close)

	_, oldRd := openSSE(t, ts.URL, old)
	fresh := pairDevice(t, srv)
	waitEOF(t, oldRd, 2*time.Second)

	openSSE(t, ts.URL, fresh)
	deadline := time.Now().Add(2 * time.Second)
	for hubSubscribers(hub) != 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := hubSubscribers(hub); n != 1 {
		t.Fatalf("esperava só o stream do aparelho novo, veio %d", n)
	}
}
