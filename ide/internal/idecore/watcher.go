package idecore

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

// FileChangeEvent coalesces debounced filesystem changes under Root.
// Changed holds relative slash paths; when Overflow is true the batch exceeded
// the cap and the receiver should treat the whole workspace as stale.
// GitChanged is true when .git state files (HEAD, index, MERGE_HEAD, REBASE_HEAD) changed.
type FileChangeEvent struct {
	Root       string   `json:"root"`
	Changed    []string `json:"changed"`
	Overflow   bool     `json:"overflow"`
	GitChanged bool     `json:"gitChanged,omitempty"`
}

const (
	watchDebounce = 250 * time.Millisecond
	// watchMaxWait limita o adiamento do debounce: sob escrita contínua (log,
	// build, agente gravando sem pausa de 250ms) o lote ainda sai a cada ~1s em
	// vez de nunca sair.
	watchMaxWait  = time.Second
	watchMaxBatch = 400
	watchMaxDirs  = 4000
)

// FileWatcher recursively watches root for filesystem changes (agents editing
// files, git operations, external tools) and delivers them as debounced,
// coalesced batches to onChange. Directories in ignoredDirs plus .hivemind are
// excluded, mirroring the FileIndex walk. New directories get watches as they
// appear, and root/nested .git directories are watched non-recursively for
// HEAD/index/MERGE_HEAD/REBASE_HEAD transitions.
type FileWatcher struct {
	root     string
	onChange func(FileChangeEvent)

	w        *fsnotify.Watcher
	done     chan struct{}
	once     sync.Once
	mu       sync.Mutex
	pend     map[string]bool
	overflow bool // pend passou de watchMaxBatch: o lote vira "workspace inteiro".
	gitDirty bool
	watched  int // diretórios com watch registrado (teto global watchMaxDirs).
}

// NewFileWatcher constructs a watcher for root. Call Start to begin.
func NewFileWatcher(root string, onChange func(FileChangeEvent)) (*FileWatcher, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(abs)
	if err != nil || !info.IsDir() {
		return nil, err
	}
	if onChange == nil {
		onChange = func(FileChangeEvent) {}
	}
	return &FileWatcher{
		root:     abs,
		onChange: onChange,
		pend:     make(map[string]bool),
		done:     make(chan struct{}),
	}, nil
}

// Start registers the recursive watches and spawns the event loop.
func (fw *FileWatcher) Start() error {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	fw.mu.Lock()
	select {
	case <-fw.done:
		fw.mu.Unlock()
		_ = w.Close()
		return nil
	default:
	}
	if fw.w != nil { // already started
		fw.mu.Unlock()
		_ = w.Close()
		return nil
	}
	fw.w = w
	fw.mu.Unlock()

	// Start the event loop BEFORE walking the directory tree so w.Events is
	// drained immediately on Windows if files change during registration.
	go fw.loop()

	if err := fw.watchTree(fw.root); err != nil {
		fw.Close()
		return err
	}
	fw.watchGitDirs()

	return nil
}

// Close stops the watcher. Safe to call more than once.
func (fw *FileWatcher) Close() {
	fw.once.Do(func() {
		fw.mu.Lock()
		w := fw.w
		fw.w = nil
		fw.mu.Unlock()
		close(fw.done)
		if w != nil {
			_ = w.Close()
		}
	})
}

func (fw *FileWatcher) loop() {
	// O timer só fica armado enquanto há algo pendente: um projeto ocioso não
	// acorda goroutine nenhuma (antes eram 4 despertares/s por projeto aberto,
	// para sempre, mesmo com a janela na bandeja).
	flush := time.NewTimer(time.Hour)
	stopTimer := func() {
		if !flush.Stop() {
			select {
			case <-flush.C:
			default:
			}
		}
	}
	stopTimer()
	defer flush.Stop()
	var firstPending time.Time // início do lote corrente; zero = nada pendente.
	for {
		fw.mu.Lock()
		w := fw.w
		fw.mu.Unlock()
		if w == nil {
			return
		}
		select {
		case <-fw.done:
			return
		case ev, ok := <-w.Events:
			if !ok {
				return
			}
			if !fw.handle(ev) {
				continue // evento ignorado: não adia nem arma o flush.
			}
			now := time.Now()
			if firstPending.IsZero() {
				firstPending = now
			}
			stopTimer()
			flush.Reset(nextFlushDelay(firstPending, now))
		case <-flush.C:
			firstPending = time.Time{}
			fw.emitFlush()
		case err, ok := <-w.Errors:
			if !ok {
				return
			}
			_ = err // watcher keeps running on transient read errors
		}
	}
}

// nextFlushDelay devolve quanto esperar pelo próximo flush: o debounce normal,
// encurtado para que o lote iniciado em firstPending nunca passe de watchMaxWait.
func nextFlushDelay(firstPending, now time.Time) time.Duration {
	wait := watchDebounce
	if left := firstPending.Add(watchMaxWait).Sub(now); left < wait {
		wait = left
	}
	if wait < 0 {
		wait = 0
	}
	return wait
}

