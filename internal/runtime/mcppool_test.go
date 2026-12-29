package runtime

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/gilvan-Borges/HiveMind/internal/mcpx"
)

func fakePool(digest *string) (*MCPPool, *[]*mcpx.Host) {
	closed := &[]*mcpx.Host{}
	p := NewMCPPool()
	p.startFn = func(context.Context, string) *mcpx.Host { return &mcpx.Host{} }
	p.digestFn = func(string) string { return *digest }
	p.closeFn = func(h *mcpx.Host) { *closed = append(*closed, h) }
	return p, closed
}

// Ligar ou desligar um servidor no painel não tinha efeito até reabrir o
// projeto: o pool devolvia sempre o mesmo host.
func TestMCPPoolRebuildsHostWhenConfigChanges(t *testing.T) {
	ctx, ws, digest := context.Background(), t.TempDir(), "a"
	p, closed := fakePool(&digest)

	h1, rel1 := p.acquire(ctx, ws)
	h1b, rel1b := p.acquire(ctx, ws)
	if h1 != h1b {
		t.Fatal("config igual deveria reaproveitar o host")
	}
	digest = "b"
	h2, rel2 := p.acquire(ctx, ws)
	if h2 == h1 {
		t.Fatal("config nova continuou no host antigo")
	}
	rel1()
	rel1() // repetir a liberação não pode descontar duas vezes
	if len(*closed) != 0 {
		t.Fatal("fechou o host antigo com uma execução ainda usando")
	}
	rel1b()
	if !slices.Equal(*closed, []*mcpx.Host{h1}) {
		t.Fatalf("host antigo deveria fechar com a última execução: %v", *closed)
	}
	rel2()
	if h, rel := p.acquire(ctx, ws); h != h2 {
		t.Fatal("o host atual deveria continuar aquecido entre execuções")
	} else {
		rel()
	}

	// Ocioso: a troca fecha o antigo na hora.
	digest = "c"
	h3, _ := p.acquire(ctx, ws)
	if !slices.Equal(*closed, []*mcpx.Host{h1, h2}) {
		t.Fatalf("host ocioso não fechou na troca: %v", *closed)
	}
	// Config ilegível não derruba o host atual.
	digest = ""
	if h, _ := p.acquire(ctx, ws); h != h3 {
		t.Fatal("falha ao ler a config trocou o host")
	}
	// Fechar o projeto fecha o atual e os que ainda esperavam uma execução.
	digest = "d"
	h4, rel4 := p.acquire(ctx, ws)
	p.ReleaseWorkspace(ws)
	if !slices.Equal(*closed, []*mcpx.Host{h1, h2, h4, h3}) {
		t.Fatalf("ReleaseWorkspace deixou host aberto: %v", *closed)
	}
	rel4()
	if len(*closed) != 4 {
		t.Fatal("liberação tardia fechou um host duas vezes")
	}
}

func TestMCPConfigDigestFollowsToggle(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HIVEMIND_DATA_DIR", tmp)
	t.Setenv("HOME", tmp)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmp, "config"))
	t.Setenv("APPDATA", filepath.Join(tmp, "appdata"))
	ws := t.TempDir()
	cfg, err := mcpx.Load(ws)
	if err != nil || len(cfg.Servers) == 0 {
		t.Fatalf("config padrão: %v", err)
	}
	first := mcpConfigDigest(ws)
	if first == "" || first != mcpConfigDigest(ws) {
		t.Fatal("o resumo da config deveria ser estável")
	}
	s := cfg.Servers[0]
	if _, err := mcpx.SetEnabled(ws, s.Name, !s.Enabled, true); err != nil {
		t.Fatal(err)
	}
	if mcpConfigDigest(ws) == first {
		t.Fatal("alternar um servidor não mudou o resumo da config")
	}
}
