package orchestrator

import (
	"context"
	"testing"

	"google.golang.org/adk/v2/model"

	"github.com/gilvan-Borges/HiveMind/internal/jev"
	"github.com/gilvan-Borges/HiveMind/internal/modelx"
	"github.com/gilvan-Borges/HiveMind/internal/team"
)

// Cada execução cria uma fábrica Jev nova; todas têm de usar o mesmo log em vez
// de reler outcomes.jsonl. O TestMain isola o diretório de configuração.
func TestDefaultOutcomeLogIsSharedAcrossFactories(t *testing.T) {
	var logs []*jev.OutcomeLog
	prev := sharedOutcomeLog
	sharedOutcomeLog = func(path string) *jev.OutcomeLog {
		l := prev(path)
		logs = append(logs, l)
		return l
	}
	defer func() { sharedOutcomeLog = prev }()

	cat, _, pol := newTwoProviderTestEnv(t, 0.02)
	for i := 0; i < 2; i++ {
		factory := NewJevModelFactory(JevFactoryOptions{
			Policy:  &pol,
			Catalog: cat,
			Creds:   func() map[string]bool { return map[string]bool{"openrouter": true} },
			BuildModel: func(_ context.Context, _, mod string) (model.LLM, error) {
				return &errLLM{name: mod, fn: func(context.Context, *model.LLMRequest, int) (*model.LLMResponse, error) {
					return modelx.Text("ok"), nil
				}}, nil
			},
		})
		if _, err := factory(context.Background(), team.Agent{Name: "dev", Role: team.RoleDeveloper, Provider: "openrouter", Model: "cheap/a"}); err != nil {
			t.Fatal(err)
		}
	}
	if len(logs) != 2 || logs[0] == nil || logs[0] != logs[1] {
		t.Fatalf("cada fábrica abriu o próprio log de resultados: %v", logs)
	}
}
