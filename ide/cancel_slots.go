package main

import (
	"context"
	"sync"
)

// cancelSlots guarda, por chave, o cancelamento da chamada mais recente.
//
// Uma chamada nova cancela a anterior da mesma chave. O ponto delicado é a
// limpeza: a chamada antiga, ao terminar, NÃO pode apagar o slot da chamada que
// a substituiu — senão uma terceira chamada não encontra nada para cancelar e a
// segunda roda até o timeout (requisição de modelo paga à toa, comando de
// terminal que não para). Por isso cada entrada carrega uma geração e só é
// removida por quem a criou.
type cancelSlots struct {
	mu    sync.Mutex
	gen   uint64
	calls map[string]cancelEntry
}

type cancelEntry struct {
	cancel context.CancelFunc
	gen    uint64
}

// begin registra cancel como a chamada corrente de key, cancelando a anterior.
// O done devolvido deve ser chamado (defer) quando a chamada terminar.
func (s *cancelSlots) begin(key string, cancel context.CancelFunc) (done func()) {
	s.mu.Lock()
	if s.calls == nil {
		s.calls = make(map[string]cancelEntry)
	}
	prev := s.calls[key]
	s.gen++
	gen := s.gen
	s.calls[key] = cancelEntry{cancel: cancel, gen: gen}
	s.mu.Unlock()
	if prev.cancel != nil {
		prev.cancel()
	}
	return func() {
		cancel()
		s.mu.Lock()
		if cur, ok := s.calls[key]; ok && cur.gen == gen {
			delete(s.calls, key)
		}
		s.mu.Unlock()
	}
}

// cancel aborta a chamada corrente de key; informa se havia alguma.
func (s *cancelSlots) cancel(key string) bool {
	s.mu.Lock()
	cur, ok := s.calls[key]
	if ok {
		delete(s.calls, key)
	}
	s.mu.Unlock()
	if !ok || cur.cancel == nil {
		return false
	}
	cur.cancel()
	return true
}

// cancelAll aborta todas as chamadas correntes.
func (s *cancelSlots) cancelAll() {
	s.mu.Lock()
	calls := s.calls
	s.calls = nil
	s.mu.Unlock()
	for _, c := range calls {
		if c.cancel != nil {
			c.cancel()
		}
	}
}
