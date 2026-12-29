package remote

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gilvan-Borges/HiveMind/internal/orchestrator"
)

func benchLaneEvents() []LaneEvent {
	return []LaneEvent{
		{LaneID: "l1", Team: "squad-a", Event: orchestrator.Event{Kind: "text", Author: "dev", Partial: true, Text: "trecho parcial de resposta do modelo com algumas dezenas de caracteres"}},
		{LaneID: "l1", Team: "squad-a", Event: orchestrator.Event{Kind: "text", Author: "dev", Partial: true, Text: "mais um delta de texto, sem nada sensível dentro dele"}},
		{LaneID: "l1", Team: "squad-a", Event: orchestrator.Event{Kind: "usage", InputTokens: 120, OutputTokens: 30}},
		{LaneID: "l1", Team: "squad-a", Event: orchestrator.Event{Kind: "tool_call", Author: "dev", ToolName: "read_file", Detail: "internal/app/main.go"}},
	}
}

// Custo por evento com o bridge sem nenhum assinante (caso comum: bridge
// desligado ou telefone desconectado).
func BenchmarkHandleLaneEventNoSubscribers(b *testing.B) {
	hub := NewHub()
	hub.RegisterRun("l1", "/srv/acme/app-mobile", "squad-a", "obj", "s1", "auto")
	evs := benchLaneEvents()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		hub.HandleLaneEvent(evs[i%len(evs)])
	}
}

func BenchmarkHandleLaneEventOneSubscriber(b *testing.B) {
	hub := NewHub()
	hub.RegisterRun("l1", "/srv/acme/app-mobile", "squad-a", "obj", "s1", "auto")
	ch, unsub := hub.Subscribe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range ch {
		}
	}()
	evs := benchLaneEvents()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		hub.HandleLaneEvent(evs[i%len(evs)])
	}
	b.StopTimer()
	unsub()
	<-done
}

func normalizedSnapshots(h *Hub) []LaneSnapshot {
	snaps := h.Snapshots("")
	for i := range snaps {
		snaps[i].StartedAt = ""
		for j := range snaps[i].RecentEvents {
			snaps[i].RecentEvents[j].At = ""
		}
		for j := range snaps[i].PendingApprovals {
			snaps[i].PendingApprovals[j].CreatedAt = time.Time{}
		}
	}
	return snaps
}

// Sem assinante o hub pula a serialização e o broadcast, mas o estado que um
// telefone lê ao conectar depois tem de ser idêntico — inclusive a redação do
// que fica guardado.
func TestHubStateIsIdenticalWithAndWithoutSubscribers(t *testing.T) {
	feed := func(h *Hub) {
		h.RegisterRun("l1", "/srv/acme/app-mobile", "squad-a", "obj", "s1", "auto")
		h.RegisterRun("l2", "/srv/org-beta/api", "squad-b", "obj", "s2", "plan")
		for i := 0; i < 150; i++ {
			h.HandleLaneEvent(LaneEvent{LaneID: "l1", Team: "squad-a", Event: orchestrator.Event{
				Kind: "text", Author: "dev", Partial: true, Text: fmt.Sprintf("delta %d com sk-test-fake-0000", i),
			}})
			h.HandleLaneEvent(LaneEvent{LaneID: "l1", Team: "squad-a", Event: orchestrator.Event{Kind: "usage", InputTokens: 10, OutputTokens: 5}})
		}
		h.HandleLaneEvent(LaneEvent{LaneID: "l1", Team: "squad-a", Event: orchestrator.Event{Kind: "stage", Stage: "developing"}})
		h.HandleLaneEvent(LaneEvent{LaneID: "l1", Team: "squad-a", Event: orchestrator.Event{Kind: "tool_call", ToolName: "read_file", Detail: "main.go"}})
		h.HandleLaneEvent(LaneEvent{LaneID: "l1", Team: "squad-a", Event: orchestrator.Event{Kind: "approval_required", ApprovalID: "l1:appr:1", Text: "posso commitar?"}})
		h.HandleLaneEvent(LaneEvent{LaneID: "l1", Team: "squad-a", Event: orchestrator.Event{Kind: "text", Text: "segue"}})
		h.HandleLaneEvent(LaneEvent{LaneID: "l2", Team: "squad-b", Event: orchestrator.Event{Kind: "session", Text: "s2-novo"}})
		h.HandleLaneEvent(LaneEvent{LaneID: "l2", Team: "squad-b", Event: orchestrator.Event{Kind: "approval_required", ApprovalID: "l2:appr:1", Text: "rodar testes?"}})
		h.HandleLaneEvent(LaneEvent{LaneID: "l2", Team: "squad-b", Event: orchestrator.Event{Kind: "error", Text: "falhou"}})
	}

	silent := NewHub()
	feed(silent)

	watched := NewHub()
	ch, unsub := watched.Subscribe()
	done := make(chan int, 1)
	go func() {
		n := 0
		for range ch {
			n++
		}
		done <- n
	}()
	feed(watched)
	unsub()
	if n := <-done; n == 0 {
		t.Fatal("o hub com assinante não difundiu nenhum evento")
	}

	a, b := normalizedSnapshots(silent), normalizedSnapshots(watched)
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("snapshots divergem sem assinante:\n sem: %+v\n com: %+v", a, b)
	}
	if len(a) != 2 || len(a[0].RecentEvents) != maxRecentEvents || a[0].TurnTokens != 150*15 {
		t.Fatalf("estado inesperado: lanes=%d eventos=%d tokens=%d", len(a), len(a[0].RecentEvents), a[0].TurnTokens)
	}
	if len(a[0].PendingApprovals) != 1 || a[0].PendingApprovals[0].ApprovalID != "l1:appr:1" {
		t.Fatalf("aprovação pendente perdida sem assinante: %+v", a[0].PendingApprovals)
	}
	if a[1].Running || a[1].LastError != "falhou" || a[1].SessionID != "s2-novo" || len(a[1].PendingApprovals) != 0 {
		t.Fatalf("lane com erro: %+v", a[1])
	}
	for _, item := range a[0].RecentEvents {
		if strings.Contains(item.Text, "sk-test-fake-0000") {
			t.Fatalf("texto guardado sem redação: %q", item.Text)
		}
	}
	if len(silent.ReplayEvents()) != len(watched.ReplayEvents()) {
		t.Fatal("replay diverge sem assinante")
	}
}

