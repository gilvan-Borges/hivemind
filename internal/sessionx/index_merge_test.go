package sessionx

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/session"
	"google.golang.org/genai"

	"github.com/gilvan-Borges/HiveMind/internal/fslockx"
)

func textEvent(size int) *session.Event {
	return &session.Event{
		Author:      "dev_1",
		Timestamp:   time.Now().UTC(),
		LLMResponse: model.LLMResponse{Content: &genai.Content{Role: "model", Parts: []*genai.Part{{Text: strings.Repeat("x", size)}}}},
	}
}

func usageEvent(prompt, candidates, total, cached int32) *session.Event {
	ev := textEvent(8)
	ev.LLMResponse.UsageMetadata = &genai.GenerateContentResponseUsageMetadata{
		PromptTokenCount:        prompt,
		CandidatesTokenCount:    candidates,
		TotalTokenCount:         total,
		CachedContentTokenCount: cached,
	}
	return ev
}

func mustOpen(t testing.TB, dir string) *Store {
	t.Helper()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func mustCreate(t testing.TB, st *Store, state map[string]any) session.Session {
	t.Helper()
	created, err := st.Create(context.Background(), &session.CreateRequest{AppName: AppName, UserID: UserID, State: state})
	if err != nil {
		t.Fatal(err)
	}
	return created.Session
}

func metaIDs(t testing.TB, st *Store) map[string]Meta {
	t.Helper()
	metas, err := st.ListMeta()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]Meta{}
	for _, m := range metas {
		out[m.ID] = m
	}
	return out
}

// Vários Stores apontam para o mesmo diretório (a IDE abre um por execução de
// lane). O índice não pode perder a sessão criada por outro Store.
func TestIndexKeepsSessionsCreatedByOtherStores(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	a := mustOpen(t, dir)
	sa := mustCreate(t, a, nil)
	b := mustOpen(t, dir)
	sb := mustCreate(t, b, map[string]any{"objective": "tarefa da lane B"})

	// A lane A, de longa duração, continua gravando; o evento muda os totais
	// de tokens, então o índice é regravado.
	if err := a.AppendEvent(ctx, sa, usageEvent(10, 5, 15, 0)); err != nil {
		t.Fatal(err)
	}

	got := metaIDs(t, mustOpen(t, dir))
	if len(got) != 2 {
		t.Fatalf("índice perdeu sessão: %+v", got)
	}
	if got[sa.ID()].TotalTokens != 15 {
		t.Fatalf("tokens da sessão A = %d, esperado 15", got[sa.ID()].TotalTokens)
	}
	if got[sb.ID()].Objective != "tarefa da lane B" {
		t.Fatalf("meta da sessão B foi alterado: %+v", got[sb.ID()])
	}
	// O próprio Store A também passa a enxergar a sessão de B.
	if _, ok := metaIDs(t, a)[sb.ID()]; !ok {
		t.Fatal("Store A não lista a sessão criada pelo Store B")
	}
}

// Um Store com cópia antiga do meta de outra sessão não pode regravar o índice
// com os totais antigos dela.
func TestIndexKeepsNewerMetaWrittenByOtherStore(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	a := mustOpen(t, dir)
	sa := mustCreate(t, a, nil)
	b := mustOpen(t, dir)
	_ = metaIDs(t, b) // B carrega o índice com A ainda sem tokens
	sb := mustCreate(t, b, nil)

	if err := a.AppendEvent(ctx, sa, usageEvent(100, 20, 120, 7)); err != nil {
		t.Fatal(err)
	}
	if err := b.AppendEvent(ctx, sb, usageEvent(1, 1, 2, 0)); err != nil {
		t.Fatal(err)
	}

	got := metaIDs(t, mustOpen(t, dir))
	if got[sa.ID()].TotalTokens != 120 || got[sa.ID()].CachedReadTokens != 7 {
		t.Fatalf("Store B regravou meta antigo da sessão A: %+v", got[sa.ID()])
	}
	if got[sb.ID()].TotalTokens != 2 {
		t.Fatalf("meta da sessão B = %+v", got[sb.ID()])
	}
}

