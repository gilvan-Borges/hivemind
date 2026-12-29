package main

import (
	"context"
	"testing"
	"time"
)

func TestClampOrbExpandedKeepsAUsableBox(t *testing.T) {
	w, h := clampOrbExpanded(100, 100, 1920, 1080)
	if w != orbMinExpandedW || h != orbMinExpandedH {
		t.Fatalf("mínimo: %d×%d", w, h)
	}
	w, h = clampOrbExpanded(4000, 4000, 1280, 800)
	if w != 1264 || h != 784 {
		t.Fatalf("máximo da tela: %d×%d", w, h)
	}
}

// Recolhido, a vigia de clique externo dorme até o painel abrir.
func TestWaitWhileCollapsedSleepsUntilExpanded(t *testing.T) {
	o := newOrbApp("", "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	type result struct{ waited, ok bool }
	done := make(chan result, 1)
	wait := func() { w, ok := o.waitWhileCollapsed(ctx); done <- result{w, ok} }
	go wait()

	// Despertar sobrando com o painel ainda recolhido não libera a espera.
	o.expandWake <- struct{}{}
	select {
	case r := <-done:
		t.Fatalf("liberou com o painel recolhido: %+v", r)
	case <-time.After(50 * time.Millisecond):
	}

	o.mu.Lock()
	o.expanded = true
	o.mu.Unlock()
	o.expandWake <- struct{}{}
	if r := <-done; !r.waited || !r.ok {
		t.Fatalf("esperava liberar ao abrir: %+v", r)
	}
	if w, ok := o.waitWhileCollapsed(ctx); w || !ok {
		t.Fatal("aberto não deve esperar")
	}

	o.mu.Lock()
	o.expanded = false
	o.mu.Unlock()
	go wait()
	cancel()
	if r := <-done; r.ok {
		t.Fatal("contexto encerrado deve terminar a vigia")
	}
}
