package idecore

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/gilvan-Borges/HiveMind/internal/gitx"
)

// Regressão: uma pasta nova com muitos arquivos virava um DiffLine por linha de
// cada arquivo, sem teto de quantidade nem de bytes.
func TestWorkspaceDiffBoundsUntrackedContent(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git não instalado")
	}
	repo := t.TempDir()
	ctx := context.Background()
	g := gitx.Local{}
	for _, args := range [][]string{
		{"init"},
		{"config", "user.email", "test@example.com"},
		{"config", "user.name", "HiveMind"},
		{"config", "commit.gpgsign", "false"},
	} {
		if _, err := g.Run(ctx, repo, args...); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(repo, "README.md"), []byte("base\n"), 0o644)
	_, _ = g.Run(ctx, repo, "add", "README.md")
	_, _ = g.Run(ctx, repo, "commit", "-m", "init")

	// 60 arquivos de ~200 KiB = ~12 MiB de conteúdo novo; o orçamento é 4 MiB.
	const files = 60
	body := bytes.Repeat([]byte("linha gerada de exemplo acme\n"), 7000)
	gen := filepath.Join(repo, "gerado")
	if err := os.MkdirAll(gen, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < files; i++ {
		if err := os.WriteFile(filepath.Join(gen, fmt.Sprintf("arquivo_%02d.txt", i)), body, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	diffs, err := WorkspaceDiff(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(diffs) != files {
		t.Fatalf("todos os %d arquivos novos devem continuar listados; vieram %d", files, len(diffs))
	}
	inlineBytes, withContent, stubs := 0, 0, 0
	for _, d := range diffs {
		if d.Status != "U" {
			t.Fatalf("%s deveria ter status U, tem %q", d.Path, d.Status)
		}
		if d.Added > 0 {
			withContent++
			for _, ln := range d.Lines {
				inlineBytes += len(ln.Text)
			}
		} else {
			stubs++
		}
	}
	if withContent == 0 || stubs == 0 {
		t.Fatalf("esperava parte com conteúdo e parte resumida; com conteúdo=%d resumidos=%d", withContent, stubs)
	}
	if limit := maxUntrackedInlineBytes + len(body); inlineBytes > limit {
		t.Fatalf("conteúdo embutido %d bytes excede o orçamento (~%d)", inlineBytes, limit)
	}
}
