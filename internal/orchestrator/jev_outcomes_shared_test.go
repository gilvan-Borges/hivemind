package orchestrator

import (
	"path/filepath"
	"testing"
)

// Cada execução cria uma fábrica Jev nova; todas têm de usar o mesmo log em vez
// de reler outcomes.jsonl.
func TestDefaultOutcomeLogIsSharedAcrossFactories(t *testing.T) {
	path := filepath.Join(t.TempDir(), "outcomes.jsonl")
	if sharedOutcomeLog(path) != sharedOutcomeLog(path) {
		t.Fatal("cada fábrica abriria o próprio log de resultados")
	}
}