func TestIndexDoesNotResurrectDeletedSession(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	a := mustOpen(t, dir)
	sx := mustCreate(t, a, nil)
	b := mustOpen(t, dir)
	if _, ok := metaIDs(t, b)[sx.ID()]; !ok {
		t.Fatal("pré-condição: B deveria listar X")
	}
	if err := a.Delete(ctx, &session.DeleteRequest{AppName: AppName, UserID: UserID, SessionID: sx.ID()}); err != nil {
		t.Fatal(err)
	}
	// B ainda tem X em memória e regrava o índice ao criar Y.
	sy := mustCreate(t, b, nil)
	if err := b.AppendEvent(ctx, sy, usageEvent(3, 2, 5, 0)); err != nil {
		t.Fatal(err)
	}
	for name, st := range map[string]*Store{"novo": mustOpen(t, dir), "A": a, "B": b} {
		got := metaIDs(t, st)
		if _, ok := got[sx.ID()]; ok {
			t.Fatalf("Store %s: sessão excluída voltou ao índice", name)
		}
		if _, ok := got[sy.ID()]; !ok {
			t.Fatalf("Store %s: sessão Y sumiu", name)
		}
	}
}

// Mesmo com um meta ainda pendente (só o timestamp mudou), um Store não devolve
// ao índice a sessão que outro excluiu.
func TestIndexPendingMetaDoesNotResurrectDeletedSession(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	a := mustOpen(t, dir)
	sx := mustCreate(t, a, nil)
	near := textEvent(8)
	near.Timestamp = sx.LastUpdateTime().Add(indexTimestampSlack / 4)
	if err := a.AppendEvent(ctx, sx, near); err != nil {
		t.Fatal(err)
	}
	if err := mustOpen(t, dir).Delete(ctx, &session.DeleteRequest{AppName: AppName, UserID: UserID, SessionID: sx.ID()}); err != nil {
		t.Fatal(err)
	}
	mustCreate(t, a, nil)
	// Lê o arquivo antes de abrir outro Store, que repararia o índice.
	raw, err := os.ReadFile(a.indexPath())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), sx.ID()) {
		t.Fatalf("sessão excluída voltou ao index.json: %s", raw)
	}
	if _, ok := metaIDs(t, a)[sx.ID()]; ok {
		t.Fatal("Store A ainda lista a sessão excluída por outro")
	}
}

// O Store que excluiu não devolve a sessão ao índice mesmo quando outro Store
// regravou o índice (ainda com ela) entre a exclusão e a próxima escrita.
func TestIndexDeleteWinsOverStaleDiskEntry(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	a := mustOpen(t, dir)
	sx := mustCreate(t, a, nil)
	sk := mustCreate(t, a, nil)
	stale, err := os.ReadFile(a.indexPath())
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Delete(ctx, &session.DeleteRequest{AppName: AppName, UserID: UserID, SessionID: sx.ID()}); err != nil {
		t.Fatal(err)
	}
	// Simula uma escrita concorrente com o índice antigo.
	if err := os.WriteFile(a.indexPath(), stale, 0o600); err != nil {
		t.Fatal(err)
	}
	got := metaIDs(t, mustOpen(t, dir))
	if _, ok := got[sx.ID()]; ok {
		t.Fatal("entrada sem arquivo de sessão não pode ser listada")
	}
	if _, ok := got[sk.ID()]; !ok {
		t.Fatal("sessão mantida sumiu")
	}
}

