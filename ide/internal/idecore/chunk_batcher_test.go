package idecore

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

type chunkSink struct {
	mu     sync.Mutex
	chunks []string
}

func (s *chunkSink) add(c string) {
	s.mu.Lock()
	s.chunks = append(s.chunks, c)
	s.mu.Unlock()
}

func (s *chunkSink) all() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.chunks...)
}

func TestChunkBatcherKeepsOrderAndContent(t *testing.T) {
	var sink chunkSink
	b := newChunkBatcher(time.Millisecond, 256, sink.add)
	var want strings.Builder
	for i := 0; i < 5000; i++ {
		line := fmt.Sprintf("linha %d ação ✓\n", i)
		want.WriteString(line)
		b.Add(line)
		if i%500 == 0 {
			time.Sleep(3 * time.Millisecond) // deixa o prazo vencer às vezes
		}
	}
	b.Close()
	n := len(sink.all())
	if got := strings.Join(sink.all(), ""); got != want.String() {
		t.Fatal("a saída foi perdida ou chegou fora de ordem")
	}
	time.Sleep(10 * time.Millisecond)
	if len(sink.all()) != n {
		t.Fatal("houve entrega depois do Close")
	}
}

func TestChunkBatcherDeliversSparseOutput(t *testing.T) {
	got := make(chan string, 1)
	b := newChunkBatcher(5*time.Millisecond, 1<<20, func(s string) { got <- s })
	b.Add("pronto\n")
	select {
	case s := <-got:
		if s != "pronto\n" {
			t.Fatalf("chegou %q", s)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a linha ficou presa até o fim do comando")
	}
	b.Close()
}

func TestRunCommandStreamBatchesBusyOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("usa sh")
	}
	const lines = 4000
	var sink chunkSink
	out, err := RunWorkspaceCommandStream(context.Background(), t.TempDir(),
		fmt.Sprintf("i=0; while [ $i -lt %d ]; do echo linha $i; i=$((i+1)); done; printf fim", lines), sink.add)
	if err != nil || out.ExitCode != 0 {
		t.Fatalf("saída %d: %v", out.ExitCode, err)
	}
	chunks := sink.all()
	full := strings.Join(chunks, "")
	if strings.Count(full, "\n") != lines || !strings.HasSuffix(full, "fim") {
		t.Fatalf("saída incompleta: %d linhas", strings.Count(full, "\n"))
	}
	if len(chunks) > lines/10 {
		t.Fatalf("%d entregas para %d linhas", len(chunks), lines)
	}
	t.Logf("%d linhas em %d entregas", lines, len(chunks))
}
