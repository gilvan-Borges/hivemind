package modelx

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/gilvan-Borges/HiveMind/internal/jev"
)

func TestProbeProviderRecovery_AgySingleGroupExhaustedOrPoolHealthy(t *testing.T) {
	tmp := t.TempDir()
	hs := jev.NewHealthStore(filepath.Join(tmp, "health.json"), jev.CooldownConfig{
		Quota:     "15m",
		RateLimit: "2m",
		Outage:    "1m",
	})

	// Seed an open quota circuit on agy, simulating legacy minRem=0 behavior.
	hs.UpdateQuotaProbe("agy", 0, time.Now().Add(2*time.Hour), nil)

	prevFetch := fetchAgyUsageFn
	fetchAgyUsageFn = func(context.Context) AgyQuota {
		return AgyQuota{
			Available: true,
			Groups: []AgyQuotaGroup{
				{Name: "Claude", Buckets: []AgyQuotaBucket{{Window: "5h", RemainingPercent: 0}}},
				{Name: "Gemini", Buckets: []AgyQuotaBucket{{Window: "5h", RemainingPercent: 85}}},
			},
		}
	}
	t.Cleanup(func() { fetchAgyUsageFn = prevFetch })

	ProbeProviderRecovery(context.Background(), hs, "agy")
	snap := hs.Snapshot(map[string]bool{"agy": true}, nil)
	if snap.Circuits["agy"].Circuit != jev.CircuitClosed {
		t.Fatalf("expected agy circuit closed when Gemini group still has 85%% quota, got %+v", snap.Circuits["agy"])
	}

	// Now simulate ALL groups on the active account at 0%, but two healthy reserve profiles exist.
	// Use AuthMode="env" so the test is OS-independent (vault DPAPI is Windows-only).
	accountPoolMu.Lock()
	accountPoolLoaded = true
	accountPoolState = accountPoolHealthFile{
		Version: 1,
		Slots:   map[string]accountModelSlotState{},
	}
	accountPoolMu.Unlock()

	origProfilesPathFn := profilesFilePathFn
	profilesFilePathFn = func() (string, error) {
		return filepath.Join(tmp, "provider-profiles.json"), nil
	}
	t.Cleanup(func() { profilesFilePathFn = origProfilesPathFn })

	profilesMu.Lock()
	_ = saveProfilesLocked(storedProfilesFile{
		Profiles: []ProviderProfile{
			{ID: "agy-acc1", Provider: "agy", Name: "Conta 1", AuthMode: "env", Env: map[string]string{"AGY_PROFILE": "acc1"}, IsDefault: true},
			{ID: "agy-acc2", Provider: "agy", Name: "Conta 2", AuthMode: "env", Env: map[string]string{"AGY_PROFILE": "acc2"}},
		},
	})
	profilesMu.Unlock()

	hs.UpdateQuotaProbe("agy", 0, time.Now().Add(2*time.Hour), nil)
	fetchAgyUsageFn = func(context.Context) AgyQuota {
		return AgyQuota{
			Available: true,
			Groups: []AgyQuotaGroup{
				{Name: "Claude", Buckets: []AgyQuotaBucket{{Window: "5h", RemainingPercent: 0}}},
				{Name: "Gemini", Buckets: []AgyQuotaBucket{{Window: "5h", RemainingPercent: 0}}},
			},
		}
	}

	ProbeProviderRecovery(context.Background(), hs, "agy")
	snap2 := hs.Snapshot(map[string]bool{"agy": true}, nil)
	if snap2.Circuits["agy"].Circuit != jev.CircuitClosed {
		t.Fatalf("expected agy circuit closed when multi-account pool still has reserve accounts, got %+v", snap2.Circuits["agy"])
	}
}

// O monitor periódico sondava a cota (lançando o CLI do agy) a cada tick.
func TestSelectProbeTargetsThrottlesHealthyQuotaProbes(t *testing.T) {
	now := time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)
	creds := map[string]bool{"agy": true, "opencode": true}
	last := map[string]time.Time{}

	// Primeira passada: nada foi sondado ainda, tudo com credencial entra.
	got := selectProbeTargets(nil, creds, last, now, backgroundQuotaProbeEvery)
	if !got["agy"] || !got["opencode"] || got["typesafe"] {
		t.Fatalf("primeira passada deveria sondar agy e opencode (sem typesafe): %v", got)
	}
	for p := range got {
		last[p] = now
	}

	// Ticks seguintes dentro do intervalo: nenhuma sonda de cota.
	for i := 1; i <= 4; i++ {
		tick := now.Add(time.Duration(i) * time.Minute)
		if got := selectProbeTargets(nil, creds, last, tick, backgroundQuotaProbeEvery); len(got) != 0 {
			t.Fatalf("tick +%dmin não deveria sondar provedores saudáveis: %v", i, got)
		}
	}

	// Circuito aberto: sondado em todo tick, independente do intervalo.
	open := map[string]bool{"agy": true}
	got = selectProbeTargets(open, creds, last, now.Add(time.Minute), backgroundQuotaProbeEvery)
	if !got["agy"] || got["opencode"] {
		t.Fatalf("circuito aberto deve ser sondado sempre, e só ele: %v", got)
	}

	// Passado o intervalo, a cota volta a ser sondada.
	got = selectProbeTargets(nil, creds, last, now.Add(backgroundQuotaProbeEvery), backgroundQuotaProbeEvery)
	if !got["agy"] || !got["opencode"] {
		t.Fatalf("após o intervalo a cota deveria ser sondada de novo: %v", got)
	}

	// Sonda sob demanda (intervalo 0): sempre tudo.
	got = selectProbeTargets(nil, creds, last, now.Add(time.Second), 0)
	if !got["agy"] || !got["opencode"] {
		t.Fatalf("sonda sob demanda deve consultar tudo: %v", got)
	}
}
