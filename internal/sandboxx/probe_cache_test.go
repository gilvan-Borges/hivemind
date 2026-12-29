package sandboxx

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeProbe troca o probe da plataforma por um contador e controla o relógio.
func fakeProbe(t *testing.T, available bool) (calls *atomic.Int64, advance func(time.Duration)) {
	t.Helper()
	calls = &atomic.Int64{}
	var mu sync.Mutex
	now := time.Unix(1_700_000_000, 0)
	prevProbe, prevNow := probeFunc, probeNow
	probeFunc = func() ProbeResult {
		calls.Add(1)
		return ProbeResult{Available: available, OS: "teste", Mechanism: "falso", Reason: "probe falso"}
	}
	probeNow = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	resetProbeCache()
	t.Cleanup(func() {
		probeFunc, probeNow = prevProbe, prevNow
		resetProbeCache()
	})
	return calls, func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}
}

func TestRunReusesProbeAcrossRunners(t *testing.T) {
	calls, advance := fakeProbe(t, true)
	opts := Options{Argv: []string{"hivemind-binario-inexistente"}, WorkDir: t.TempDir(), Timeout: 5 * time.Second}
	// Os chamadores criam um runner por comando; o probe é do processo.
	for i := 0; i < 3; i++ {
		r := NewOSRunner()
		if !r.Probe().Available {
			t.Fatal("probe falso deveria estar disponível")
		}
		_, _ = r.Run(context.Background(), opts) // o executável não existe: falha rápido, depois do probe
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("probe executado %d vezes para 3 comandos, esperado 1", got)
	}
	advance(probeTTL - time.Second)
	NewOSRunner().Probe()
	if got := calls.Load(); got != 1 {
		t.Fatalf("probe refeito antes do TTL: %d", got)
	}
	advance(2 * time.Second)
	NewOSRunner().Probe()
	if got := calls.Load(); got != 2 {
		t.Fatalf("probe não foi refeito depois do TTL: %d", got)
	}
}

func TestProbeUnavailableIsRetriedSoonAndFailsClosed(t *testing.T) {
	calls, advance := fakeProbe(t, false)
	opts := Options{Argv: []string{"hivemind-binario-inexistente"}, WorkDir: t.TempDir()}
	for i := 0; i < 2; i++ {
		if _, err := NewOSRunner().Run(context.Background(), opts); !errors.Is(err, ErrSandboxUnavailable) {
			t.Fatalf("esperado ErrSandboxUnavailable, veio %v", err)
		}
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("probe executado %d vezes, esperado 1", got)
	}
	// Uma sandbox instalada depois é percebida em probeRetryTTL, não em probeTTL.
	advance(probeRetryTTL + time.Second)
	NewOSRunner().Probe()
	if got := calls.Load(); got != 2 {
		t.Fatalf("probe indisponível não foi refeito depois de %s: %d", probeRetryTTL, got)
	}
}

func TestProbeConcurrentCallersShareOneProbe(t *testing.T) {
	calls, _ := fakeProbe(t, true)
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			NewOSRunner().Probe()
		}()
	}
	wg.Wait()
	if got := calls.Load(); got != 1 {
		t.Fatalf("probe executado %d vezes para chamadas concorrentes, esperado 1", got)
	}
}
