package jev

import (
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
)

func TestSharedOutcomeLogLoadsOnceAndSharesSamples(t *testing.T) {
	path := filepath.Join(t.TempDir(), "outcomes.jsonl")
	seed := OpenOutcomeLog(path)
	work := Outcome{RepoKey: "acme/app", Class: ClassCoding, Provider: "p", Model: "m", Tier: TierMid, OK: true}
	if err := seed.Append(work); err != nil {
		t.Fatal(err)
	}

	var loads atomic.Int32
	prev := openOutcomes
	openOutcomes = func(p string) *OutcomeLog {
		loads.Add(1)
		return OpenOutcomeLog(p)
	}
	defer func() { openOutcomes = prev }()

	logs := make([]*OutcomeLog, 8)
	var wg sync.WaitGroup
	for i := range logs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			logs[i] = SharedOutcomeLog(path)
		}()
	}
	wg.Wait()
	if n := loads.Load(); n != 1 {
		t.Fatalf("o arquivo foi carregado %d vezes", n)
	}
	if err := logs[0].Append(work); err != nil {
		t.Fatal(err)
	}
	for i, l := range logs {
		snap := l.Snapshot("acme/app")
		if snap == nil || snap.rates[catalogKey("p", "m")].n != 2 {
			t.Fatalf("log %d não vê a amostra gravada pelo outro: %+v", i, snap)
		}
	}
	if OpenOutcomeLog(path) == logs[0] {
		t.Fatal("OpenOutcomeLog deveria continuar independente")
	}
	if SharedOutcomeLog(filepath.Join(t.TempDir(), "outcomes.jsonl")) == logs[0] {
		t.Fatal("caminhos diferentes compartilharam o log")
	}
}

func BenchmarkOutcomeLogOpen(b *testing.B) {
	path := filepath.Join(b.TempDir(), "outcomes.jsonl")
	l := OpenOutcomeLog(path)
	for i := 0; i < 500; i++ {
		_ = l.Append(Outcome{RepoKey: "acme/app", Class: ClassCoding, Provider: "p", Model: "m", OK: true})
	}
	b.Run("independente", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			OpenOutcomeLog(path)
		}
	})
	b.Run("compartilhado", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			SharedOutcomeLog(path)
		}
	})
}
