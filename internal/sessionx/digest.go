package sessionx

import (
	"context"
	"os"
	"sync"
	"time"

	"google.golang.org/adk/v2/session"
)

// sessionDigest is what the session list needs from a transcript.
type sessionDigest struct {
	inTok, outTok, totTok, cachedTok int64
	preview                          string
	messages                         int
}

type digestEntry struct {
	modTime time.Time
	size    int64
	digest  sessionDigest
}

// digests is shared by every Store of the process because each listing opens a
// new one. An entry is only served while the file still has the same mtime and
// size, so a write by any process invalidates it. Without it every refresh of
// the session list parsed all transcripts of the project.
var digests = struct {
	sync.Mutex
	byDir map[string]map[string]digestEntry
}{byDir: map[string]map[string]digestEntry{}}

// digestMinAge keeps recently written files out of the cache: two writes within
// the clock resolution of the filesystem could leave the same mtime and size.
const digestMinAge = 2 * time.Second

func (s *Store) digest(ctx context.Context, id string) (sessionDigest, bool) {
	before, statErr := os.Stat(s.path(id))
	if statErr == nil {
		digests.Lock()
		e, ok := digests.byDir[s.dir][id]
		digests.Unlock()
		if ok && e.size == before.Size() && e.modTime.Equal(before.ModTime()) {
			return e.digest, true
		}
	}
	got, err := s.Get(ctx, &session.GetRequest{AppName: AppName, UserID: UserID, SessionID: id})
	if err != nil || got.Session == nil {
		return sessionDigest{}, false
	}
	d := digestOf(got.Session)
	// Get may read a newer file than the one in before. The entry then carries
	// the older mtime and the next call simply reads the file again.
	if statErr == nil && time.Since(before.ModTime()) > digestMinAge {
		digests.Lock()
		if digests.byDir[s.dir] == nil {
			digests.byDir[s.dir] = map[string]digestEntry{}
		}
		digests.byDir[s.dir][id] = digestEntry{modTime: before.ModTime(), size: before.Size(), digest: d}
		digests.Unlock()
	}
	return d, true
}

// pruneDigests drops the entries of sessions that left the index.
func (s *Store) pruneDigests(rows []SessionSummary) {
	digests.Lock()
	defer digests.Unlock()
	cached := digests.byDir[s.dir]
	if len(cached) <= len(rows) {
		return
	}
	keep := make(map[string]bool, len(rows))
	for _, row := range rows {
		keep[row.ID] = true
	}
	for id := range cached {
		if !keep[id] {
			delete(cached, id)
		}
	}
}

func digestOf(sess session.Session) sessionDigest {
	var d sessionDigest
	d.preview, d.messages = chatTail(sess)
	evs := sess.Events()
	for i := 0; i < evs.Len(); i++ {
		ev := evs.At(i)
		if ev == nil || ev.Partial || ev.LLMResponse.UsageMetadata == nil {
			continue
		}
		u := ev.LLMResponse.UsageMetadata
		d.inTok += int64(u.PromptTokenCount)
		d.outTok += int64(u.CandidatesTokenCount)
		d.cachedTok += int64(u.CachedContentTokenCount)
		t := int64(u.TotalTokenCount)
		if t == 0 {
			t = int64(u.PromptTokenCount) + int64(u.CandidatesTokenCount)
		}
		d.totTok += t
	}
	return d
}