// Um evento que não guarda item ("usage") e não tem a quem ser difundido não
// pode mais pagar json.Marshal nem refazer/ordenar a lista de aprovações.
func TestHandleLaneEventIsCheapWithoutSubscribers(t *testing.T) {
	hub := NewHub()
	hub.RegisterRun("l1", "/srv/acme/app-mobile", "squad-a", "obj", "s1", "auto")
	ev := LaneEvent{LaneID: "l1", Team: "squad-a", Event: orchestrator.Event{Kind: "usage", InputTokens: 10, OutputTokens: 5}}
	hub.HandleLaneEvent(ev)
	allocs := testing.AllocsPerRun(200, func() { hub.HandleLaneEvent(ev) })
	if allocs > 1 {
		t.Fatalf("evento usage sem assinante alocou %.0f vezes", allocs)
	}
}

func TestLaneWorkspaceMapIsBounded(t *testing.T) {
	hub := NewHub()
	hub.RegisterRun("lane-viva", "/srv/acme/app-mobile", "squad-a", "obj", "s-viva", "auto")
	hub.HandleAutoReviewStatus(AutoReviewStatus{Workspace: "/srv/acme/app-mobile"})
	for i := 0; i < maxLaneWks+100; i++ {
		id := fmt.Sprintf("lane-%d", i)
		ws := "/srv/org-alpha/proj"
		hub.RegisterRun(id, ws, "squad-a", "obj", fmt.Sprintf("s-%d", i), "auto")
		hub.HandleLaneEvent(LaneEvent{LaneID: id, Event: orchestrator.Event{Kind: "finish"}})
		hub.ClearWorkspaceLanes(ws)
	}
	hub.mu.Lock()
	size := len(hub.laneWks)
	alive := hub.laneWks["lane-viva"]
	review := hub.laneWks["lane-autoreview"]
	hub.mu.Unlock()
	if size > maxLaneWks {
		t.Fatalf("laneWks cresceu sem limite: %d entradas (teto %d)", size, maxLaneWks)
	}
	if alive != "/srv/acme/app-mobile" || review != "/srv/acme/app-mobile" {
		t.Fatalf("atribuição de lane viva perdida: viva=%q autoreview=%q", alive, review)
	}
	// A lane que continua rodando segue recebendo eventos no workspace certo.
	hub.HandleLaneEvent(LaneEvent{LaneID: "lane-viva", Event: orchestrator.Event{Kind: "stage", Stage: "qa"}})
	snaps := hub.Snapshots("/srv/acme/app-mobile")
	if len(snaps) != 1 || snaps[0].LaneID != "lane-viva" || snaps[0].Stage != "qa" {
		t.Fatalf("evento atribuído ao workspace errado: %+v", snaps)
	}
}
