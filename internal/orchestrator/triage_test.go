package orchestrator

import "testing"

func TestResolveIssueKeyIsNeverLightOperational(t *testing.T) {
	for _, text := range []string{"resolver PROJ-123 e mover para homolog", "resolva a APP2-7 e atualizar status"} {
		if isLightOperationalObjective(text) {
			t.Errorf("%q pede implementação, não só operação", text)
		}
	}
	if !isLightOperationalObjective("mover para homolog a PROJ-123") {
		t.Error("mudança de status continua sendo operação leve")
	}
}
