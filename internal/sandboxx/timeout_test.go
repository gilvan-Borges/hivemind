//go:build linux || darwin

package sandboxx

import (
	"context"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"testing"
	"time"
)

// grandchildSleep é o argumento do `sleep` que o neto executa: bem além do
// timeout e incomum o bastante para ser achado pelo argv.
const grandchildSleep = "47"

// Um comando que deixa um neto vivo (segurando stdout/stderr) não pode prender
// Run além do timeout, nem deixar o neto rodando depois.
func TestRunTimeoutDoesNotWaitForGrandchildren(t *testing.T) {
	resetProbeCache()
	r := NewOSRunner()
	if probe := r.Probe(); !probe.Available {
		t.Skipf("sandbox indisponível neste host (%s): %s", probe.Mechanism, probe.Reason)
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh ausente")
	}
	script := "sleep " + grandchildSleep + " & echo neto=$!; wait"
	started := time.Now()
	res, err := r.Run(context.Background(), Options{
		Argv:    []string{sh, "-c", script},
		WorkDir: t.TempDir(),
		Timeout: time.Second,
	})
	elapsed := time.Since(started)

	m := regexp.MustCompile(`neto=(\d+)`).FindStringSubmatch(res.Stdout)
	if m == nil && runtime.GOOS == "darwin" && !res.TimedOut {
		t.Skipf("o perfil Seatbelt deste host não executou o script: err=%v stderr=%q", err, res.Stderr)
	}
	if m == nil {
		t.Fatalf("saída anterior ao timeout foi perdida: err=%v stdout=%q stderr=%q", err, res.Stdout, res.Stderr)
	}
	pid, _ := strconv.Atoi(m[1])
	defer killGrandchild(pid)

	if err == nil {
		t.Fatalf("esperado erro de timeout, veio sucesso: %+v", res)
	}
	if !res.TimedOut {
		t.Fatalf("TimedOut = false (err=%v stdout=%q stderr=%q)", err, res.Stdout, res.Stderr)
	}
	if elapsed > 8*time.Second {
		t.Fatalf("Run demorou %s com timeout de 1s: ficou preso aos pipes do neto", elapsed)
	}
	if !killsGrandchildren() {
		t.Log("host sem namespace de PID: Run retorna no prazo, mas o neto não é encerrado")
		return
	}
	deadline := time.Now().Add(5 * time.Second)
	for grandchildAlive(t, pid) {
		if time.Now().After(deadline) {
			t.Fatal("neto da sandbox continua vivo depois do timeout")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// O cancelamento do contexto do chamador segue o mesmo caminho do timeout.
func TestRunCancelReturnsPromptly(t *testing.T) {
	resetProbeCache()
	r := NewOSRunner()
	if probe := r.Probe(); !probe.Available {
		t.Skipf("sandbox indisponível neste host (%s): %s", probe.Mechanism, probe.Reason)
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh ausente")
	}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(500*time.Millisecond, cancel)
	started := time.Now()
	res, err := r.Run(ctx, Options{
		Argv:    []string{sh, "-c", "sleep " + grandchildSleep + " & wait"},
		WorkDir: t.TempDir(),
		Timeout: 30 * time.Second,
	})
	if elapsed := time.Since(started); elapsed > 8*time.Second {
		t.Fatalf("Run demorou %s depois do cancelamento", elapsed)
	}
	if err == nil {
		t.Fatalf("esperado erro após cancelamento: %+v", res)
	}
	if res.TimedOut {
		t.Fatal("cancelamento não deve ser reportado como timeout")
	}
}