func TestIndexRebuiltFromSessionFiles(t *testing.T) {
	for _, tc := range []struct {
		name   string
		damage func(t *testing.T, indexPath string)
	}{
		{"ausente", func(t *testing.T, p string) {
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
		}},
		{"corrompido", func(t *testing.T, p string) {
			if err := os.WriteFile(p, []byte("{\"sessions\": [tru"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"incompleto", func(t *testing.T, p string) {
			// Estado deixado pela perda de atualização: arquivos existem, índice não os lista.
			if err := os.WriteFile(p, []byte(`{"sessions": []}`), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			ctx := context.Background()
			st := mustOpen(t, dir)
			s1 := mustCreate(t, st, map[string]any{"objective": "corrigir healthcheck", "conversationKind": "hive"})
			s2 := mustCreate(t, st, nil)
			if err := SetObjective(s2, "ajustar PROJ-123", "PROJ-123"); err != nil {
				t.Fatal(err)
			}
			if err := st.AppendEvent(ctx, s1, usageEvent(40, 2, 0, 9)); err != nil {
				t.Fatal(err)
			}
			want := metaIDs(t, st)
			tc.damage(t, st.indexPath())

			got := metaIDs(t, mustOpen(t, dir))
			if len(got) != 2 {
				t.Fatalf("índice reconstruído com %d sessões: %+v", len(got), got)
			}
			for id, w := range want {
				if !metaEqual(got[id], w) {
					t.Fatalf("meta reconstruído difere:\n got  %+v\n want %+v", got[id], w)
				}
			}
			if got[s1.ID()].TotalTokens != 42 || got[s1.ID()].Kind != "hive" {
				t.Fatalf("meta de s1 = %+v", got[s1.ID()])
			}
			// O índice reparado volta ao disco.
			var idx struct {
				Sessions []Meta `json:"sessions"`
			}
			data, err := os.ReadFile(st.indexPath())
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(data, &idx); err != nil || len(idx.Sessions) != 2 {
				t.Fatalf("index.json não foi regravado: %v %s", err, data)
			}
		})
	}
}

func TestIndexIgnoresFilesThatAreNotSessions(t *testing.T) {
	dir := t.TempDir()
	st := mustOpen(t, dir)
	s1 := mustCreate(t, st, nil)
	for name, body := range map[string]string{
		"reads.json":         `{"seen":{"abc":1}}`,
		"outro.json":         `{"id":"diferente","appName":"hivemind","userId":"local"}`,
		"quebrado.json":      `{"id":`,
		"abc.json.123.tmp":   `{}`,
		"index.json.lock":    ``,
		"anotacoes.txt":      `texto`,
		"sem-id-valido.json": `[]`,
	} {
		if err := os.WriteFile(filepath.Join(st.dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(st.indexPath()); err != nil {
		t.Fatal(err)
	}
	got := metaIDs(t, mustOpen(t, dir))
	if len(got) != 1 {
		t.Fatalf("esperada só a sessão real, veio %+v", got)
	}
	if _, ok := got[s1.ID()]; !ok {
		t.Fatalf("sessão real ausente: %+v", got)
	}
}

func TestReservedSessionIDs(t *testing.T) {
	for _, id := range []string{"index", "INDEX", "reads", "Reads", "", " a", "a/b", "..", "a:b"} {
		if validSessionID(id) {
			t.Errorf("validSessionID(%q) = true", id)
		}
	}
	for _, id := range []string{"a1b2c3", "sessao-1", "PROJ-123"} {
		if !validSessionID(id) {
			t.Errorf("validSessionID(%q) = false", id)
		}
	}
}

// Um evento que só avança o UpdatedAt em menos de indexTimestampSlack não
// regrava index.json; qualquer outra mudança regrava.
func TestAppendEventRewritesIndexOnlyWhenMetaChanges(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	st := mustOpen(t, dir)
	sess := mustCreate(t, st, nil)
	base := sess.LastUpdateTime()
	readIndex := func() string {
		t.Helper()
		data, err := os.ReadFile(st.indexPath())
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	before := readIndex()

	near := textEvent(8)
	near.Timestamp = base.Add(indexTimestampSlack / 4)
	if err := st.AppendEvent(ctx, sess, near); err != nil {
		t.Fatal(err)
	}
	if readIndex() != before {
		t.Fatal("index.json regravado por evento que só mudou o timestamp dentro da folga")
	}
	// O Store que gravou continua vendo o UpdatedAt exato.
	if got := metaIDs(t, st)[sess.ID()].UpdatedAt; !got.Equal(near.Timestamp) {
		t.Fatalf("UpdatedAt em memória = %v, esperado %v", got, near.Timestamp)
	}
	// Outro Store vê no máximo indexTimestampSlack de atraso.
	lag := near.Timestamp.Sub(metaIDs(t, mustOpen(t, dir))[sess.ID()].UpdatedAt)
	if lag < 0 || lag >= indexTimestampSlack {
		t.Fatalf("atraso do índice = %v", lag)
	}

	far := textEvent(8)
	far.Timestamp = base.Add(2 * indexTimestampSlack)
	if err := st.AppendEvent(ctx, sess, far); err != nil {
		t.Fatal(err)
	}
	if got := metaIDs(t, mustOpen(t, dir))[sess.ID()].UpdatedAt; !got.Equal(far.Timestamp) {
		t.Fatalf("UpdatedAt no índice = %v, esperado %v", got, far.Timestamp)
	}

	afterFar := readIndex()
	withUsage := usageEvent(7, 3, 10, 0)
	withUsage.Timestamp = far.Timestamp.Add(time.Millisecond)
	if err := st.AppendEvent(ctx, sess, withUsage); err != nil {
		t.Fatal(err)
	}
	if readIndex() == afterFar {
		t.Fatal("index.json não foi regravado quando os tokens mudaram")
	}
	got := metaIDs(t, mustOpen(t, dir))[sess.ID()]
	if got.TotalTokens != 10 || !got.UpdatedAt.Equal(withUsage.Timestamp) {
		t.Fatalf("meta no índice = %+v", got)
	}

	// Timestamp que volta no tempo também é gravado.
	back := textEvent(8)
	back.Timestamp = base
	if err := st.AppendEvent(ctx, sess, back); err != nil {
		t.Fatal(err)
	}
	if got := metaIDs(t, mustOpen(t, dir))[sess.ID()].UpdatedAt; !got.Equal(base) {
		t.Fatalf("UpdatedAt no índice = %v, esperado %v", got, base)
	}
}

// A ordem do ListMeta segue o UpdatedAt; a folga do índice não pode inverter
// sessões atualizadas com mais de indexTimestampSlack de diferença.
func TestListMetaOrderAcrossStores(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	st := mustOpen(t, dir)
	first := mustCreate(t, st, nil)
	second := mustCreate(t, st, nil)
	base := time.Now().UTC().Add(time.Minute)
	for i, s := range []session.Session{second, first} { // first termina mais novo
		ev := textEvent(8)
		ev.Timestamp = base.Add(time.Duration(i) * 2 * indexTimestampSlack)
		if err := st.AppendEvent(ctx, s, ev); err != nil {
			t.Fatal(err)
		}
	}
	for name, s := range map[string]*Store{"mesmo": st, "novo": mustOpen(t, dir)} {
		metas, err := s.ListMeta()
		if err != nil {
			t.Fatal(err)
		}
		if len(metas) != 2 || metas[0].ID != second.ID() || metas[1].ID != first.ID() {
			t.Fatalf("Store %s: ordem = %+v", name, metas)
		}
	}
}

func TestRunningTokenTotalsMatchFullRescan(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	st := mustOpen(t, dir)
	sess := mustCreate(t, st, nil)
	fs, _ := unwrap(sess)
	check := func(step string) {
		t.Helper()
		fs.mu.RLock()
		running, rescan := fs.tokens, sumTokens(fs.events)
		fs.mu.RUnlock()
		if running != rescan {
			t.Fatalf("%s: total incremental %+v difere da varredura %+v", step, running, rescan)
		}
	}
	events := []*session.Event{
		usageEvent(100, 20, 120, 30),
		usageEvent(50, 10, 0, 0), // total ausente: soma prompt + candidatos
		textEvent(16),            // sem uso
		usageEvent(0, 0, 0, 5),
		{Author: "dev_1", LLMResponse: model.LLMResponse{Partial: true, UsageMetadata: &genai.GenerateContentResponseUsageMetadata{TotalTokenCount: 999}}},
	}
	for i, ev := range events {
		if err := st.AppendEvent(ctx, sess, ev); err != nil {
			t.Fatal(err)
		}
		check(fmt.Sprintf("append %d", i))
	}
	for i := 0; i < 12; i++ {
		big := textEvent(8)
		big.LLMResponse.Content.Parts = []*genai.Part{{FunctionResponse: &genai.FunctionResponse{ID: "r", Name: "read_file", Response: map[string]any{"output": strings.Repeat("y", 2000)}}}}
		big.LLMResponse.UsageMetadata = &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 1, CandidatesTokenCount: 1, TotalTokenCount: 2}
		if err := st.AppendEvent(ctx, sess, big); err != nil {
			t.Fatal(err)
		}
	}
	if err := CompactOldToolOutputs(sess, 3); err != nil {
		t.Fatal(err)
	}
	check("compactação")

	want := Meta{InputTokens: 162, OutputTokens: 42, TotalTokens: 204, CachedReadTokens: 35}
	for name, s := range map[string]*Store{"mesmo": st, "novo": mustOpen(t, dir)} {
		got := metaIDs(t, s)[sess.ID()]
		if got.InputTokens != want.InputTokens || got.OutputTokens != want.OutputTokens ||
			got.TotalTokens != want.TotalTokens || got.CachedReadTokens != want.CachedReadTokens {
			t.Fatalf("Store %s: tokens = %+v, esperado %+v", name, got, want)
		}
	}
	// Reabrir recalcula a partir do arquivo e continua somando.
	reopened := mustOpen(t, dir)
	got, err := reopened.Get(ctx, &session.GetRequest{AppName: AppName, UserID: UserID, SessionID: sess.ID()})
	if err != nil {
		t.Fatal(err)
	}
	if err := reopened.AppendEvent(ctx, got.Session, usageEvent(1, 1, 2, 0)); err != nil {
		t.Fatal(err)
	}
	if tot := metaIDs(t, reopened)[sess.ID()].TotalTokens; tot != 206 {
		t.Fatalf("total após reabrir = %d, esperado 206", tot)
	}
}

// Arquivos antigos, indentados, continuam legíveis; os novos são compactos.
func TestSessionFileCompactAndLegacyIndentedReadable(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	st := mustOpen(t, dir)
	sess := mustCreate(t, st, map[string]any{"objective": "ler formato antigo"})
	if err := st.AppendEvent(ctx, sess, usageEvent(4, 4, 8, 0)); err != nil {
		t.Fatal(err)
	}
	path := st.path(sess.ID())
	compact, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(compact), "\n  ") {
		t.Fatalf("arquivo de sessão ainda indentado: %.80s", compact)
	}
	// Regrava no formato antigo (MarshalIndent) e reabre.
	var rec record
	if err := json.Unmarshal(compact, &rec); err != nil {
		t.Fatal(err)
	}
	indented, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, indented, 0o600); err != nil {
		t.Fatal(err)
	}
	reopened := mustOpen(t, dir)
	got, err := reopened.Get(ctx, &session.GetRequest{AppName: AppName, UserID: UserID, SessionID: sess.ID()})
	if err != nil {
		t.Fatal(err)
	}
	if got.Session.Events().Len() != 1 {
		t.Fatalf("eventos = %d", got.Session.Events().Len())
	}
	if obj, _ := got.Session.State().Get("objective"); obj != "ler formato antigo" {
		t.Fatalf("objective = %v", obj)
	}
	if err := reopened.AppendEvent(ctx, got.Session, usageEvent(1, 1, 2, 0)); err != nil {
		t.Fatal(err)
	}
	var again record
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &again); err != nil || len(again.Events) != 2 {
		t.Fatalf("regravação: %v, eventos=%d", err, len(again.Events))
	}
	if tot := metaIDs(t, reopened)[sess.ID()].TotalTokens; tot != 10 {
		t.Fatalf("total = %d, esperado 10", tot)
	}
}

// Stores concorrentes no mesmo diretório: nenhuma sessão some do índice.
func TestIndexConcurrentStores(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	const stores, perStore, appends = 6, 4, 5
	ids := make(chan string, stores*perStore)
	var wg sync.WaitGroup
	for i := 0; i < stores; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st, err := Open(dir)
			if err != nil {
				t.Error(err)
				return
			}
			for j := 0; j < perStore; j++ {
				created, err := st.Create(ctx, &session.CreateRequest{AppName: AppName, UserID: UserID})
				if err != nil {
					t.Error(err)
					return
				}
				for k := 0; k < appends; k++ {
					if err := st.AppendEvent(ctx, created.Session, usageEvent(1, 1, 2, 0)); err != nil {
						t.Error(err)
						return
					}
				}
				ids <- created.Session.ID()
			}
		}()
	}
	wg.Wait()
	close(ids)
	got := metaIDs(t, mustOpen(t, dir))
	n := 0
	for id := range ids {
		n++
		m, ok := got[id]
		if !ok {
			t.Errorf("sessão %s sumiu do índice", id)
			continue
		}
		if m.TotalTokens != 2*appends {
			t.Errorf("sessão %s: total = %d, esperado %d", id, m.TotalTokens, 2*appends)
		}
	}
	if n != stores*perStore || len(got) != n {
		t.Fatalf("criadas %d, listadas %d", n, len(got))
	}
}

func BenchmarkAppendEvent(b *testing.B) {
	for _, n := range []int{100, 400, 1600} {
		b.Run(fmt.Sprintf("existing=%d", n), func(b *testing.B) {
			dir := b.TempDir()
			ctx := context.Background()
			st := mustOpen(b, dir)
			sess := mustCreate(b, st, nil)
			fs, _ := unwrap(sess)
			for i := 0; i < n; i++ {
				fs.events = append(fs.events, textEvent(4096))
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if err := st.AppendEvent(ctx, sess, textEvent(4096)); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// record.encode grava evento a evento; o documento tem de ser o mesmo que
// json.Marshal(rec) produz, a menos de espaços em branco.
func TestRecordEncodeMatchesJSONMarshal(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 678, time.UTC)
	call := &session.Event{
		ID:        "ev-call",
		Author:    "dev_1",
		Timestamp: now,
		LLMResponse: model.LLMResponse{
			Content: &genai.Content{Role: "model", Parts: []*genai.Part{
				{Text: "<b>ação & \"aspas\"</b> \u2028 fim"},
				{FunctionCall: &genai.FunctionCall{ID: "c1", Name: "write_file", Args: map[string]any{"path": "a/b.go", "n": 3.5, "lista": []any{"x", 1.0, nil, map[string]any{"k": true}}}}},
			}},
			UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 3, TotalTokenCount: 9},
		},
		Actions: session.EventActions{StateDelta: map[string]any{"pm_plan": "plano"}},
	}
	resp := &session.Event{
		ID:        "ev-resp",
		Author:    "dev_1",
		Timestamp: now.Add(time.Second),
		LLMResponse: model.LLMResponse{Content: &genai.Content{Role: "user", Parts: []*genai.Part{
			{FunctionResponse: &genai.FunctionResponse{ID: "c1", Name: "write_file", Response: map[string]any{"output": "ok\nlinha 2"}}},
		}}},
	}
	head := recordHead{
		ID: "sessao-1", AppName: AppName, UserID: UserID, UpdatedAt: now,
		Objective: "ajustar PROJ-123", JiraKey: "PROJ-123",
		State: map[string]any{"objective": "ajustar PROJ-123", "aninhado": map[string]any{"a": []any{1.0, "dois"}}},
	}
	cases := map[string]record{
		"sem eventos (nil)":   {recordHead: head},
		"sem eventos (vazio)": {recordHead: head, Events: []*session.Event{}},
		"um evento":           {recordHead: head, Events: []*session.Event{call}},
		"vários eventos":      {recordHead: head, Events: []*session.Event{call, resp, textEvent(300)}},
		"evento nulo":         {recordHead: head, Events: []*session.Event{call, nil, resp}},
		"cabeçalho mínimo":    {recordHead: recordHead{ID: "x", State: map[string]any{}}, Events: []*session.Event{resp}},
		"estado nulo":         {recordHead: recordHead{ID: "y"}, Events: []*session.Event{call}},
	}
	for name, rec := range cases {
		t.Run(name, func(t *testing.T) {
			want, err := json.Marshal(rec)
			if err != nil {
				t.Fatal(err)
			}
			var stream bytes.Buffer
			if err := rec.encode(&stream); err != nil {
				t.Fatal(err)
			}
			var got bytes.Buffer
			if err := json.Compact(&got, stream.Bytes()); err != nil {
				t.Fatalf("saída não é JSON válido: %v\n%s", err, stream.Bytes())
			}
			if !bytes.Equal(got.Bytes(), want) {
				t.Fatalf("documento difere de json.Marshal:\n got  %s\n want %s", got.Bytes(), want)
			}
		})
	}
}

// Dois Stores com a mesma sessão aberta: o meta pendente e mais antigo de um
// não pode voltar por cima do mais novo que o outro já indexou.
func TestIndexKeepsNewerMetaOfSessionOpenInTwoStores(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	a := mustOpen(t, dir)
	sx := mustCreate(t, a, nil)
	base := sx.LastUpdateTime()
	b := mustOpen(t, dir)
	got, err := b.Get(ctx, &session.GetRequest{AppName: AppName, UserID: UserID, SessionID: sx.ID()})
	if err != nil {
		t.Fatal(err)
	}
	near := textEvent(8)
	near.Timestamp = base.Add(indexTimestampSlack / 4)
	if err := a.AppendEvent(ctx, sx, near); err != nil { // fica pendente em A
		t.Fatal(err)
	}
	newer := usageEvent(10, 5, 15, 0)
	newer.Timestamp = base.Add(5 * time.Second)
	if err := b.AppendEvent(ctx, got.Session, newer); err != nil {
		t.Fatal(err)
	}
	mustCreate(t, a, nil) // regrava o índice a partir de A
	if m := metaIDs(t, mustOpen(t, dir))[sx.ID()]; m.TotalTokens != 15 {
		t.Fatalf("meta mais novo foi perdido: %+v", m)
	}
}

// Índice existente mas ilegível: não regravar só com o que está em memória, e
// não perder o que foi gravado na sessão.
func TestIndexNotRewrittenWhenUnreadable(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	a := mustOpen(t, dir)
	sa := mustCreate(t, a, nil)
	other := mustCreate(t, mustOpen(t, dir), nil)

	// Um link simbólico para si mesmo falha na leitura até como root, mas uma
	// regravação por rename o substituiria.
	saved := a.indexPath() + ".bak"
	if err := os.Rename(a.indexPath(), saved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("index.json", a.indexPath()); err != nil {
		t.Skipf("links simbólicos indisponíveis: %v", err)
	}
	if err := a.AppendEvent(ctx, sa, usageEvent(4, 3, 7, 0)); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(a.indexPath()); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("índice ilegível foi regravado só com a memória deste Store (err=%v)", err)
	}
	if err := os.Remove(a.indexPath()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(saved, a.indexPath()); err != nil {
		t.Fatal(err)
	}
	// O próximo evento, mesmo só com timestamp, leva o meta pendente.
	near := textEvent(8)
	near.Timestamp = sa.LastUpdateTime().Add(time.Millisecond)
	if err := a.AppendEvent(ctx, sa, near); err != nil {
		t.Fatal(err)
	}
	got := metaIDs(t, mustOpen(t, dir))
	if got[sa.ID()].TotalTokens != 7 {
		t.Fatalf("meta pendente não chegou ao índice: %+v", got[sa.ID()])
	}
	if _, ok := got[other.ID()]; !ok {
		t.Fatal("sessão de outro Store sumiu")
	}
}

// Uma espera esgotada em um índice não tira a proteção dos demais.
func TestIndexLockBackoffIsPerIndex(t *testing.T) {
	busy := filepath.Join(t.TempDir(), "index.json")
	other := filepath.Join(t.TempDir(), "index.json")
	hold := func(path string) func() {
		t.Helper()
		release, err := fslockx.Lock(path, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		return release
	}
	waited := func(path string) bool {
		started := time.Now()
		lockIndex(path)()
		return time.Since(started) >= indexLockTimeout
	}
	releaseBusy := hold(busy)
	defer releaseBusy()
	defer hold(other)()
	if !waited(busy) {
		t.Fatal("não esperou o lock preso")
	}
	if waited(busy) {
		t.Fatal("deveria pular o lock que acabou de esgotar o prazo")
	}
	if !waited(other) {
		t.Fatal("o lock de outro índice foi pulado")
	}
}

// Com o lock entre processos preso por outro, a gravação segue em tempo
// limitado e o evento está no disco quando AppendEvent retorna.
func TestAppendEventBoundedWhenIndexLockIsHeld(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	st := mustOpen(t, dir)
	sess := mustCreate(t, st, nil)
	release, err := fslockx.Lock(st.indexPath(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	started := time.Now()
	for i := 0; i < 5; i++ {
		if err := st.AppendEvent(ctx, sess, usageEvent(1, 1, 2, 0)); err != nil {
			t.Fatal(err)
		}
	}
	// Só a primeira espera o prazo; as demais pulam o lock (indexLockBackoff).
	if elapsed := time.Since(started); elapsed > indexLockTimeout+3*time.Second {
		t.Fatalf("5 eventos levaram %s com o lock preso", elapsed)
	}
	var rec record
	data, err := os.ReadFile(st.path(sess.ID()))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &rec); err != nil || len(rec.Events) != 5 {
		t.Fatalf("eventos no disco = %d, err = %v", len(rec.Events), err)
	}
	if got := metaIDs(t, mustOpen(t, dir))[sess.ID()].TotalTokens; got != 10 {
		t.Fatalf("total no índice = %d", got)
	}
}
