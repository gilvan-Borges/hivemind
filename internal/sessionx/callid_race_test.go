package sessionx

import (
	"context"
	"sync"
	"testing"
	"time"

	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/session"
	"google.golang.org/genai"
)

func callEvent(id string) *session.Event {
	return &session.Event{
		Author:    "dev_1",
		Timestamp: time.Now().UTC(),
		LLMResponse: model.LLMResponse{Content: &genai.Content{Role: "model", Parts: []*genai.Part{
			{FunctionCall: &genai.FunctionCall{ID: id, Name: "read_file"}},
		}}},
	}
}

// Get repairs repeated call IDs of an open session. The events it fixes may be
// in the middle of being written to disk, so it must not change them in place
// (run with -race).
func TestGetRepairsCallIDsWithoutTouchingSharedEvents(t *testing.T) {
	ctx := context.Background()
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	created, err := store.Create(ctx, &session.CreateRequest{AppName: AppName, UserID: UserID, SessionID: "sess-calls"})
	if err != nil {
		t.Fatal(err)
	}
	get := func() session.Session {
		got, err := store.Get(ctx, &session.GetRequest{AppName: AppName, UserID: UserID, SessionID: "sess-calls"})
		if err != nil {
			t.Error(err)
			return created.Session
		}
		return got.Session
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 40; i++ {
			if err := store.AppendEvent(ctx, created.Session, callEvent("call-1")); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			get()
		}
	}()
	wg.Wait()

	seen := map[string]bool{}
	for ev := range get().Events().All() {
		id := ev.LLMResponse.Content.Parts[0].FunctionCall.ID
		if id == "" || seen[id] {
			t.Fatalf("call ID repetido ou vazio: %q", id)
		}
		seen[id] = true
	}
	if len(seen) != 40 {
		t.Fatalf("eventos = %d; esperava 40", len(seen))
	}
}
