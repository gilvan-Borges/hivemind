package idecore

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/gilvan-Borges/HiveMind/internal/orchestrator"
)

func untilDone(ctx context.Context) (orchestrator.Result, error) {
	<-ctx.Done()
	return orchestrator.Result{}, ctx.Err()
}

func TestReviewLimitStopsStuckReview(t *testing.T) {
	_, err := withReviewLimit(context.Background(), 20*time.Millisecond, untilDone)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "limite") {
		t.Fatalf("erro inesperado: %v", err)
	}
}

func TestReviewLimitKeepsUserCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := withReviewLimit(ctx, time.Hour, untilDone); err != context.Canceled {
		t.Fatalf("cancelar virou outro erro: %v", err)
	}
}
