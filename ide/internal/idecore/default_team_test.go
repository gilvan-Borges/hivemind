package idecore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/gilvan-Borges/HiveMind/internal/team"
)

func withConnectedProviders(t *testing.T, ids ...string) {
	t.Helper()
	prev := connectedProviders
	t.Cleanup(func() { connectedProviders = prev })
	connectedProviders = func(string) map[string]bool {
		// Como na produção: o serviço gratuito aparece sempre disponível.
		out := map[string]bool{"opencode_free": true}
		for _, id := range ids {
			out[id] = true
		}
		return out
	}
}

func TestEnsureTeamCreatesGovernedDefault(t *testing.T) {
	withConnectedProviders(t, "anthropic")
	dir := t.TempDir()

	cfg, err := EnsureTeam(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Active != "principal" || len(cfg.Teams) != 1 || len(cfg.Teams[0].Agents) != 3 {
		t.Fatalf("equipe padrão inesperada: %+v", cfg)
	}
	for _, a := range cfg.Teams[0].Agents {
		if a.Provider != "anthropic" {
			t.Fatalf("agente %s usa %s; só a conta conectada pode ser usada", a.Name, a.Provider)
		}
	}
	s := cfg.Settings
	if s.EffectivePermissionMode() != team.PermissionGoverned || s.AutoCommit || s.AutoPR || s.ShellUnsandboxed {
		t.Fatalf("padrão deveria ser governado e sem commit/PR automáticos: %+v", s)
	}
	if s.Worktrees == nil || !*s.Worktrees {
		t.Fatal("padrão deveria isolar a execução em worktree")
	}
	if _, err := team.Load(dir); err != nil {
		t.Fatalf("equipe não foi salva: %v", err)
	}
}

func TestDefaultTeamModelsMatchTheirProvider(t *testing.T) {
	for _, c := range defaultTeamModels {
		if got := team.NormalizeProvider("", c.model); got != c.provider {
			t.Errorf("modelo %q resolve para %q, esperado %q", c.model, got, c.provider)
		}
	}
}

func TestDefaultTeamNeedsAntigravityLogin(t *testing.T) {
	prev := agyReady
	t.Cleanup(func() { agyReady = prev })
	loggedIn := false
	agyReady = func(string) bool { return loggedIn }

	withConnectedProviders(t, "agy")
	if _, err := defaultTeamModel(t.TempDir()); !errors.Is(err, ErrNoAIConnected) {
		t.Fatalf("Antigravity sem login: erro = %v, esperado ErrNoAIConnected", err)
	}
	withConnectedProviders(t, "agy", "anthropic")
	if got, err := defaultTeamModel(t.TempDir()); err != nil || got != "claude-sonnet-4-5" {
		t.Fatalf("deveria usar a IA que funciona: %q, %v", got, err)
	}
	loggedIn = true
	if got, err := defaultTeamModel(t.TempDir()); err != nil || got != "agy" {
		t.Fatalf("Antigravity com login: %q, %v", got, err)
	}
}

func TestEnsureTeamWithoutAIWritesNothing(t *testing.T) {
	withConnectedProviders(t)
	dir := t.TempDir()

	if _, err := EnsureTeam(dir); !errors.Is(err, ErrNoAIConnected) {
		t.Fatalf("erro = %v, esperado ErrNoAIConnected", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".hivemind")); !os.IsNotExist(err) {
		t.Fatalf("não deveria criar arquivos no projeto sem IA conectada (stat: %v)", err)
	}
}

func TestEnsureTeamNeverOverwritesBrokenFile(t *testing.T) {
	withConnectedProviders(t, "gemini")
	dir := t.TempDir()
	path := team.Path(dir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	broken := "teams: [isto não é: yaml: válido\n"
	if err := os.WriteFile(path, []byte(broken), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := EnsureTeam(dir); err == nil {
		t.Fatal("team.yaml inválido deveria virar erro")
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != broken {
		t.Fatalf("arquivo do usuário foi alterado: %q (%v)", got, err)
	}
}

func TestEnsureTeamKeepsExistingTeamAndSettings(t *testing.T) {
	withConnectedProviders(t, "gemini")
	dir := t.TempDir()
	saved, err := BuildTeamFromWizard(dir, WizardInput{TeamName: "alpha", DefaultModel: "agy", AutoCommit: true, PermissionMode: "auto_edit"})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := EnsureTeam(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Active != saved.Active || cfg.Teams[0].Agents[0].Model != "agy" {
		t.Fatalf("equipe existente foi trocada: %+v", cfg)
	}

	// Excluir a última equipe não pode zerar as escolhas do projeto.
	if _, err := DeleteTeam(dir, "alpha"); err != nil {
		t.Fatal(err)
	}
	cfg, err = EnsureTeam(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Teams) != 1 || !cfg.Settings.AutoCommit || cfg.Settings.EffectivePermissionMode() != team.PermissionAutoEdit {
		t.Fatalf("configurações do projeto foram perdidas: %+v", cfg)
	}
}

func TestRunTurnWithoutTeamOrAIReturnsClearError(t *testing.T) {
	withConnectedProviders(t)
	m := NewSessionManager(nil)
	_, err := m.RunTurnWithOptions(context.Background(), "lane", t.TempDir(), "principal", "oi", "", "", "auto", nil)
	if !errors.Is(err, ErrNoAIConnected) {
		t.Fatalf("erro = %v, esperado ErrNoAIConnected", err)
	}
}

func TestDefaultTeamAsksAccountForModel(t *testing.T) {
	prev := accountModel
	t.Cleanup(func() { accountModel = prev })
	accountModel = map[string]func(context.Context) string{
		"opencode": func(context.Context) string { return "opencode:glm-5.3" },
		"openai":   func(context.Context) string { return "openai:llama3.1:8b" },
	}
	for provider, want := range map[string]string{"opencode": "opencode:glm-5.3", "openai": "openai:llama3.1:8b"} {
		withConnectedProviders(t, provider)
		cfg, err := EnsureTeam(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range cfg.Teams[0].Agents {
			if a.Model != want || a.Provider != provider {
				t.Errorf("%s: agente %s usa %s/%s, esperado %s", provider, a.Name, a.Provider, a.Model, want)
			}
		}
	}
}

func TestDefaultTeamWithoutSuitableModel(t *testing.T) {
	prev := accountModel
	t.Cleanup(func() { accountModel = prev })
	none := func(context.Context) string { return "" }
	accountModel = map[string]func(context.Context) string{"opencode": none, "openai": none}

	withConnectedProviders(t, "openai", "openrouter")
	if got, err := defaultTeamModel(t.TempDir()); err != nil || got != "google/gemini-3.8-flash" {
		t.Fatalf("deveria usar a próxima IA conectada: %q, %v", got, err)
	}

	withConnectedProviders(t, "opencode")
	dir := t.TempDir()
	_, err := NewSessionManager(nil).RunTurnWithOptions(context.Background(), "", dir, "", "oi", "", "", "auto", nil)
	if err != ErrNoDefaultModel {
		t.Fatalf("erro = %v, esperado ErrNoDefaultModel sem prefixo", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".hivemind")); !os.IsNotExist(err) {
		t.Fatalf("não deveria criar arquivos no projeto (stat: %v)", err)
	}
}
