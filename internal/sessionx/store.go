// Package sessionx persists ADK sessions as JSON files under .hivemind/sessions
// so a later process can resume the same conversation. ADK ships in-memory,
// database and Vertex session services; this file backend keeps the static
// binary free of a database server.
package sessionx

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"iter"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"google.golang.org/adk/v2/session"
	"google.golang.org/genai"

	"github.com/gilvan-Borges/HiveMind/internal/fslockx"
	"github.com/gilvan-Borges/HiveMind/internal/strx"
	"github.com/gilvan-Borges/HiveMind/internal/workspace"
)

const (
	// AppName is the ADK application id stored with every session.
	AppName = "hivemind"
	// UserID is the local operator. The CLI is single-user.
	UserID = "local"

	// indexTimestampSlack bounds how far index.json may lag behind a session
	// file when UpdatedAt is the only field that changed. An event that only
	// bumps the timestamp by less than this does not rewrite the index.
	indexTimestampSlack = time.Second
	// indexLockTimeout is how long an index rewrite waits for the
	// cross-process lock before going on without it.
	indexLockTimeout = 500 * time.Millisecond
	// indexLockBackoff is how long the lock is skipped after one timeout, so a
	// filesystem without advisory locks does not stall every append.
	indexLockBackoff = 30 * time.Second
)

// Meta is the summary shown by `hivemind session list` and IDE session telemetry.
type Meta struct {
	ID               string    `json:"id"`
	UpdatedAt        time.Time `json:"updatedAt"`
	Objective        string    `json:"objective,omitempty"`
	JiraKey          string    `json:"jiraKey,omitempty"`
	InputTokens      int64     `json:"inputTokens,omitempty"`
	OutputTokens     int64     `json:"outputTokens,omitempty"`
	TotalTokens      int64     `json:"totalTokens,omitempty"`
	CachedReadTokens int64     `json:"cachedReadTokens,omitempty"`
	// Kind is "hive" when the Agent Hive owns the thread. Empty means a team run.
	Kind string `json:"kind,omitempty"`
}

// Store implements session.Service on top of one JSON file per session.
//
// Several Stores (in this process and in others) can point at the same
// directory, so index.json is shared state: a Store never rewrites it from
// memory alone, it merges with what is on disk first (see syncIndexLocked).
type Store struct {
	dir   string
	mu    sync.Mutex
	live  map[string]*fileSession
	metas map[string]Meta
	// synced is index.json as this Store last read or wrote it.
	synced map[string]Meta
	// dirty holds the sessions this Store persisted since its last index
	// write. Only those win a merge; every other entry follows the disk.
	dirty map[string]struct{}
	// deleted holds sessions this Store removed while index.json still lists
	// them, so a merge does not bring them back.
	deleted     map[string]struct{}
	indexLoaded bool
}

// Open creates the external session directory for workspaceRoot if it does not exist,
// migrating any legacy <workspaceRoot>/.hivemind/sessions files automatically.
func Open(workspaceRoot string) (*Store, error) {
	dir := workspace.SessionsDir(workspaceRoot)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &Store{
		dir:     dir,
		live:    map[string]*fileSession{},
		metas:   map[string]Meta{},
		synced:  map[string]Meta{},
		dirty:   map[string]struct{}{},
		deleted: map[string]struct{}{},
	}, nil
}

// Create implements session.Service.
func (s *Store) Create(ctx context.Context, req *session.CreateRequest) (*session.CreateResponse, error) {
	if req.AppName == "" || req.UserID == "" {
		return nil, fmt.Errorf("app_name e user_id são obrigatórios")
	}
	id := strings.TrimSpace(req.SessionID)
	if id == "" {
		id = newID()
	}
	if !validSessionID(id) {
		return nil, fmt.Errorf("session_id inválido: %q", id)
	}
	s.mu.Lock()
	if _, ok := s.live[id]; ok {
		s.mu.Unlock()
		return nil, fmt.Errorf("sessão %s já existe", id)
	}
	if _, err := os.Stat(s.path(id)); err == nil {
		s.mu.Unlock()
		return nil, fmt.Errorf("sessão %s já existe", id)
	}
	fs := &fileSession{
		id:        id,
		appName:   req.AppName,
		userID:    req.UserID,
		state:     maps.Clone(req.State),
		updatedAt: time.Now().UTC(),
		store:     s,
	}
	if fs.state == nil {
		fs.state = map[string]any{}
	}
	fs.objective, _ = fs.state["objective"].(string)
	fs.jiraKey, _ = fs.state["jira_key"].(string)
	s.live[id] = fs
	s.mu.Unlock()

	if err := fs.persist(); err != nil {
		s.mu.Lock()
		delete(s.live, id)
		s.mu.Unlock()
		return nil, err
	}
	return &session.CreateResponse{Session: fs}, nil
}

