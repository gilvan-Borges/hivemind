package main

import (
	"context"
	"testing"
)

// Regressão: a chamada A, ao terminar depois de ter sido substituída por B,
// apagava o slot de B; a chamada C então não cancelava B.
func TestCancelSlotsOldCallDoesNotWipeNewerSlot(t *testing.T) {
	var s cancelSlots

	ctxA, cancelA := context.WithCancel(context.Background())
	doneA := s.begin("ghost", cancelA)

	ctxB, cancelB := context.WithCancel(context.Background())
	doneB := s.begin("ghost", cancelB)
	if ctxA.Err() == nil {
		t.Fatal("B deveria ter cancelado A")
	}

	doneA() // A termina tarde: não pode mexer no slot de B.
	if ctxB.Err() != nil {
		t.Fatal("o término de A cancelou B")
	}

	ctxC, cancelC := context.WithCancel(context.Background())
	doneC := s.begin("ghost", cancelC)
	defer doneC()
	if ctxB.Err() == nil {
		t.Fatal("C deveria ter cancelado B (slot de B foi apagado por A)")
	}
	doneB()
	if ctxC.Err() != nil {
		t.Fatal("o término de B cancelou C")
	}
	if !s.cancel("ghost") {
		t.Fatal("cancel deveria encontrar a chamada C")
	}
	if ctxC.Err() == nil {
		t.Fatal("cancel não abortou C")
	}
}

func TestCancelSlotsKeysAreIndependentAndCancelAll(t *testing.T) {
	var s cancelSlots
	ctx1, c1 := context.WithCancel(context.Background())
	ctx2, c2 := context.WithCancel(context.Background())
	done1 := s.begin("ws-a", c1)
	done2 := s.begin("ws-b", c2)
	defer done1()
	defer done2()

	if ctx1.Err() != nil || ctx2.Err() != nil {
		t.Fatal("chaves diferentes não podem se cancelar")
	}
	if s.cancel("ws-c") {
		t.Fatal("cancel de chave inexistente deveria devolver false")
	}
	if !s.cancel("ws-a") || ctx1.Err() == nil {
		t.Fatal("cancel(ws-a) deveria abortar só a chamada de ws-a")
	}
	if ctx2.Err() != nil {
		t.Fatal("cancel(ws-a) abortou ws-b")
	}
	s.cancelAll()
	if ctx2.Err() == nil {
		t.Fatal("cancelAll deveria abortar ws-b")
	}
	if s.cancel("ws-b") {
		t.Fatal("após cancelAll não deveria restar chamada")
	}
}
