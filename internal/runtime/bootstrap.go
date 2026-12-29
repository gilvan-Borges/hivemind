// Package runtime provides the single unified bootstrap for CLI, TUI, headless serve,
// and IDE orchestration runners plus a persistent workspace-scoped MCP host pool (Spec 09 §3.3 / W3-04).
package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"google.golang.org/adk/v2/agent"

	"github.com/gilvan-Borges/HiveMind/internal/githubx"
	"github.com/gilvan-Borges/HiveMind/internal/gitx"
	"github.com/gilvan-Borges/HiveMind/internal/jev"
	"github.com/gilvan-Borges/HiveMind/internal/jirax"
	"github.com/gilvan-Borges/HiveMind/internal/mcpx"
	"github.com/gilvan-Borges/HiveMind/internal/orchestrator"
	"github.com/gilvan-Borges/HiveMind/internal/sessionx"
	"github.com/gilvan-Borges/HiveMind/internal/shellx"
	"github.com/gilvan-Borges/HiveMind/internal/skillx"
	"github.com/gilvan-Borges/HiveMind/internal/team"
	"github.com/gilvan-Borges/HiveMind/internal/workerx"
)

// MCPPool maintains warm per-workspace MCP hosts across turns so the IDE and daemon
// avoid cold spawning servers on every run.
type MCPPool struct {
	mu       sync.Mutex
	hosts    map[string]*pooledHost
	startFn  func(ctx context.Context, workspace string) *mcpx.Host
	digestFn func(workspace string) string
	closeFn  func(*mcpx.Host)
}

// pooledHost é um host aquecido, com quantas execuções o usam e a impressão da
// config com que ele subiu. retired guarda os hosts trocados por uma config
// nova que ainda têm execução em andamento.
type pooledHost struct {
	host    *mcpx.Host
	digest  string
	refs    int
	retired []*pooledHost
}

// NewMCPPool constructs a workspace-scoped MCP pool.
func NewMCPPool() *MCPPool {
	return &MCPPool{
		hosts:    make(map[string]*pooledHost),
		startFn:  mcpx.Start,
		digestFn: mcpConfigDigest,
		closeFn:  func(h *mcpx.Host) { _ = h.Close() },
	}
}