// Get implements session.Service.
func (s *Store) Get(_ context.Context, req *session.GetRequest) (*session.GetResponse, error) {
	if req.AppName == "" || req.UserID == "" || req.SessionID == "" {
		return nil, fmt.Errorf("app_name, user_id e session_id são obrigatórios")
	}
	if !validSessionID(req.SessionID) {
		return nil, fmt.Errorf("session_id inválido: %q", req.SessionID)
	}
	s.mu.Lock()
	fs, ok := s.live[req.SessionID]
	if !ok {
		loaded, err := s.load(req.SessionID)
		if err != nil {
			s.mu.Unlock()
			return nil, err
		}
		fs = loaded
		s.live[req.SessionID] = fs
	} else {
		fs.mu.Lock()
		sanitizeSessionEventCallIDs(fs.events)
		fs.mu.Unlock()
	}
	s.mu.Unlock()
	if fs.appName != req.AppName || fs.userID != req.UserID {
		return nil, fmt.Errorf("%w: %s", session.ErrNotFound, req.SessionID)
	}
	return &session.GetResponse{Session: &filteredSession{fileSession: fs, after: req.After, recent: req.NumRecentEvents}}, nil
}

// List implements session.Service. Events are omitted here; Get loads them.
func (s *Store) List(context.Context, *session.ListRequest) (*session.ListResponse, error) {
	metas, err := s.ListMeta()
	if err != nil {
		return nil, err
	}
	out := make([]session.Session, 0, len(metas))
	for _, m := range metas {
		out = append(out, &fileSession{
			id:        m.ID,
			appName:   AppName,
			userID:    UserID,
			updatedAt: m.UpdatedAt,
			state:     map[string]any{},
		})
	}
	return &session.ListResponse{Sessions: out}, nil
}

// Delete implements session.Service.
func (s *Store) Delete(_ context.Context, req *session.DeleteRequest) error {
	if req == nil || !validSessionID(req.SessionID) {
		return fmt.Errorf("session_id inválido")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.ensureIndexLocked()
	// A file that stays behind would be listed again by the next Store that
	// reconciles the index with the directory, so report it instead.
	if err := os.Remove(s.path(req.SessionID)); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remover sessão %s: %w", req.SessionID, err)
	}
	delete(s.live, req.SessionID)
	delete(s.metas, req.SessionID)
	if s.deleted == nil {
		s.deleted = map[string]struct{}{}
	}
	s.deleted[req.SessionID] = struct{}{}
	s.writeIndexLocked()
	return nil
}

func validSessionID(id string) bool {
	trimmed := strings.TrimSpace(id)
	// index.json and reads.json live next to the session files.
	if trimmed == "" || trimmed != id || strings.EqualFold(trimmed, "index") || strings.EqualFold(trimmed, "reads") {
		return false
	}
	if strings.Contains(trimmed, "..") || strings.ContainsAny(trimmed, `/\:*?"<>|`) {
		return false
	}
	return true
}

// AppendEvent implements session.Service.
func (s *Store) AppendEvent(ctx context.Context, cur session.Session, event *session.Event) error {
	if cur == nil || event == nil {
		return fmt.Errorf("sessão e evento são obrigatórios")
	}
	if event.Partial {
		return nil
	}
	fs, ok := unwrap(cur)
	if !ok {
		return fmt.Errorf("tipo de sessão inesperado: %T", cur)
	}
	if event.ID == "" {
		event.ID = newID()
	}
	if event.Timestamp.IsZero() {
		event.Timestamp = time.Now().UTC()
	}
	fs.mu.Lock()
	if fs.state == nil {
		fs.state = map[string]any{}
	}
	for k, v := range event.Actions.StateDelta {
		fs.state[k] = v
	}
	fs.events = append(fs.events, cloneEvent(event))
	fs.tokens.add(event)
	fs.updatedAt = event.Timestamp
	fs.mu.Unlock()
	return fs.persist()
}

// ListMeta returns session summaries, newest last. It includes sessions that
// other Stores of the same directory created after this one loaded the index.
func (s *Store) ListMeta() ([]Meta, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.indexLoaded {
		// Best effort: on a read error the last known list is still served.
		_ = s.syncIndexLocked(false)
	} else if err := s.ensureIndexLocked(); err != nil {
		return nil, err
	}
	return sortedMetas(s.metas), nil
}

