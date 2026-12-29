package orchestrator

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gilvan-Borges/HiveMind/internal/gitx"
)

func fingerprintRepo(t *testing.T) (string, *Runner) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git ausente")
	}
	dir := t.TempDir()
	writeRepoFile(t, dir, "a.go", "package a\n\nconst Limite = 1\n")
	for _, args := range [][]string{
		{"init", "-q"},
		{"config", "user.email", "dev@example.com"},
		{"config", "user.name", "Dev Teste"},
		{"config", "commit.gpgsign", "false"},
		{"add", "."},
		{"commit", "-q", "-m", "inicial"},
	} {
		if out, err := (gitx.Local{}).Run(context.Background(), dir, args...); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return dir, &Runner{Git: gitx.Local{}, deliveryRoot: dir}
}

func writeRepoFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mustFingerprint(t *testing.T, r *Runner) (string, string) {
	t.Helper()
	st, hash, ok := r.worktreeFingerprint(context.Background())
	if !ok || hash == "" {
		t.Fatalf("fingerprint indisponível: ok=%v hash=%q", ok, hash)
	}
	return st, hash
}

func TestWorktreeFingerprintCleanRepoIsEmpty(t *testing.T) {
	dir, r := fingerprintRepo(t)
	if st, _ := mustFingerprint(t, r); st != "" {
		t.Fatalf("repositório limpo com status %q", st)
	}
	// Estado do próprio HiveMind não é entrega.
	writeRepoFile(t, dir, ".hivemind/nota.md", "interno")
	st, before := mustFingerprint(t, r)
	if st != "" {
		t.Fatalf("estado interno contado como entrega: %q", st)
	}
	writeRepoFile(t, dir, ".hivemind/nota.md", "interno 2")
	if _, after := mustFingerprint(t, r); after != before {
		t.Fatal("arquivo interno mudou o fingerprint da entrega")
	}
	// Com git real, a worktree vazia usa o limite curto: para na 2ª reprovação.
	if got := r.recordQAStall(context.Background()); got != "" {
		t.Fatalf("primeira reprovação: %q", got)
	}
	if got := r.recordQAStall(context.Background()); got == "" {
		t.Fatal("segunda reprovação com worktree vazia deveria interromper")
	}
}

func TestWorktreeFingerprintSeesContentEdits(t *testing.T) {
	dir, r := fingerprintRepo(t)
	writeRepoFile(t, dir, "novo/pkg.go", "package novo\n\nconst V = 1\n")
	writeRepoFile(t, dir, "a.go", "package a\n\nconst Limite = 2\n")
	status, last := mustFingerprint(t, r)
	if !strings.Contains(status, "?? novo/") || !strings.Contains(status, " M a.go") || strings.Contains(status, "##") {
		t.Fatalf("status = %q", status)
	}
	if _, again := mustFingerprint(t, r); again != last {
		t.Fatal("fingerprint mudou sem alteração")
	}
	for _, step := range []struct{ name, file, content string }{
		{"não rastreado, mesmo tamanho", "novo/pkg.go", "package novo\n\nconst V = 2\n"},
		{"arquivo novo em diretório não rastreado", "novo/outro.go", "package novo\n"},
		{"rastreado, mesma contagem +/-", "a.go", "package a\n\nconst Limite = 3\n"},
	} {
		writeRepoFile(t, dir, step.file, step.content)
		st, hash := mustFingerprint(t, r)
		if st != status {
			t.Fatalf("%s: pré-condição, o status não deveria mudar: %q", step.name, st)
		}
		if hash == last {
			t.Errorf("%s: fingerprint não mudou", step.name)
		}
		last = hash
	}
}

// Correções reais do Dev entre reprovações não podem encerrar o ciclo.
func TestRecordQAStallNotFiredByRealFixes(t *testing.T) {
	dir, r := fingerprintRepo(t)
	for i := 0; i < 6; i++ {
		writeRepoFile(t, dir, "novo/pkg.go", "package novo\n\nconst V = "+string(rune('0'+i))+"\n")
		if got := r.recordQAStall(context.Background()); got != "" {
			t.Fatalf("reprovação %d encerrou o ciclo apesar da correção: %q", i+1, got)
		}
	}
	// Sem novas edições a proteção continua valendo.
	if got := r.recordQAStall(context.Background()); got != "" {
		t.Fatalf("primeira repetição: %q", got)
	}
	if got := r.recordQAStall(context.Background()); got == "" {
		t.Fatal("entrega imutável deveria interromper o ciclo")
	}
}

type failingDiffGit struct{ gitx.Local }

func (g failingDiffGit) Run(ctx context.Context, dir string, args ...string) (string, error) {
	if len(args) > 0 && args[0] == "diff" {
		return "", errors.New("git diff falhou")
	}
	return g.Local.Run(ctx, dir, args...)
}

func (g failingDiffGit) Status(ctx context.Context, dir string) (string, error) {
	if strings.HasSuffix(dir, "ilegivel") {
		return "", errors.New("git status falhou")
	}
	return g.Local.Status(ctx, dir)
}

// Um git diff que falha não prova que a entrega está igual, nem um status que
// falha prova que o sub-repositório está vazio.
func TestWorktreeFingerprintGitErrorIsUnknown(t *testing.T) {
	_, r := fingerprintRepo(t)
	r.Git = failingDiffGit{}
	first := r.worktreeContentHash(context.Background())
	time.Sleep(time.Millisecond)
	if second := r.worktreeContentHash(context.Background()); first == "" || first == second {
		t.Fatalf("erro do diff tratado como conteúdo igual: %q %q", first, second)
	}
	nested := gitx.NestedWorktree{WorktreeDir: "/caminho/ilegivel"}
	nested.RelPath = "sub"
	r.nestedWorktrees = []gitx.NestedWorktree{nested}
	if st, err := r.worktreeStatus(context.Background()); err != nil || st == "" {
		t.Fatalf("status desconhecido tratado como vazio: %q %v", st, err)
	}
}

// Sem conseguir ler o conteúdo a tempo, o estado é desconhecido, não "igual".
func TestWorktreeContentHashUnknownNeverRepeats(t *testing.T) {
	_, r := fingerprintRepo(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	first := r.worktreeContentHash(ctx)
	time.Sleep(time.Millisecond)
	if second := r.worktreeContentHash(ctx); first == "" || first == second {
		t.Fatalf("hash desconhecido repetido: %q %q", first, second)
	}
}
