package jev

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newTestHealthStore(t *testing.T) (*HealthStore, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "health.json")
	return NewHealthStore(path, DefaultPolicy().Cooldown), path
}

// Spec 06 §4: "Simulação de cancelamento/400 durante probe half_open libera o
// slot imediatamente sem travar o provedor."
func TestHalfOpenLeaseReleasesOnPolicyErrorAndCancel(t *testing.T) {
	hs, _ := newTestHealthStore(t)
	hs.nowFn = func() time.Time { return time.Now() }

	// Open the provider circuit (auth is provider-scoped) and let the window
	// expire -> half-open.
	hs.RecordFailure("provA", "", ErrClassAuth, time.Time{})
	hs.mu.Lock()
	rec := hs.state.Providers["prova"]
	rec.Until = hs.nowFn().Add(-time.Second)
	advanceLazyState(&rec.circuitRecord, hs.nowFn())
	hs.mu.Unlock()
	if rec.Circuit != CircuitHalfOpen {
		t.Fatalf("expected half-open, got %s", rec.Circuit)
	}

	// First probe claims the slot.
	if !hs.TryAcquireHalfOpen("provA", "") {
		t.Fatal("first probe must acquire the half-open slot")
	}
	// A concurrent second probe is blocked while the lease is held.
	if hs.TryAcquireHalfOpen("provA", "") {
		t.Fatal("second probe must be blocked while the lease is held")
	}

	// Probe fails with ErrClassPolicy (400/cancel): no RecordFailure happens,
	// but ReleaseHalfOpen must free the slot for the next probe.
	hs.ReleaseHalfOpen("provA", "")
	if !hs.TryAcquireHalfOpen("provA", "") {
		t.Fatal("slot must be free after ReleaseHalfOpen on a policy-class failure")
	}
	// Return the slot before the model-scoped section (the model probe claims
	// the provider lease first).
	hs.ReleaseHalfOpen("provA", "")

	// The same guarantee must hold for the model-scoped slot.
	hs.mu.Lock()
	mr := hs.state.Models[catalogKey("provA", "model-x")]
	if mr == nil {
		mr = hs.ensureModelLocked("provA", "model-x")
	}
	mr.Circuit = CircuitHalfOpen
	mr.Until = time.Time{}
	hs.mu.Unlock()
	if !hs.TryAcquireHalfOpen("provA", "model-x") {
		t.Fatal("model probe must acquire")
	}
	if hs.TryAcquireHalfOpen("provA", "model-x") {
		t.Fatal("concurrent model probe must be blocked")
	}
	hs.ReleaseHalfOpen("provA", "model-x")
	if !hs.TryAcquireHalfOpen("provA", "model-x") {
		t.Fatal("model slot must be free after release")
	}
}

// A probe that dies without releasing self-heals after the TTL instead of
// wedging the provider in half_open forever (the old HalfOpenInFlight bug).
func TestHalfOpenLeaseSelfHealsAfterTTL(t *testing.T) {
	hs, _ := newTestHealthStore(t)
	base := time.Now()
	hs.nowFn = func() time.Time { return base }

	hs.RecordFailure("provB", "", ErrClassRateLimit, time.Time{})
	hs.mu.Lock()
	rec := hs.state.Providers["provb"]
	rec.Until = base.Add(-time.Second)
	advanceLazyState(&rec.circuitRecord, base)
	hs.mu.Unlock()

	if !hs.TryAcquireHalfOpen("provB", "") {
		t.Fatal("probe must acquire")
	}
	// Probe never reports back (crash/panic path). Advance past the TTL.
	hs.nowFn = func() time.Time { return base.Add(halfOpenLeaseTTL + time.Second) }
	if !hs.TryAcquireHalfOpen("provB", "") {
		t.Fatal("lease must self-release after the TTL")
	}
}

// Summary is a read: unknown providers must not be inserted into state.
func TestSummaryDoesNotInsertProviderRecords(t *testing.T) {
	hs, _ := newTestHealthStore(t)
	views := hs.Summary(Policy{}, map[string]bool{"never-seen": true, "agy": true})
	found := map[string]string{}
	for _, v := range views {
		found[v.Provider] = v.State
	}
	if found["never-seen"] != string(CircuitClosed) {
		t.Fatalf("unknown provider must render closed, got %q", found["never-seen"])
	}
	hs.mu.Lock()
	n := len(hs.state.Providers)
	hs.mu.Unlock()
	if n != 0 {
		t.Fatalf("Summary must not insert records, got %d", n)
	}
}