// sortedMetas returns the entries oldest first. Ties are broken by ID so the
// order does not depend on map iteration.
func sortedMetas(metas map[string]Meta) []Meta {
	entries := make([]Meta, 0, len(metas))
	for _, m := range metas {
		entries = append(entries, m)
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].UpdatedAt.Equal(entries[j].UpdatedAt) {
			return entries[i].ID < entries[j].ID
		}
		return entries[i].UpdatedAt.Before(entries[j].UpdatedAt)
	})
	return entries
}

// SetObjective updates the fields shown in the session list and the state keys
// the agents read.
func SetObjective(sess session.Session, objective, jiraKey string) error {
	fs, ok := unwrap(sess)
	if !ok {
		return fmt.Errorf("sessão não persistente")
	}
	fs.mu.Lock()
	if fs.state == nil {
		fs.state = map[string]any{}
	}
	fs.state["objective"] = objective
	fs.state["jira_key"] = jiraKey
	fs.objective = objective
	fs.jiraKey = jiraKey
	fs.updatedAt = time.Now().UTC()
	fs.mu.Unlock()
	return fs.persist()
}

// UpdateState updates multiple state keys on sess and persists the snapshot to disk.
func UpdateState(sess session.Session, updates map[string]any) error {
	fs, ok := unwrap(sess)
	if !ok {
		for k, v := range updates {
			_ = sess.State().Set(k, v)
		}
		return nil
	}
	fs.mu.Lock()
	if fs.state == nil {
		fs.state = map[string]any{}
	}
	for k, v := range updates {
		fs.state[k] = v
	}
	fs.updatedAt = time.Now().UTC()
	fs.mu.Unlock()
	return fs.persist()
}

// CompactOldToolOutputs trims bulky FunctionResponse payloads (such as read_file,
// git_diff, and run_shell outputs) from older session turns while keeping the most
// recent keepRecentEvents events intact. This prevents prompt token explosion across
// multi-turn conversations.
func CompactOldToolOutputs(sess session.Session, keepRecentEvents int) error {
	fs, ok := unwrap(sess)
	if !ok {
		return nil
	}
	if keepRecentEvents <= 0 {
		keepRecentEvents = 8
	}
	const maxOldToolOutputBytes = 420
	const maxOldToolArgBytes = 240
	fs.mu.Lock()
	cutoff := len(fs.events) - keepRecentEvents
	if cutoff <= 0 {
		fs.mu.Unlock()
		return nil
	}
	changed := false
	for i := 0; i < cutoff; i++ {
		orig := fs.events[i]
		if orig == nil || orig.LLMResponse.Content == nil {
			continue
		}
		ev := cloneEvent(orig)
		eventChanged := false
		for _, part := range ev.LLMResponse.Content.Parts {
			if part == nil {
				continue
			}
			// A write_file/write_doc call carries the entire file body in its
			// arguments. Replaying that content in every later prompt is one of
			// the largest avoidable costs of a multi-agent run; the file itself
			// is already in the worktree.
			if part.FunctionCall != nil && len(part.FunctionCall.Args) > 0 {
				switch part.FunctionCall.Name {
				case "write_file", "write_doc":
					if content, ok := part.FunctionCall.Args["content"].(string); ok && len(content) > maxOldToolArgBytes {
						part.FunctionCall.Args["content"] = fmt.Sprintf("…(conteúdo de %d bytes compactado; arquivo já gravado na worktree)", len(content))
						eventChanged = true
					}
				case "edit_file":
					for _, field := range []string{"old_text", "new_text"} {
						if txt, ok := part.FunctionCall.Args[field].(string); ok && len(txt) > maxOldToolArgBytes {
							part.FunctionCall.Args[field] = fmt.Sprintf("…(trecho de %d bytes compactado; edição já aplicada na worktree)", len(txt))
							eventChanged = true
						}
					}
				}
			}
			if part.FunctionResponse == nil || part.FunctionResponse.Response == nil {
				continue
			}
			for k, val := range part.FunctionResponse.Response {
				strVal, isStr := val.(string)
				if !isStr || len(strVal) <= maxOldToolOutputBytes {
					continue
				}
				part.FunctionResponse.Response[k] = strx.TruncateBytes(
					strVal,
					maxOldToolOutputBytes,
					"\n…(saída de turno anterior compactada para economia de tokens)",
				)
				eventChanged = true
			}
		}
		if eventChanged {
			fs.events[i] = ev
			changed = true
		}
	}
	if !changed {
		fs.mu.Unlock()
		return nil
	}
	fs.mu.Unlock()
	return fs.persist()
}

