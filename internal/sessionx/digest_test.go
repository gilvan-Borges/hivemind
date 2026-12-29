package sessionx

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"

	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/session"
	"google.golang.org/genai"
)

func seedSession(tb testing.TB, ws, id string, events int, text string) {
	tb.Helper()
	st, err := Open(ws)
	if err != nil {
		tb.Fatal(err)
	}
	ctx := context.Background()
	created, err := st.Create(ctx, &session.CreateRequest{AppName: AppName, UserID: UserID, SessionID: id})
	if err != nil {
		tb.Fatal(err)
	}
	for i := 0; i < events; i++ {
		appendText(tb, st, created.Session, fmt.Sprintf("%s %d", text, i))
	}
}

func appendText(tb testing.TB, st *Store, sess session.Session, text string) {
	tb.Helper()
	ev := session.NewEvent(context.Background(), "inv")
	ev.Author = "dev"
	ev.LLMResponse = model.LLMResponse{Content: genai.NewContentFromText(text, genai.RoleModel)}
	if err := st.AppendEvent(context.Background(), sess, ev); err != nil {
		tb.Fatal(err)
	}
}

// ageSession makes the file old enough to be cached.
func ageSession(tb testing.TB, ws, id string, age time.Duration) {
	tb.Helper()
	st, err := Open(ws)
	if err != nil {
		tb.Fatal(err)
	}
	when := time.Now().Add(-age)
	if err := os.Chtimes(st.path(id), when, when); err != nil {
		tb.Fatal(err)
	}
}

func cachedDigests(tb testing.TB, ws string) int {
	tb.Helper()
	st, err := Open(ws)
	if err != nil {
		tb.Fatal(err)
	}
	digests.Lock()
	defer digests.Unlock()
	return len(digests.byDir[st.dir])
}

func listed(tb testing.TB, ws string) map[string]SessionSummary {
	tb.Helper()
	sum, err := ListWorkspaceSessions(context.Background(), ws)
	if err != nil {
		tb.Fatal(err)
	}
	out := map[string]SessionSummary{}
	for _, row := range sum.Sessions {
		out[row.ID] = row
	}
	return out
}

func TestSessionListCachesUntilTheFileChanges(t *testing.T) {
	ws := t.TempDir()
	seedSession(t, ws, "s1", 3, "old")
	seedSession(t, ws, "s2", 2, "other")

	first := listed(t, ws)
	if n := cachedDigests(t, ws); n != 0 {
		t.Fatalf("%d just-written sessions were cached", n)
	}
	ageSession(t, ws, "s1", time.Hour)
	ageSession(t, ws, "s2", time.Hour)
	listed(t, ws)
	if n := cachedDigests(t, ws); n != 2 {
		t.Fatalf("cached %d sessions, want 2", n)
	}
	if again := listed(t, ws); !reflect.DeepEqual(again, first) {
		t.Fatalf("cached list differs:\n%+v\n%+v", again, first)
	}

	// Another Store, as another process would, appends to s1.
	st, err := Open(ws)
	if err != nil {
		t.Fatal(err)
	}
	got, err := st.Get(context.Background(), &session.GetRequest{AppName: AppName, UserID: UserID, SessionID: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	appendText(t, st, got.Session, "new message")
	row := listed(t, ws)["s1"]
	if row.Preview != "new message" || row.Unread != 1 {
		t.Fatalf("stale row after a write: %+v", row)
	}

	if err := st.Delete(context.Background(), &session.DeleteRequest{AppName: AppName, UserID: UserID, SessionID: "s2"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := listed(t, ws)["s2"]; ok {
		t.Fatal("deleted session still listed")
	}
	ageSession(t, ws, "s1", time.Hour)
	listed(t, ws)
	if n := cachedDigests(t, ws); n != 1 {
		t.Fatalf("deleted session stayed in the cache: %d entries", n)
	}
}

func BenchmarkListWorkspaceSessions(b *testing.B) {
	ws := b.TempDir()
	for i := 0; i < 20; i++ {
		id := fmt.Sprintf("s%d", i)
		seedSession(b, ws, id, 60, "some reasonably sized chat message for the transcript")
		ageSession(b, ws, id, time.Hour)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := ListWorkspaceSessions(context.Background(), ws); err != nil {
			b.Fatal(err)
		}
	}
}
