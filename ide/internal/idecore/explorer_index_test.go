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

func writeIndexFixture(t *testing.T, root string, names ...string) {
	t.Helper()
	for _, name := range names {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// Regressão: cada chamada concorrente fazia a própria varredura completa.
func TestFileIndexRefreshIsSingleFlight(t *testing.T) {
	root := t.TempDir()
	writeIndexFixture(t, root, "main.go", "pkg/util.go")

	idx := NewFileIndex()
	var walks atomic.Int32
	entered := make(chan struct{}, 64)
	release := make(chan struct{})
	idx.walkHook = func(string) {
		walks.Add(1)
		entered <- struct{}{}
		<-release
	}

	const callers = 20
	var wg sync.WaitGroup
	wg.Add(callers)
	for i := 0; i < callers; i++ {
		go func() {
			defer wg.Done()
			_ = idx.Refresh(root)
		}()
	}
	<-entered // a primeira varredura começou e está presa no hook.

	// Espera as outras 19 se pendurarem no voo em curso.
	deadline := time.Now().Add(20 * time.Second)
	for {
		idx.mu.RLock()
		fl := idx.flights[normalizeRootKey(root)]
		waiting := 0
		if fl != nil {
			waiting = fl.waiters
		}
		idx.mu.RUnlock()
		if waiting == callers-1 {
			break
		}
		if time.Now().After(deadline) {
			close(release)
			t.Fatalf("só %d de %d chamadas esperaram a varredura em curso", waiting, callers-1)
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(release)
	wg.Wait()

	if got := walks.Load(); got > 2 {
		t.Fatalf("%d chamadas concorrentes fizeram %d varreduras; esperado no máximo 2", callers, got)
	}
	if files := idx.Files(root); len(files) != 2 {
		t.Fatalf("índice deveria ter 2 arquivos, tem %v", files)
	}
}

// Regressão: uma varredura antiga que terminava depois de uma nova sobrescrevia
// o índice com dados velhos. Quem pede Refresh durante uma varredura tem de ver,
// ao voltar, o estado do disco posterior ao seu pedido.
func TestFileIndexRefreshDuringWalkSeesLaterChanges(t *testing.T) {
	root := t.TempDir()
	writeIndexFixture(t, root, "a.go")

	idx := NewFileIndex()
	var once sync.Once
	firstEntered := make(chan struct{})
	release := make(chan struct{})
	idx.walkHook = func(string) {
		blocked := false
		once.Do(func() { blocked = true })
		if blocked {
			close(firstEntered)
			<-release
		}
	}

	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		_ = idx.Refresh(root)
	}()
	<-firstEntered

	// O arquivo novo aparece enquanto a 1ª varredura está em curso.
	writeIndexFixture(t, root, "b.go")
	secondDone := make(chan struct{})
	go func() {
		defer close(secondDone)
		_ = idx.Refresh(root)
	}()
	for {
		idx.mu.RLock()
		fl := idx.flights[normalizeRootKey(root)]
		dirty := fl != nil && fl.dirty
		idx.mu.RUnlock()
		if dirty {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	close(release)
	<-firstDone
	<-secondDone

	if files := idx.Files(root); !containsPath(files, "b.go") {
		t.Fatalf("índice ficou velho: %v não contém b.go", files)
	}
}

// Invalidate absorve rajadas: muitas chamadas seguidas viram poucas varreduras.
func TestFileIndexInvalidateCoalescesBursts(t *testing.T) {
	root := t.TempDir()
	writeIndexFixture(t, root, "main.go")

	idx := NewFileIndex()
	idx.minInterval = 150 * time.Millisecond
	var walks atomic.Int32
	idx.walkHook = func(string) { walks.Add(1) }

	_ = idx.Refresh(root) // varredura inicial (1).
	for i := 0; i < 200; i++ {
		idx.Invalidate(root)
	}
	writeIndexFixture(t, root, "novo.go")

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		idx.mu.RLock()
		files := idx.byRoot[normalizeRootKey(root)]
		idx.mu.RUnlock()
		if containsPath(files, "novo.go") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if files := idx.Files(root); !containsPath(files, "novo.go") {
		t.Fatalf("Invalidate não atualizou o índice: %v", files)
	}
	if got := walks.Load(); got != 2 {
		t.Fatalf("200 Invalidate em rajada deveriam custar 1 varredura extra (2 no total), custaram %d", got)
	}
}

// Uma busca substituída tem de parar, não ler o projeto inteiro.
func TestSearchWorkspaceTextStopsWhenCanceled(t *testing.T) {
	root := t.TempDir()
	writeIndexFixture(t, root, "a.txt", "b.txt")
	idx := NewFileIndex()

	got, err := SearchWorkspaceTextContext(context.Background(), idx, root, "x", 10)
	if err != nil || len(got) != 2 {
		t.Fatalf("busca normal deveria achar 2 linhas: %v %v", got, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got, err = SearchWorkspaceTextContext(ctx, idx, root, "x", 10)
	if err != nil || len(got) != 0 {
		t.Fatalf("busca cancelada não deveria ler arquivos: %v %v", got, err)
	}
}