func unwrap(sess session.Session) (*fileSession, bool) {
	switch s := sess.(type) {
	case *fileSession:
		return s, true
	case *filteredSession:
		return s.fileSession, true
	default:
		return nil, false
	}
}

func (s *Store) path(id string) string { return filepath.Join(s.dir, id+".json") }

func (s *Store) indexPath() string { return filepath.Join(s.dir, "index.json") }

func (s *Store) load(id string) (*fileSession, error) {
	data, err := os.ReadFile(s.path(id))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%w: %s", session.ErrNotFound, id)
		}
		return nil, err
	}
	var rec record
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, fmt.Errorf("ler sessão %s: %w", id, err)
	}
	sanitizeSessionEventCallIDs(rec.Events)
	fs := &fileSession{
		id:        rec.ID,
		appName:   rec.AppName,
		userID:    rec.UserID,
		state:     rec.State,
		events:    rec.Events,
		updatedAt: rec.UpdatedAt,
		objective: rec.Objective,
		jiraKey:   rec.JiraKey,
		tokens:    sumTokens(rec.Events),
		store:     s,
	}
	if fs.state == nil {
		fs.state = map[string]any{}
	}
	return fs, nil
}

// sanitizeSessionEventCallIDs repairs legacy persisted sessions that contain
// duplicate FunctionCall IDs across turns (e.g. "agy-1", "call_01", "call_02")
// or within parallel batches, as well as orphaned FunctionResponses.
// Duplicate or orphaned IDs cause OpenAI/OpenRouter adapters to fail with
// `received function response for unknown or already completed call id` and cause ADK's
// history rearrangement to swap/duplicate tool responses across turns.
func sanitizeSessionEventCallIDs(events []*session.Event) {
	if len(events) == 0 {
		return
	}
	type pendingCall struct {
		origID string
		newID  string
		name   string
		used   bool
	}
	usedCallIDs := make(map[string]bool)
	var pending []pendingCall

	for ei, ev := range events {
		if ev == nil || ev.LLMResponse.Content == nil {
			continue
		}
		hasCalls := false
		for _, p := range ev.LLMResponse.Content.Parts {
			if p != nil && p.FunctionCall != nil {
				hasCalls = true
				break
			}
		}
		if hasCalls {
			// Starting a new model tool-call turn resets any stale unmatched calls from earlier turns.
			pending = nil
		}

		var keptParts []*genai.Part
		partsChanged := false
		for pi, part := range ev.LLMResponse.Content.Parts {
			if part == nil {
				continue
			}
			if fc := part.FunctionCall; fc != nil {
				origID := strings.TrimSpace(fc.ID)
				newID := origID
				if newID == "" || usedCallIDs[newID] {
					newID = fmt.Sprintf("hm-call-%d-%d", ei, pi)
				}
				usedCallIDs[newID] = true
				if fc.ID != newID {
					fixedPart, fixedCall := *part, *fc
					fixedCall.ID = newID
					fixedPart.FunctionCall = &fixedCall
					part = &fixedPart
					partsChanged = true
				}
				pending = append(pending, pendingCall{
					origID: origID,
					newID:  newID,
					name:   strings.TrimSpace(fc.Name),
				})
				keptParts = append(keptParts, part)
				continue
			}
			if fr := part.FunctionResponse; fr != nil {
				origID := strings.TrimSpace(fr.ID)
				frName := strings.TrimSpace(fr.Name)
				matchedIdx := -1
				// 1. Match by exact original ID + tool Name first.
				for i := range pending {
					if !pending[i].used && pending[i].origID == origID && (frName == "" || strings.EqualFold(pending[i].name, frName)) {
						matchedIdx = i
						break
					}
				}
				// 2. Match by exact original ID alone.
				if matchedIdx < 0 && origID != "" {
					for i := range pending {
						if !pending[i].used && pending[i].origID == origID {
							matchedIdx = i
							break
						}
					}
				}
				// 3. Match by tool Name if original IDs collided in a parallel batch.
				if matchedIdx < 0 && frName != "" {
					for i := range pending {
						if !pending[i].used && strings.EqualFold(pending[i].name, frName) {
							matchedIdx = i
							break
						}
					}
				}
				if matchedIdx >= 0 {
					pending[matchedIdx].used = true
					if newID := pending[matchedIdx].newID; fr.ID != newID {
						fixedPart, fixedResp := *part, *fr
						fixedResp.ID = newID
						fixedPart.FunctionResponse = &fixedResp
						part = &fixedPart
						partsChanged = true
					}
					keptParts = append(keptParts, part)
				} else {
					// Orphaned FunctionResponse with no pending FunctionCall: drop it so OpenAI/OpenRouter
					// CallTracker never fails with "unknown or already completed call id".
					partsChanged = true
				}
				continue
			}
			keptParts = append(keptParts, part)
		}
		if partsChanged {
			if len(keptParts) == 0 {
				keptParts = []*genai.Part{{Text: "ok"}}
			}
			// Copy on write: persist and the readers of an open session use the
			// same event pointers without holding the session lock.
			fixedEvent, fixedContent := *ev, *ev.LLMResponse.Content
			fixedContent.Parts = keptParts
			fixedEvent.LLMResponse.Content = &fixedContent
			events[ei] = &fixedEvent
		}
	}
}

