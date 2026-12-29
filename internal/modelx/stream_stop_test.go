//go:build !windows

package modelx

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"google.golang.org/adk/v2/model"
)

// writeFakeStreamCLI grava um script que faz o papel do CLI de streaming.
func writeFakeStreamCLI(t *testing.T, dir, body string) string {
	t.Helper()
	path := filepath.Join(dir, "fake-agy-stream.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func waitProcessGone(t *testing.T, pidFile string) {
	t.Helper()
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("o CLI falso não gravou o PID: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		t.Fatalf("PID inválido %q", raw)
	}
	deadline := time.Now().Add(3 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("processo %d do CLI continua vivo depois que o consumidor parou", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Quando o consumidor para de ler, o CLI tem de ser encerrado na hora: antes
// ele seguia gerando, travava com o pipe cheio e o Wait só voltava no timeout.
func TestInvokeAgyStreamKillsChildWhenConsumerStops(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	// NDJSON sem fim: enche o pipe se ninguém ler.
	bin := writeFakeStreamCLI(t, dir, `echo $$ > "`+pidFile+`"
cat > /dev/null
while :; do
  echo '{"event":"step_update","step_update":{"text_delta":"olá mundo, linha de teste repetida para encher o pipe"}}'
done
`)
	// Sem a correção a chamada só volta neste prazo.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	lines := 0
	started := time.Now()
	_, code, err := invokeAgyStreamWithEnv(ctx, bin, dir, nil, "prompt de teste", nil, false, func(string) bool {
		lines++
		return false // para no primeiro delta
	})
	elapsed := time.Since(started)
	if elapsed > 5*time.Second {
		t.Fatalf("invokeAgyStreamWithEnv levou %s depois que o consumidor parou", elapsed)
	}
	if lines != 1 {
		t.Fatalf("handler chamado %d vezes, esperado 1", lines)
	}
	if err != nil || code != -1 {
		t.Fatalf("parada pelo consumidor deve devolver (-1, nil); veio (%d, %v)", code, err)
	}
	if ctx.Err() != nil {
		t.Fatal("o contexto do chamador não pode ser cancelado pela parada")
	}
	waitProcessGone(t, pidFile)
}

// O filho escreve sem ler o prompt: com o stdin também cheio, a parada tem de
// destravar a escrita do prompt.
func TestInvokeAgyStreamStopUnblocksPendingStdin(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	bin := writeFakeStreamCLI(t, dir, `echo $$ > "`+pidFile+`"
while :; do
  echo '{"event":"step_update","step_update":{"text_delta":"linha de teste"}}'
done
`)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	started := time.Now()
	_, code, err := invokeAgyStreamWithEnv(ctx, bin, dir, nil, strings.Repeat("p", 1<<20), nil, false, func(string) bool { return false })
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("parada levou %s com o prompt ainda sendo escrito", elapsed)
	}
	if err != nil || code != -1 {
		t.Fatalf("parada pelo consumidor deve devolver (-1, nil); veio (%d, %v)", code, err)
	}
	waitProcessGone(t, pidFile)
}

// O mesmo pelo caminho público: o consumidor do iterador sai no primeiro delta.
func TestAgyStreamStopsProcessWhenConsumerBreaks(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	bin := writeFakeStreamCLI(t, dir, `echo $$ > "`+pidFile+`"
cat > /dev/null
while :; do
  echo '{"event":"step_update","step_update":{"text_delta":"{\"text\":\"olá mundo, linha de teste repetida para encher o pipe"}}'
done
`)
	llm := &Agy{Bin: bin, Dir: dir, Timeout: 20 * time.Second}
	started := time.Now()
	got := 0
	for resp, err := range llm.GenerateContent(context.Background(), &model.LLMRequest{
		Contents: contentsFromText("diga olá"),
	}, true) {
		if err != nil {
			t.Fatalf("erro inesperado: %v", err)
		}
		if resp != nil && resp.Partial {
			got++
			break
		}
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("stream levou %s para encerrar depois do break", elapsed)
	}
	if got != 1 {
		t.Fatalf("nenhum delta parcial recebido antes do break")
	}
	waitProcessGone(t, pidFile)
}

// Um cancelamento durante a espera entre tentativas não inicia outro processo.
func TestAgyStreamRetryStopsWhenContextCancelled(t *testing.T) {
	dir := t.TempDir()
	counter := filepath.Join(dir, "execucoes")
	bin := writeFakeStreamCLI(t, dir, `echo x >> "`+counter+`"
cat > /dev/null
echo "Error: empty conversation id" >&2
exit 1
`)
	llm := &Agy{Bin: bin, Dir: dir, Timeout: 20 * time.Second}
	ctx, cancel := context.WithCancel(context.Background())
	// A primeira espera entre tentativas dura 1,5 s; cancela no meio dela.
	time.AfterFunc(600*time.Millisecond, cancel)

	started := time.Now()
	var lastErr error
	for _, err := range llm.GenerateContent(ctx, &model.LLMRequest{Contents: contentsFromText("diga olá")}, true) {
		if err != nil {
			lastErr = err
		}
	}
	if elapsed := time.Since(started); elapsed > 1400*time.Millisecond {
		t.Fatalf("cancelamento não interrompeu a espera entre tentativas: %s", elapsed)
	}
	if lastErr == nil {
		t.Fatal("esperado erro depois do cancelamento")
	}
	// Dá tempo de uma tentativa indevida aparecer antes de contar.
	time.Sleep(300 * time.Millisecond)
	raw, err := os.ReadFile(counter)
	if err != nil {
		t.Fatal(err)
	}
	if runs := strings.Count(string(raw), "x"); runs != 1 {
		t.Fatalf("CLI executado %d vezes; depois do cancelamento não pode haver nova tentativa", runs)
	}
}
