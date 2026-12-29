package jev

import (
	"os"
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

func sharedCount(path string) int {
	snap := SharedOutcomeLog(path).Snapshot("acme/app")
	if snap == nil {
		return 0
	}
	return snap.rates[catalogKey("p", "m")].n
}

// Outro processo (CLI, serve) grava no mesmo arquivo com a IDE aberta.
func TestSharedOutcomeLogSeesOtherProcesses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "outcomes.jsonl")
	work := Outcome{RepoKey: "acme/app", Class: ClassCoding, Provider: "p", Model: "m", Tier: TierMid, OK: true}
	add := func(l *OutcomeLog) {
		t.Helper()
		if err := l.Append(work); err != nil {
			t.Fatal(err)
		}
	}
	want := func(n int) {
		t.Helper()
		if got := sharedCount(path); got != n {
			t.Fatalf("amostras visíveis = %d, esperado %d", got, n)
		}
	}
	ide := SharedOutcomeLog(path)
	want(0)
	cli := OpenOutcomeLog(path)
	add(cli)
	want(1)
	want(1) // reler não duplica
	add(ide)
	add(cli)
	add(ide) // grava com linha alheia ainda não lida
	want(4)

	// O outro processo rotaciona o arquivo.
	cli.maxBytes = 1
	add(cli)
	want(5)
	cli.maxBytes = OutcomesMaxBytes
	add(cli)
	want(6)

	// Este processo rotaciona: nada se perde nem é contado duas vezes. O
	// arquivo .1 anterior é descartado do disco, mas segue na memória.
	ide.maxBytes = 1
	add(ide)
	ide.maxBytes = OutcomesMaxBytes
	want(7)
	add(cli)
	want(8)
}

func TestOutcomeLogSurvivesTruncatedLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "outcomes.jsonl")
	work := Outcome{RepoKey: "acme/app", Class: ClassCoding, Provider: "p", Model: "m", OK: true}
	if err := OpenOutcomeLog(path).Append(work); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"provider":"p","mod`); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if err := SharedOutcomeLog(path).Append(work); err != nil {
		t.Fatal(err)
	}
	if n := sharedCount(path); n != 2 {
		t.Fatalf("em memória: %d amostras, esperado 2", n)
	}
	if n := OpenOutcomeLog(path).Snapshot("acme/app").rates[catalogKey("p", "m")].n; n != 2 {
		t.Fatalf("no disco: %d amostras, esperado 2", n)
	}
}

// Trabalho de outro processo lido no meio da execução não recebe o veredito de
// QA desta.
func TestQADoesNotGradeWorkOfOtherProcess(t *testing.T) {
	path := filepath.Join(t.TempDir(), "outcomes.jsonl")
	mine := Outcome{RepoKey: "acme/app", Class: ClassCoding, Provider: "p", Model: "meu", OK: true}
	other := mine
	other.Model = "alheio"
	ide, cli := SharedOutcomeLog(path), OpenOutcomeLog(path)
	if err := ide.Append(mine); err != nil {
		t.Fatal(err)
	}
	if err := cli.Append(other); err != nil {
		t.Fatal(err)
	}
	SharedOutcomeLog(path) // outra lane deste processo começa agora
	if err := ide.NoteQA("acme/app", "", false); err != nil {
		t.Fatal(err)
	}
	rates := ide.Snapshot("acme/app").rates
	if got := rates[catalogKey("p", "meu")].n; got != 2 {
		t.Fatalf("o veredito não foi para o modelo desta execução: %d", got)
	}
	if got := rates[catalogKey("p", "alheio")].n; got != 1 {
		t.Fatalf("o veredito foi para o modelo de outro processo: %d", got)
	}
}

func TestSharedOutcomeLogConcurrentProcesses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "outcomes.jsonl")
	work := Outcome{RepoKey: "acme/app", Class: ClassCoding, Provider: "p", Model: "m", OK: true}
	const each = 40
	var wg sync.WaitGroup
	for _, l := range []*OutcomeLog{SharedOutcomeLog(path), OpenOutcomeLog(path), OpenOutcomeLog(path)} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < each; i++ {
				if err := l.Append(work); err != nil {
					t.Error(err)
				}
				SharedOutcomeLog(path)
			}
		}()
	}
	wg.Wait()
	if n := sharedCount(path); n != 3*each {
		t.Fatalf("%d amostras, esperado %d", n, 3*each)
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