// readIndexFile reads index.json. ok is false when the file is missing or is
// not valid JSON; both mean "rebuild from the session files". err is only an
// I/O failure.
func (s *Store) readIndexFile() (metas []Meta, ok bool, err error) {
	data, err := os.ReadFile(s.indexPath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	var idx struct {
		Sessions []Meta `json:"sessions"`
	}
	if err := json.Unmarshal(data, &idx); err != nil {
		return nil, false, nil
	}
	return idx.Sessions, true, nil
}

// sessionFilesLocked lists the session IDs that have a file in the directory.
func (s *Store) sessionFilesLocked() (map[string]struct{}, bool) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, false
	}
	ids := make(map[string]struct{}, len(entries))
	for _, e := range entries {
		id, isJSON := strings.CutSuffix(e.Name(), ".json")
		if !isJSON || e.IsDir() || !validSessionID(id) {
			continue
		}
		ids[id] = struct{}{}
	}
	return ids, true
}

// metaFromFile builds the index entry of a session from its file. It is the
// slow path, used only for a session file the index does not list.
func (s *Store) metaFromFile(id string) (Meta, bool) {
	fs, err := s.load(id)
	if err != nil || fs.id != id {
		return Meta{}, false
	}
	return fs.metaNoLock(), true
}

func metaEqual(a, b Meta) bool {
	return a.UpdatedAt.Equal(b.UpdatedAt) && sameMetaIgnoringTime(a, b)
}

func sameMetaIgnoringTime(a, b Meta) bool {
	a.UpdatedAt, b.UpdatedAt = time.Time{}, time.Time{}
	return a == b
}

func metasEqual(a, b map[string]Meta) bool {
	if len(a) != len(b) {
		return false
	}
	for id, m := range a {
		other, ok := b[id]
		if !ok || !metaEqual(m, other) {
			return false
		}
	}
	return true
}

// syncIndexLocked merges index.json from disk into s.metas. Caller holds s.mu.
//
// Entries this Store persisted since its last index write (s.dirty) win, unless
// another Store indexed a newer state of the same session meanwhile. Every
// other entry comes from disk, so sessions created, updated or removed by
// another Store show up here instead of being overwritten on the next write.
// With scanDir, or when the index is missing or corrupt, the directory is also
// read: entries whose file is gone are dropped and session files the index
// does not list are added back.
func (s *Store) syncIndexLocked(scanDir bool) error {
	disk, ok, err := s.readIndexFile()
	if err != nil {
		return err
	}
	var files map[string]struct{}
	scanned := false
	if scanDir || !ok {
		files, scanned = s.sessionFilesLocked()
	}
	exists := func(id string) bool {
		if scanned {
			_, found := files[id]
			return found
		}
		_, statErr := os.Stat(s.path(id))
		return statErr == nil
	}
	if s.deleted == nil {
		s.deleted = map[string]struct{}{}
	}

	merged := make(map[string]Meta, len(disk)+len(s.metas))
	synced := make(map[string]Meta, len(disk))
	for _, m := range disk {
		if !validSessionID(m.ID) {
			continue
		}
		synced[m.ID] = m
		if _, gone := s.deleted[m.ID]; gone {
			continue
		}
		if scanned && !exists(m.ID) {
			// Listed but the file is gone: keep it out of the next write too.
			s.deleted[m.ID] = struct{}{}
			continue
		}
		merged[m.ID] = m
	}
	for id, mine := range s.metas {
		_, onDisk := merged[id]
		if _, changedHere := s.dirty[id]; !changedHere {
			// Not changed here: the disk decides, removal included. Without a
			// usable index the entries already known are kept instead.
			if ok || onDisk {
				continue
			}
		} else if theirs, prev := merged[id], s.synced[id]; onDisk && !metaEqual(theirs, prev) && theirs.UpdatedAt.After(mine.UpdatedAt) {
			// Changed here, but another Store that also has the session open
			// indexed a newer state since our last sync: the newest wins.
			delete(s.dirty, id)
			continue
		}
		if !onDisk && !exists(id) {
			continue
		}
		merged[id] = mine
	}
	for id := range files {
		if _, known := merged[id]; known {
			continue
		}
		if _, gone := s.deleted[id]; gone {
			continue
		}
		if m, found := s.metaFromFile(id); found {
			merged[id] = m
		}
	}
	// A tombstone is only needed while the index still lists the session.
	for id := range s.deleted {
		if _, listed := synced[id]; !listed {
			delete(s.deleted, id)
		}
	}
	s.metas, s.synced = merged, synced
	return nil
}

