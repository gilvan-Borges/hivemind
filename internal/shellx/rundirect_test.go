package shellx

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"
)

// TestRunDirectNoisyHelper não é um teste: é o processo filho tagarela de
// TestRunDirectBoundsCapturedOutput.
func TestRunDirectNoisyHelper(t *testing.T) {
	if os.Getenv("HIVEMIND_TEST_NOISY_CHILD") != "1" {
		t.Skip("processo auxiliar")
	}
	chunk := strings.Repeat("x", 64<<10)
	for i := 0; i < 80; i++ { // 5 MiB por fluxo
		_, _ = io.WriteString(os.Stdout, chunk)
		_, _ = io.WriteString(os.Stderr, chunk)
	}
	os.Exit(3)
}

func TestRunDirectBoundsCapturedOutput(t *testing.T) {
	t.Setenv("HIVEMIND_TEST_NOISY_CHILD", "1")
	stdout, stderr, code, err := RunDirect(context.Background(), "", []string{os.Args[0], "-test.run=^TestRunDirectNoisyHelper$"})
	if err == nil || code != 3 {
		t.Fatalf("código de saída = %d, err = %v; esperado 3 com erro", code, err)
	}
	for name, out := range map[string]string{"stdout": stdout, "stderr": stderr} {
		if len(out) < maxCapturedOutput || len(out) > maxCapturedOutput+256 {
			t.Errorf("%s com %d bytes; teto é %d", name, len(out), maxCapturedOutput)
		}
		if !strings.Contains(out, "excedeu o limite de captura") {
			t.Errorf("%s truncado sem aviso", name)
		}
	}
}
