package orchestrator

import (
	"context"
	"strings"
	"testing"

	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/session"
	"google.golang.org/genai"
)

// Deltas parciais repetidos não duplicam o evento "stage"; troca de autor,
// evento completo e execução nova voltam a emitir.
func TestEmitEventStageOnlyOnChangeForPartials(t *testing.T) {
	var kinds []string
	r := &Runner{OnEvent: func(ev Event) { kinds = append(kinds, ev.Kind+":"+ev.Author) }}
	labels := map[string]string{"dev": "Desenvolvedor · dev", "qa": "QA · qa"}
	text := func(author string, partial bool) *session.Event {
		return &session.Event{Author: author, LLMResponse: model.LLMResponse{
			Partial: partial,
			Content: &genai.Content{Role: "model", Parts: []*genai.Part{{Text: "x"}}},
		}}
	}
	expect := func(step, want string) {
		t.Helper()
		if got := strings.Join(kinds, " "); got != want {
			t.Fatalf("%s:\n got  %s\n want %s", step, got, want)
		}
		kinds = nil
	}
	for i := 0; i < 3; i++ {
		r.emitEvent(text("dev", true), labels)
	}
	expect("deltas do mesmo autor", "stage:dev text:dev text:dev text:dev")
	r.emitEvent(text("qa", true), labels)
	r.emitEvent(text("dev", true), labels)
	expect("troca de autor", "stage:qa text:qa stage:dev text:dev")
	r.emitEvent(text("dev", false), labels)
	r.emitEvent(text("dev", true), labels)
	r.emitEvent(text("dev", true), labels)
	expect("evento completo emite e o delta seguinte também", "stage:dev text:dev stage:dev text:dev text:dev")

	r.resetTurnState("", "", nil, context.Background())
	kinds = nil
	r.emitEvent(text("dev", true), labels)
	expect("execução nova", "stage:dev text:dev")
}
