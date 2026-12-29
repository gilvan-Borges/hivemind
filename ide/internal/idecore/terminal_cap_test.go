package idecore

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestHeadBufferKeepsOnlyTheHead(t *testing.T) {
	h := &headBuffer{limit: 10}
	for _, part := range []string{"abcd", "efgh", "ijkl", "mnop"} {
		n, err := h.Write([]byte(part))
		if err != nil || n != len(part) {
			t.Fatalf("Write deve sempre aceitar tudo (n=%d err=%v)", n, err)
		}
	}
	if got := h.String(); got != "abcdefghij" {
		t.Fatalf("esperava os 10 primeiros bytes, obtive %q", got)
	}
}

// Regressão: o modo sem streaming acumulava a saída inteira em memória.
func TestRunWorkspaceCommandCapsCapturedOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("usa utilitários POSIX")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// ~8 MB de saída; o retorno tem de ficar em ~64 KB e o comando terminar.
	out, err := RunWorkspaceCommand(ctx, t.TempDir(), "head -c 8000000 /dev/zero | tr '\\0' 'x'")
	if err != nil {
		t.Fatal(err)
	}
	if out.ExitCode != 0 {
		t.Fatalf("exit code %d", out.ExitCode)
	}
	if len(out.Output) > 64*1024+128 {
		t.Fatalf("saída devolvida com %d bytes; teto ~64 KB", len(out.Output))
	}
	if !strings.Contains(out.Output, "truncada") {
		t.Fatal("saída truncada deveria trazer o aviso de truncamento")
	}
}

func TestParseBuildProblemsStopsAtCap(t *testing.T) {
	var b strings.Builder
	for i := 1; i <= 5000; i++ {
		fmt.Fprintf(&b, "pkg/file_%d.go:%d:1: undefined: acme\n", i, i)
	}
	got := ParseBuildProblems(b.String(), t.TempDir())
	if len(got) != maxParsedProblems {
		t.Fatalf("esperava %d problemas, obtive %d", maxParsedProblems, len(got))
	}
	if got[0].Line != 1 || got[len(got)-1].Line != maxParsedProblems {
		t.Fatalf("deveria manter os primeiros problemas em ordem; primeiro=%d último=%d", got[0].Line, got[len(got)-1].Line)
	}
}