// ensureIndexLocked loads the index once per Store, reconciled with the
// session files; a missing, corrupt or incomplete index.json is written back
// repaired.
func (s *Store) ensureIndexLocked() error {
	if s.indexLoaded {
		return nil
	}
	if s.metas == nil {
		s.metas = map[string]Meta{}
	}
	if err := s.flushIndexLocked(true); err != nil {
		return err
	}
	s.indexLoaded = true
	return nil
}

// writeIndexLocked rewrites index.json. Caller holds s.mu.
// It must not lock a fileSession.
func (s *Store) writeIndexLocked() {
	_ = s.ensureIndexLocked()
	_ = s.flushIndexLocked(false)
}

// flushIndexLocked merges with the index on disk and writes the result when it
// differs, under the cross-process lock so two Stores do not interleave read
// and write. When index.json exists but cannot be read (on Windows, for
// instance, while another process replaces it) nothing is written, since the
// entries in memory alone could erase another Store's sessions. The changes
// stay dirty for the next write, and the session files are already on disk.
func (s *Store) flushIndexLocked(scanDir bool) error {
	release := lockIndex(s.indexPath())
	defer release()
	if err := s.syncIndexLocked(scanDir); err != nil {
		return err
	}
	if metasEqual(s.metas, s.synced) {
		clear(s.dirty)
		return nil
	}
	data, err := json.MarshalIndent(struct {
		Sessions []Meta `json:"sessions"`
	}{Sessions: sortedMetas(s.metas)}, "", "  ")
	if err != nil {
		return nil
	}
	if err := atomicWrite(s.indexPath(), data); err != nil {
		return nil
	}
	s.synced = maps.Clone(s.metas)
	clear(s.dirty)
	clear(s.deleted)
	return nil
}

// indexWriteDueLocked reports whether meta must reach index.json now. A meta
// that differs from the indexed one only by an UpdatedAt less than
// indexTimestampSlack newer can wait for the next write.
func (s *Store) indexWriteDueLocked(meta Meta) bool {
	prev, ok := s.synced[meta.ID]
	if !ok || !sameMetaIgnoringTime(prev, meta) {
		return true
	}
	ahead := meta.UpdatedAt.Sub(prev.UpdatedAt)
	return ahead < 0 || ahead >= indexTimestampSlack
}

// indexLock is the in-process side of the lock of one index.json. Stores of the
// same process queue on mu, so only other processes are left to the polling
// file lock.
type indexLock struct {
	mu sync.Mutex
	// retryAt is when the file lock is tried again after a timeout. It belongs
	// to this index alone: the others must not lose their protection.
	retryAt time.Time
}

var indexLocks sync.Map // index path -> *indexLock

// lockIndex serialises the read-merge-write of index.json across the Stores of
// this process and, through the lock file, of other processes. It never fails:
// when the file lock cannot be taken in time the caller goes on without it,
// which is no worse than the merge alone.
func lockIndex(path string) func() {
	v, _ := indexLocks.LoadOrStore(path, &indexLock{})
	l := v.(*indexLock)
	l.mu.Lock()
	start := time.Now()
	if start.Before(l.retryAt) {
		return l.mu.Unlock
	}
	release, err := fslockx.Lock(path, indexLockTimeout)
	if err != nil || release == nil {
		return l.mu.Unlock
	}
	if time.Since(start) >= indexLockTimeout {
		l.retryAt = start.Add(indexLockBackoff)
	}
	return func() {
		release()
		l.mu.Unlock()
	}
}