// handle registra o evento no lote pendente e informa se algo ficou pendente.
func (fw *FileWatcher) handle(ev fsnotify.Event) bool {
	rel, err := filepath.Rel(fw.root, ev.Name)
	if err != nil {
		return false
	}
	rel = filepath.ToSlash(rel)
	if rel == "." {
		return false
	}
	if isWatchedGitStateRel(rel) {
		fw.mu.Lock()
		fw.gitDirty = true
		fw.mu.Unlock()
		return true
	}
	if (rel == ".git" || strings.HasSuffix(rel, "/.git")) && ev.Has(fsnotify.Create) {
		if info, sErr := os.Stat(ev.Name); sErr == nil && info.IsDir() {
			fw.mu.Lock()
			w := fw.w
			fw.gitDirty = true
			fw.mu.Unlock()
			if w != nil {
				_ = w.Add(ev.Name)
			}
			return true
		}
		return false
	}
	if isIgnoredRelPath(rel) {
		return false
	}
	if ev.Has(fsnotify.Create) {
		if info, err := os.Stat(ev.Name); err == nil && info.IsDir() {
			go fw.watchTree(ev.Name)
		}
	}
	fw.mu.Lock()
	fw.notePendingLocked(rel)
	fw.mu.Unlock()
	return true
}

// notePendingLocked acrescenta rel ao lote. Passado o teto, para de guardar
// caminhos (o receptor trata Overflow como "workspace inteiro mudou"), então
// uma rajada longa não faz o mapa crescer sem limite.
func (fw *FileWatcher) notePendingLocked(rel string) {
	if fw.overflow {
		return
	}
	if len(fw.pend) >= watchMaxBatch && !fw.pend[rel] {
		fw.overflow = true
		fw.pend = make(map[string]bool)
		return
	}
	fw.pend[rel] = true
}

// emitFlush drains the pending batch into one FileChangeEvent. Called from a
// timer flush by the loop; exported for tests.
func (fw *FileWatcher) emitFlush() {
	fw.mu.Lock()
	if len(fw.pend) == 0 && !fw.gitDirty && !fw.overflow {
		fw.mu.Unlock()
		return
	}
	overflow := fw.overflow
	var changed []string
	if !overflow {
		changed = make([]string, 0, len(fw.pend))
		for rel := range fw.pend {
			changed = append(changed, rel)
		}
	}
	gitChanged := fw.gitDirty
	if len(fw.pend) > 0 {
		fw.pend = make(map[string]bool)
	}
	fw.overflow = false
	fw.gitDirty = false
	fw.mu.Unlock()

	sort.Strings(changed)
	fw.onChange(FileChangeEvent{
		Root:       fw.root,
		Changed:    changed,
		Overflow:   overflow,
		GitChanged: gitChanged,
	})
}

// watchGitDirs adds non-recursive watches to <root>/.git and nested repo .git
// folders (up to depth 2) so branch switches and staging changes emit GitChanged
// without watching .git/objects.
func (fw *FileWatcher) watchGitDirs() {
	var scan func(dir string, depth int)
	scan = func(dir string, depth int) {
		select {
		case <-fw.done:
			return
		default:
		}
		fw.mu.Lock()
		w := fw.w
		fw.mu.Unlock()
		if w == nil {
			return
		}
		gitDir := filepath.Join(dir, ".git")
		if info, err := os.Stat(gitDir); err == nil && info.IsDir() {
			_ = w.Add(gitDir)
		}
		if depth >= 2 {
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			name := entry.Name()
			if shouldSkipRepoScanDir(name) {
				continue
			}
			scan(filepath.Join(dir, name), depth+1)
		}
	}
	scan(fw.root, 0)
}

func isWatchedGitStateRel(rel string) bool {
	clean := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(rel)), "./")
	var rest string
	switch {
	case strings.HasPrefix(clean, ".git/"):
		rest = clean[len(".git/"):]
	default:
		if idx := strings.LastIndex(clean, "/.git/"); idx >= 0 {
			rest = clean[idx+len("/.git/"):]
		} else {
			return false
		}
	}
	switch rest {
	case "HEAD", "index", "MERGE_HEAD", "REBASE_HEAD":
		return true
	default:
		return false
	}
}

func (fw *FileWatcher) watchTree(dir string) error {
	return filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !d.IsDir() {
			return nil
		}
		select {
		case <-fw.done:
			return filepath.SkipAll
		default:
		}
		if path != dir {
			if ignoredDirs[d.Name()] || d.Name() == ".hivemind" {
				return filepath.SkipDir
			}
		}
		fw.mu.Lock()
		w := fw.w
		full := fw.watched >= watchMaxDirs
		fw.mu.Unlock()
		if w == nil {
			return filepath.SkipAll
		}
		if full {
			// O contador não decresce quando diretórios somem (o SO remove o
			// watch sozinho), então antes de desistir reconta o que está de fato
			// registrado.
			live := len(w.WatchList())
			fw.mu.Lock()
			fw.watched = live
			fw.mu.Unlock()
			if live >= watchMaxDirs {
				return filepath.SkipAll
			}
		}
		if err := w.Add(path); err != nil {
			return nil // unreadable or already removed; keep walking
		}
		fw.mu.Lock()
		fw.watched++
		fw.mu.Unlock()
		return nil
	})
}

// isIgnoredRelPath reports whether a workspace-relative slash path touches an
// excluded directory (ignoredDirs or .hivemind).
func isIgnoredRelPath(rel string) bool {
	parts := strings.Split(rel, "/")
	for _, p := range parts {
		if ignoredDirs[p] || p == ".hivemind" {
			return true
		}
	}
	return false
}
