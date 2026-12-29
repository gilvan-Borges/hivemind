package idecore

import (
	"strings"
	"sync"
	"time"
)

const (
	// chunkFlushInterval é o atraso máximo de uma linha até chegar ao terminal.
	chunkFlushInterval = 40 * time.Millisecond
	// chunkFlushBytes entrega antes do prazo quando a saída é intensa.
	chunkFlushBytes = 32 * 1024
)

// chunkBatcher junta linhas de saída antes de entregá-las. Cada entrega vira um
// evento do Wails (JSON + IPC + redesenho do terminal), então um build que
// imprime milhares de linhas gerava milhares de eventos.
type chunkBatcher struct {
	mu       sync.Mutex // protege pending, timer e closed
	emitMu   sync.Mutex // mantém as entregas em ordem
	pending  strings.Builder
	timer    *time.Timer
	closed   bool
	interval time.Duration
	maxBytes int
	emit     func(string)
}

func newChunkBatcher(interval time.Duration, maxBytes int, emit func(string)) *chunkBatcher {
	return &chunkBatcher{interval: interval, maxBytes: maxBytes, emit: emit}
}

// Add guarda s e entrega tudo ao atingir maxBytes ou o prazo.
func (b *chunkBatcher) Add(s string) {
	b.mu.Lock()
	b.pending.WriteString(s)
	full := b.pending.Len() >= b.maxBytes
	if !full && b.timer == nil && !b.closed {
		b.timer = time.AfterFunc(b.interval, b.flush)
	}
	b.mu.Unlock()
	if full {
		b.flush()
	}
}

func (b *chunkBatcher) flush() {
	// emitMu vem primeiro: quem retira o texto é também quem o entrega antes.
	b.emitMu.Lock()
	defer b.emitMu.Unlock()
	b.mu.Lock()
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	out := b.pending.String()
	b.pending.Reset()
	b.mu.Unlock()
	if out != "" {
		b.emit(out)
	}
}

// Close entrega o que sobrou. Nada é entregue depois que ele retorna.
func (b *chunkBatcher) Close() {
	b.mu.Lock()
	b.closed = true
	b.mu.Unlock()
	b.flush()
}