// record is the session file. recordHead holds every field but the events so
// encode can write the events one at a time.
type record struct {
	recordHead
	Events []*session.Event `json:"events"`
}

type recordHead struct {
	ID        string         `json:"id"`
	AppName   string         `json:"appName"`
	UserID    string         `json:"userId"`
	UpdatedAt time.Time      `json:"updatedAt"`
	Objective string         `json:"objective,omitempty"`
	JiraKey   string         `json:"jiraKey,omitempty"`
	State     map[string]any `json:"state"`
}

// encode writes rec as the JSON document json.Marshal(rec) would produce, apart
// from a line break after each event. Marshalling the record in one call
// builds the whole document in a buffer that is regrown and thrown away on
// every append; here only one event is in memory at a time.
func (rec record) encode(w io.Writer) error {
	head, err := json.Marshal(rec.recordHead)
	if err != nil {
		return err
	}
	bw := bufio.NewWriterSize(w, 64<<10)
	_, _ = bw.Write(head[:len(head)-1]) // reopen the object: drop the closing brace
	_, _ = bw.WriteString(`,"events":`)
	if rec.Events == nil {
		_, _ = bw.WriteString("null")
	} else {
		_ = bw.WriteByte('[')
		enc := json.NewEncoder(bw)
		for i, ev := range rec.Events {
			if i > 0 {
				_ = bw.WriteByte(',')
			}
			if err := enc.Encode(ev); err != nil {
				return err
			}
		}
		_ = bw.WriteByte(']')
	}
	_, _ = bw.WriteString("}\n")
	return bw.Flush()
}

type fileSession struct {
	mu        sync.RWMutex
	writeMu   sync.Mutex
	id        string
	appName   string
	userID    string
	state     map[string]any
	events    []*session.Event
	updatedAt time.Time
	objective string
	jiraKey   string
	// tokens is the usage total of events. Every path that adds an event must
	// update it (see AppendEvent and load).
	tokens tokenTotals
	store  *Store
}

// tokenTotals is the usage summary the index stores for a session.
type tokenTotals struct {
	in, out, total, cached int64
}

func (t *tokenTotals) add(ev *session.Event) {
	if ev == nil || ev.Partial || ev.LLMResponse.UsageMetadata == nil {
		return
	}
	u := ev.LLMResponse.UsageMetadata
	t.in += int64(u.PromptTokenCount)
	t.out += int64(u.CandidatesTokenCount)
	t.cached += int64(u.CachedContentTokenCount)
	total := int64(u.TotalTokenCount)
	if total == 0 && (u.PromptTokenCount > 0 || u.CandidatesTokenCount > 0) {
		total = int64(u.PromptTokenCount) + int64(u.CandidatesTokenCount)
	}
	t.total += total
}

func sumTokens(events []*session.Event) tokenTotals {
	var t tokenTotals
	for _, ev := range events {
		t.add(ev)
	}
	return t
}

func (s *fileSession) ID() string      { return s.id }
func (s *fileSession) AppName() string { return s.appName }
func (s *fileSession) UserID() string  { return s.userID }
func (s *fileSession) LastUpdateTime() time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.updatedAt
}
func (s *fileSession) State() session.State { return &memState{mu: &s.mu, m: s.state} }
func (s *fileSession) Events() session.Events {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cp := make([]*session.Event, 0, len(s.events))
	for _, ev := range s.events {
		cp = append(cp, cloneEvent(ev))
	}
	return eventList(cp)
}

func cloneEvent(ev *session.Event) *session.Event {
	if ev == nil {
		return nil
	}
	cp := *ev
	if ev.Actions.StateDelta != nil {
		cp.Actions.StateDelta = maps.Clone(ev.Actions.StateDelta)
	}
	if ev.LLMResponse.Content != nil {
		c := *ev.LLMResponse.Content
		if len(ev.LLMResponse.Content.Parts) > 0 {
			c.Parts = make([]*genai.Part, len(ev.LLMResponse.Content.Parts))
			for i, p := range ev.LLMResponse.Content.Parts {
				if p == nil {
					continue
				}
				pc := *p
				if p.FunctionCall != nil {
					fc := *p.FunctionCall
					fc.Args = maps.Clone(p.FunctionCall.Args)
					pc.FunctionCall = &fc
				}
				if p.FunctionResponse != nil {
					fr := *p.FunctionResponse
					fr.Response = maps.Clone(p.FunctionResponse.Response)
					pc.FunctionResponse = &fr
				}
				c.Parts[i] = &pc
			}
		}
		cp.LLMResponse.Content = &c
	}
	return &cp
}