// mcpConfigDigest resume a config MCP efetiva do workspace. Vazio quando ela
// não pode ser lida: nesse caso o host atual continua valendo.
func mcpConfigDigest(workspace string) string {
	cfg, err := mcpx.Load(workspace)
	if err != nil {
		return ""
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func poolKey(workspace string) string {
	ws := strings.TrimSpace(workspace)
	if ws == "" {
		ws = "."
	}
	if abs, err := filepath.Abs(ws); err == nil {
		ws = abs
	}
	return strings.ToLower(filepath.Clean(ws))
}

// Acquire returns the existing warm MCP host for workspace or starts one lazily.
// The caller never gives the host back, so it stays open until
// ReleaseWorkspace or CloseAll. Runs use acquire, which counts them.
func (p *MCPPool) Acquire(ctx context.Context, workspace string) *mcpx.Host {
	h, _ := p.acquire(ctx, workspace)
	return h
}

// acquire devolve o host do workspace e a função que encerra este uso. Se a
// config MCP mudou desde que o host subiu (um servidor ligado ou desligado no
// painel), sobe um host novo; o antigo fecha quando a última execução que o
// usa terminar, nunca no meio dela.
func (p *MCPPool) acquire(ctx context.Context, workspace string) (*mcpx.Host, func()) {
	if p == nil {
		h := mcpx.Start(ctx, workspace)
		return h, func() { _ = h.Close() }
	}
	key := poolKey(workspace)
	digest := p.digestFn(workspace)
	p.mu.Lock()
	defer p.mu.Unlock()
	cur := p.hosts[key]
	if cur != nil && digest != "" && digest != cur.digest {
		next := &pooledHost{retired: cur.retired}
		cur.retired = nil
		if cur.refs == 0 {
			// Fecha antes de subir o novo: servidores que disputam porta ou
			// perfil não chegam a rodar em dobro.
			p.closeFn(cur.host)
		} else {
			next.retired = append(next.retired, cur)
		}
		next.host = p.startFn(ctx, workspace)
		next.digest = digest
		p.hosts[key] = next
		cur = next
	}
	if cur == nil {
		cur = &pooledHost{host: p.startFn(ctx, workspace), digest: digest}
		p.hosts[key] = cur
	}
	cur.refs++
	var once sync.Once
	return cur.host, func() { once.Do(func() { p.release(key, cur) }) }
}

// release encerra um uso de e. O host atual do workspace continua aquecido; um
// host já trocado fecha aqui.
func (p *MCPPool) release(key string, e *pooledHost) {
	p.mu.Lock()
	e.refs--
	drop := false
	if cur := p.hosts[key]; cur != nil && e.refs == 0 {
		if i := slices.Index(cur.retired, e); i >= 0 {
			cur.retired = slices.Delete(cur.retired, i, i+1)
			drop = true
		}
	}
	p.mu.Unlock()
	if drop {
		p.closeFn(e.host)
	}
}

func (p *MCPPool) closeEntry(e *pooledHost) {
	if e == nil {
		return
	}
	p.closeFn(e.host)
	for _, old := range e.retired {
		p.closeFn(old.host)
	}
}

// ReleaseWorkspace closes and removes the warm MCP host for workspace.
func (p *MCPPool) ReleaseWorkspace(workspace string) {
	if p == nil {
		return
	}
	key := poolKey(workspace)
	p.mu.Lock()
	e := p.hosts[key]
	delete(p.hosts, key)
	p.mu.Unlock()
	p.closeEntry(e)
}

// CloseAll shuts down every pooled MCP host.
func (p *MCPPool) CloseAll() {
	if p == nil {
		return
	}
	p.mu.Lock()
	all := p.hosts
	p.hosts = make(map[string]*pooledHost)
	p.mu.Unlock()
	for _, e := range all {
		p.closeEntry(e)
	}
}

// RunnerOptions configures unified construction of an orchestrator.Runner across CLI, TUI, serve, and IDE.
type RunnerOptions struct {
	Workspace          string
	LaneID             string
	ReviewRoot         string
	Project            team.File
	Team               team.Team
	Git                gitx.Git
	GitHub             githubx.Client
	Jira               jirax.Client
	Sessions           *sessionx.Store
	Confirm            shellx.Confirmer
	Approve            func(prompt string) bool
	ApproveGate        func(gate, prompt string) bool
	BudgetApprove      func(prompt string) bool
	MCP                *mcpx.Host
	MCPPool            *MCPPool
	NativeSkills       []skillx.Skill
	NativeSkillsRoot   string
	SkipSeedSkills     bool
	DisableMCP         bool
	Out                io.Writer
	Err                io.Writer
	Streaming          agent.StreamingMode
	EnableTriage       bool
	EnableClosingChief bool
	OnEvent            func(orchestrator.Event)
	ExternalWorkers    *workerx.AdapterRegistry
	Catalog            *jev.CatalogStore
}

// BuildRunner constructs a configured orchestrator.Runner together with a cleanup callback
// that releases transient resources (leaving pooled MCP hosts warm until workspace close).
func BuildRunner(ctx context.Context, opts RunnerOptions) (*orchestrator.Runner, func()) {
	ws := strings.TrimSpace(opts.Workspace)
	if ws == "" {
		ws = "."
	}
	g := opts.Git
	if g == nil {
		g = gitx.Local{}
	}
	gh := opts.GitHub
	if gh == nil && g.IsRepo(ctx, ws) {
		if u, err := g.RemoteURL(ctx, ws); err == nil {
			if owner, repo, ok := githubx.ParseRemoteForConfiguredHosts(u); ok {
				gh = githubx.Detect(owner, repo)
			}
		}
	}
	jira := opts.Jira
	if jira == nil && opts.Project.Settings.JiraEnabled {
		jira = jirax.FromWorkspace(ws)
	}

	nativeRoot := strings.TrimSpace(opts.NativeSkillsRoot)
	if nativeRoot == "" {
		nativeRoot = skillx.UserSkillsDir()
	}
	nativeSkills := opts.NativeSkills
	if nativeSkills == nil && !opts.SkipSeedSkills {
		_, _ = skillx.SeedProductSkills(nativeRoot)
		nativeSkills = skillx.LoadNative(nativeRoot)
	}

	var mcpHost *mcpx.Host
	var cleanup func()
	switch {
	case opts.MCP != nil:
		mcpHost = opts.MCP
	case opts.DisableMCP:
		mcpHost = nil
	case opts.MCPPool != nil:
		mcpHost, cleanup = opts.MCPPool.acquire(ctx, ws)
	default:
		mcpHost = mcpx.Start(ctx, ws)
		cleanup = func() { _ = mcpHost.Close() }
	}
	if cleanup == nil {
		cleanup = func() {}
	}

	budgetApprove := opts.BudgetApprove
	if budgetApprove == nil {
		budgetApprove = opts.Approve
	}

	out := opts.Out
	if out == nil {
		out = io.Discard
	}
	errW := opts.Err
	if errW == nil {
		errW = io.Discard
	}

	r := &orchestrator.Runner{
		Workspace:          ws,
		LaneID:             strings.TrimSpace(opts.LaneID),
		ReviewRoot:         strings.TrimSpace(opts.ReviewRoot),
		Project:            opts.Project,
		Team:               opts.Team,
		Git:                g,
		GitHub:             gh,
		Jira:               jira,
		Sessions:           opts.Sessions,
		Confirm:            opts.Confirm,
		Approve:            opts.Approve,
		MCP:                mcpHost,
		NativeSkills:       nativeSkills,
		NativeSkillsRoot:   nativeRoot,
		Out:                out,
		Err:                errW,
		Streaming:          opts.Streaming,
		EnableTriage:       opts.EnableTriage,
		EnableClosingChief: opts.EnableClosingChief,
		OnEvent:            opts.OnEvent,
		ExternalWorkers:    opts.ExternalWorkers,
		Catalog:            opts.Catalog,
	}
	r.NewModel = orchestrator.NewJevModelFactory(orchestrator.JevFactoryOptions{
		Workspace:   ws,
		Git:         g,
		Catalog:     opts.Catalog,
		Approve:     budgetApprove,
		ApproveGate: opts.ApproveGate,
		OnEvent:     opts.OnEvent,
	})
	return r, cleanup
}
