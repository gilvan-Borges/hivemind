package idecore

import (
	"context"
	"errors"
	"os"

	"github.com/gilvan-Borges/HiveMind/internal/jirax"
	"github.com/gilvan-Borges/HiveMind/internal/modelx"
	"github.com/gilvan-Borges/HiveMind/internal/team"
)

// ErrNoAIConnected é devolvido quando não há nenhuma conta ou chave de IA para
// montar a equipe padrão. A IDE reconhece o começo do texto e oferece "Conectar IA".
var ErrNoAIConnected = errors.New("nenhuma IA conectada: conecte uma conta ou chave em Configurações da IDE → Provedores & Contas")

// ErrNoDefaultModel é devolvido quando há IA conectada, mas nenhuma tem um modelo
// que a IDE possa escolher sozinha. A IDE oferece "Escolher outro modelo".
var ErrNoDefaultModel = errors.New("nenhum modelo adequado para a equipe padrão nas contas conectadas: escolha um modelo em Configurar")

// defaultTeamModels lista, em ordem de preferência, o modelo da equipe padrão de
// cada provedor. São modelos fixos de propósito: os modos automáticos do Jev
// podem trocar de provedor, e uma equipe criada sem o usuário escolher só deve
// enviar código para a conta que ele mesmo conectou.
var defaultTeamModels = []struct{ provider, model string }{
	{"gemini", "gemini-flash-latest"},
	{"agy", "agy"},
	{"anthropic", "claude-sonnet-4-5"},
	{"openai", "gpt-5"},
	{"opencode", "opencode-go:glm-5.3"},
	{"openrouter", "google/gemini-3.8-flash"},
	{"cursor", "cursor:auto"},
	{"vertex", "vertex:gemini-flash-latest"},
}

// accountModel troca o modelo da tabela nos provedores em que ele depende da
// conta: assinatura Go ou só Zen no OpenCode, endereço próprio na OpenAI. A
// função devolve "" quando a conta não tem modelo adequado.
var accountModel = map[string]func(context.Context) string{
	"opencode": modelx.OpenCodeDefaultModel,
	"openai":   modelx.OpenAIDefaultModel,
}

// connectedProviders informa quais provedores têm credencial neste workspace.
// É variável para os testes não dependerem das contas da máquina.
var connectedProviders = func(workspace string) map[string]bool {
	return modelx.JevCredentialPresenceForContext(modelx.WithWorkspace(context.Background(), workspace))
}

// agyReady confirma que o Antigravity tem login ou uma conta pronta no pool. O
// programa instalado, sozinho, já conta como credencial em connectedProviders,
// mas uma equipe criada só com isso falharia na primeira mensagem.
var agyReady = func(workspace string) bool {
	for _, p := range modelx.ListProfilesOverview(workspace).Profiles {
		if p.Provider == "agy" && p.Ready {
			return true
		}
	}
	return modelx.ProbeAgy(context.Background()).LoggedIn
}

func defaultTeamModel(workspace string) (string, error) {
	connected := connectedProviders(workspace)
	notFound := ErrNoAIConnected
	for _, c := range defaultTeamModels {
		if !connected[c.provider] || (c.provider == "agy" && !agyReady(workspace)) {
			continue
		}
		if pick := accountModel[c.provider]; pick != nil {
			if model := pick(modelx.WithWorkspace(context.Background(), workspace)); model != "" {
				return model, nil
			}
			notFound = ErrNoDefaultModel
			continue
		}
		return c.model, nil
	}
	return "", notFound
}

// EnsureTeam devolve a equipe do projeto e cria a padrão (Chefe + Dev + QA,
// modo governado) quando ainda não existe nenhuma. Um team.yaml que existe mas
// não pode ser lido é devolvido como erro e nunca é sobrescrito.
func EnsureTeam(workspace string) (team.File, error) {
	cfg, err := team.Load(workspace)
	if err == nil && len(cfg.Teams) > 0 {
		return cfg, nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return team.File{}, err
	}
	settings := cfg.Settings
	if err != nil {
		settings = team.DefaultSettings()
		// Mesmos padrões do formulário: commit e PR só quando o usuário pedir.
		settings.AutoCommit = false
		settings.AutoPR = false
		settings.JiraEnabled = jirax.FromWorkspace(workspace).Enabled()
	}
	model, err := defaultTeamModel(workspace)
	if err != nil {
		return team.File{}, err
	}
	return BuildTeamFromWizard(workspace, WizardInput{
		MaxDynamicDevs:   settings.MaxDynamicDevs,
		DefaultModel:     model,
		ShellUnsandboxed: settings.ShellUnsandboxed,
		Worktrees:        settings.Worktrees == nil || *settings.Worktrees,
		AutoCommit:       settings.AutoCommit,
		AutoPR:           settings.AutoPR,
		JiraEnabled:      settings.JiraEnabled,
		JiraProject:      settings.JiraProject,
		MaxTokens:        settings.MaxTokens,
	})
}