func (s *fileSession) metaNoLock() Meta {
	kind, _ := s.state["conversationKind"].(string)
	return Meta{
		ID:               s.id,
		UpdatedAt:        s.updatedAt,
		Objective:        s.objective,
		JiraKey:          s.jiraKey,
		InputTokens:      s.tokens.in,
		OutputTokens:     s.tokens.out,
		TotalTokens:      s.tokens.total,
		CachedReadTokens: s.tokens.cached,
		Kind:             kind,
	}
}

// persist writes the session file and, when the index entry changed, the index.
// The file is compact JSON; older indented files are read the same way.
func (s *fileSession) persist() error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	s.mu.RLock()
	rec := s.snapshot()
	meta := s.metaNoLock()
	s.mu.RUnlock()

	if err := atomicWriteFunc(s.store.path(s.id), rec.encode); err != nil {
		return err
	}
	s.store.mu.Lock()
	_ = s.store.ensureIndexLocked()
	s.store.metas[s.id] = meta
	if s.store.dirty == nil {
		s.store.dirty = map[string]struct{}{}
	}
	s.store.dirty[s.id] = struct{}{}
	// The file exists again, whatever this Store deleted before.
	delete(s.store.deleted, s.id)
	if s.store.indexWriteDueLocked(meta) {
		_ = s.store.flushIndexLocked(false)
	}
	s.store.mu.Unlock()
	return nil
}

func (s *fileSession) snapshot() record {
	state := map[string]any{}
	for k, v := range s.state {
		if strings.HasPrefix(k, session.KeyPrefixTemp) {
			continue
		}
		state[k] = v
	}
	events := append([]*session.Event(nil), s.events...)
	return record{
		recordHead: recordHead{
			ID: s.id, AppName: s.appName, UserID: s.userID, UpdatedAt: s.updatedAt,
			Objective: s.objective, JiraKey: s.jiraKey, State: state,
		},
		Events: events,
	}
}

// filteredSession applies GetRequest filters without copying the backing store.
type filteredSession struct {
	*fileSession
	after  time.Time
	recent int
}

func (f *filteredSession) Events() session.Events {
	all := f.fileSession.Events()
	list := make([]*session.Event, 0, all.Len())
	for i := 0; i < all.Len(); i++ {
		ev := all.At(i)
		if ev == nil {
			continue
		}
		if !f.after.IsZero() && ev.Timestamp.Before(f.after) {
			continue
		}
		list = append(list, ev)
	}
	if f.recent > 0 && len(list) > f.recent {
		list = list[len(list)-f.recent:]
	}
	return eventList(list)
}

type eventList []*session.Event

func (e eventList) All() iter.Seq[*session.Event] {
	return func(yield func(*session.Event) bool) {
		for _, ev := range e {
			if !yield(ev) {
				return
			}
		}
	}
}
func (e eventList) Len() int { return len(e) }
func (e eventList) At(i int) *session.Event {
	if i < 0 || i >= len(e) {
		return nil
	}
	return e[i]
}

type memState struct {
	mu *sync.RWMutex
	m  map[string]any
}

func (s *memState) Get(key string) (any, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.m[key]
	if !ok {
		return nil, session.ErrStateKeyNotExist
	}
	return v, nil
}

func (s *memState) Set(key string, value any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		return fmt.Errorf("estado nulo")
	}
	s.m[key] = value
	return nil
}

func (s *memState) All() iter.Seq2[string, any] {
	s.mu.RLock()
	cp := maps.Clone(s.m)
	s.mu.RUnlock()
	return func(yield func(string, any) bool) {
		for k, v := range cp {
			if !yield(k, v) {
				return
			}
		}
	}
}

func newID() string {
	buf := make([]byte, 6)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}

func atomicWrite(path string, data []byte) error {
	return atomicWriteFunc(path, func(w io.Writer) error {
		_, err := w.Write(data)
		return err
	})
}

// atomicWriteFunc writes what fill produces to a temporary file and renames it
// over path.
func atomicWriteFunc(path string, fill func(io.Writer) error) error {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_ = f.Chmod(0o600)
	if err := fill(f); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt*10) * time.Millisecond)
		}
		if err := os.Rename(tmp, path); err == nil {
			return nil
		} else {
			lastErr = err
		}
	}
	_ = os.Remove(tmp)
	return lastErr
}

// Compile-time check.
var _ session.Service = (*Store)(nil)