// RecordSpend debounce: many calls in the same window write the file once.
func TestRecordSpendDebounces(t *testing.T) {
	hs, path := newTestHealthStore(t)
	base := time.Now()
	hs.nowFn = func() time.Time { return base }
	var tail []func()
	hs.afterFunc = func(d time.Duration, fn func()) *time.Timer {
		if d <= 0 || d > recordSpendDebounce {
			t.Errorf("atraso do flush: %s", d)
		}
		tail = append(tail, fn)
		return time.NewTimer(time.Hour)
	}

	countWrites := func() int {
		data, err := os.ReadFile(path)
		if err != nil {
			return 0
		}
		var parsed struct {
			Providers map[string]struct {
				DailySpentMicro int64 `json:"dailySpentMicroUsd"`
			} `json:"providers"`
		}
		if json.Unmarshal(data, &parsed) != nil {
			return 0
		}
		return int(parsed.Providers["or"].DailySpentMicro)
	}

	// Conta gravações pela identidade do arquivo: cada save troca o inode.
	writes := 0
	var last os.FileInfo
	for i := 0; i < 20; i++ {
		hs.RecordSpend("or", 100)
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if last == nil || !os.SameFile(last, st) {
			writes++
			last = st
		}
	}
	if writes != 1 {
		t.Fatalf("20 registros no mesmo instante gravaram %d vezes, queria 1", writes)
	}
	if got := countWrites(); got != 100 {
		t.Fatalf("disk after burst: %d", got)
	}
	// Sem nenhuma chamada nova, o resto vai para o disco no fim da janela.
	if len(tail) != 1 {
		t.Fatalf("flush pendente armado %d vezes", len(tail))
	}
	tail[0]()
	if got := countWrites(); got != 2000 {
		t.Fatalf("o resto da rajada não foi gravado: %d", got)
	}
	// Advancing past the debounce flushes the pending delta.
	hs.nowFn = func() time.Time { return base.Add(2*recordSpendDebounce + time.Second) }
	hs.RecordSpend("or", 50)
	if got := countWrites(); got != 2050 {
		t.Fatalf("pending spend must flush after the debounce window, got %d", got)
	}
}

// O timer de verdade grava o resto sem nenhuma chamada nova.
func TestRecordSpendTailFlushesByItself(t *testing.T) {
	hs, path := newTestHealthStore(t)
	hs.mu.Lock()
	hs.afterFunc = func(_ time.Duration, fn func()) *time.Timer { return time.AfterFunc(20*time.Millisecond, fn) }
	hs.mu.Unlock()
	hs.RecordSpend("or", 100)
	hs.RecordSpend("or", 7)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if data, err := os.ReadFile(path); err == nil && strings.Contains(string(data), `"dailySpentMicroUsd": 107`) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("o gasto pendente nunca chegou ao disco")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Cross-process merge: records only another process wrote survive our save.
func TestSaveAdoptsUnknownDiskRecords(t *testing.T) {
	hs, path := newTestHealthStore(t)

	// Another process wrote a record we have never seen.
	foreign := healthFile{
		Version: 1,
		Providers: map[string]*providerStateRecord{
			"foreignprov": {circuitRecord: circuitRecord{Circuit: CircuitOpen, Reason: "quota"}, DailyDate: time.Now().UTC().Format("2006-01-02"), QuotaRemainingPct: -1},
		},
		Models: map[string]*circuitRecord{
			catalogKey("foreignprov", "m1"): {Circuit: CircuitOpen, Reason: "rate_limit"},
		},
	}
	raw, _ := json.Marshal(foreign)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	hs.RecordFailure("ownprov", "", ErrClassRateLimit, time.Time{})

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var merged healthFile
	if err := json.Unmarshal(data, &merged); err != nil {
		t.Fatal(err)
	}
	if merged.Providers["foreignprov"] == nil || merged.Providers["foreignprov"].Circuit != CircuitOpen {
		t.Fatal("foreign provider record was lost by our save")
	}
	if merged.Providers["ownprov"] == nil {
		t.Fatal("own provider record missing after save")
	}
	if merged.Models[catalogKey("ownprov", "")] == nil || merged.Models[catalogKey("ownprov", "")].Circuit != CircuitOpen {
		t.Fatal("own rate-limit model circuit missing after save")
	}
	if merged.Models[catalogKey("foreignprov", "m1")] == nil {
		t.Fatal("foreign model record was lost by our save")
	}
}

var _ = errors.New
