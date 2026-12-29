package idecore

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func stubGoplsLookup(t *testing.T, fn func() string) {
	t.Helper()
	prev := lookupGoplsBinary
	lookupGoplsBinary = fn
	forgetGoplsBinary()
	t.Cleanup(func() {
		lookupGoplsBinary = prev
		forgetGoplsBinary()
	})
}

// A resolução do binário rodava a cada DidChange (stat por entrada do PATH).
func TestFindGoplsBinaryIsCached(t *testing.T) {
	var lookups atomic.Int32
	stubGoplsLookup(t, func() string {
		lookups.Add(1)
		return "/opt/acme/bin/gopls"
	})
	for i := 0; i < 100; i++ {
		if got := findGoplsBinary(); got != "/opt/acme/bin/gopls" {
			t.Fatalf("binário inesperado: %q", got)
		}
	}
	if got := lookups.Load(); got != 1 {
		t.Fatalf("100 consultas fizeram %d resoluções; esperado 1", got)
	}
	forgetGoplsBinary()
	_ = findGoplsBinary()
	if got := lookups.Load(); got != 2 {
		t.Fatalf("forgetGoplsBinary deveria forçar nova resolução; total %d", got)
	}
}

// DidOpen concorrentes (restauração de sessão) subiam um gopls cada.
func TestLSPConcurrentStartsShareOneClient(t *testing.T) {
	stubGoplsLookup(t, func() string { return "/opt/acme/bin/gopls" })

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/app\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "main.go")

	var starts atomic.Int32
	release := make(chan struct{})
	m := NewLSPManager(nil)
	m.startClient = func(_ context.Context, _, modRoot, absWS string, _ func(LSPDiagnosticsEvent)) (*lspClient, error) {
		starts.Add(1)
		<-release
		return &lspClient{rootDir: modRoot, workspaceDir: absWS, alive: true}, nil
	}

	const callers = 10
	got := make([]*lspClient, callers)
	var wg sync.WaitGroup
	wg.Add(callers)
	for i := 0; i < callers; i++ {
		go func(i int) {
			defer wg.Done()
			cl, err := m.getOrStartClient(context.Background(), root, file)
			if err != nil {
				t.Errorf("getOrStartClient: %v", err)
				return
			}
			got[i] = cl
		}(i)
	}
	time.Sleep(100 * time.Millisecond) // deixa todos chegarem à partida em curso.
	close(release)
	wg.Wait()

	if n := starts.Load(); n != 1 {
		t.Fatalf("%d chamadas concorrentes subiram %d servidores; esperado 1", callers, n)
	}
	for i, cl := range got {
		if cl == nil || cl != got[0] {
			t.Fatalf("chamada %d recebeu cliente diferente", i)
		}
	}
	// Não chama CloseAll: o cliente falso não tem processo.
	m.mu.Lock()
	m.clients = map[string]*lspClient{}
	m.mu.Unlock()
}

func TestLSPStartWaiterHonoursContext(t *testing.T) {
	stubGoplsLookup(t, func() string { return "/opt/acme/bin/gopls" })
	root := t.TempDir()
	file := filepath.Join(root, "main.go")

	release := make(chan struct{})
	entered := make(chan struct{})
	m := NewLSPManager(nil)
	m.startClient = func(_ context.Context, _, modRoot, absWS string, _ func(LSPDiagnosticsEvent)) (*lspClient, error) {
		close(entered)
		<-release
		return &lspClient{rootDir: modRoot, workspaceDir: absWS, alive: true}, nil
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = m.getOrStartClient(context.Background(), root, file)
	}()
	<-entered

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := m.getOrStartClient(ctx, root, file); err == nil {
		t.Fatal("quem espera a partida deveria respeitar o cancelamento do contexto")
	}
	close(release)
	<-done
	m.mu.Lock()
	m.clients = map[string]*lspClient{}
	m.mu.Unlock()
}
