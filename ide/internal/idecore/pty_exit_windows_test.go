//go:build windows

package idecore

import (
	"strings"
	"testing"
	"time"
)

// waitPTY espera um evento que satisfaça ok, guardando a saída para o erro.
func waitPTY(t *testing.T, events <-chan PTYEvent, what string, ok func(ev PTYEvent, output string) bool) {
	t.Helper()
	var out strings.Builder
	deadline := time.After(45 * time.Second)
	for {
		select {
		case ev := <-events:
			out.WriteString(ev.Data)
			if ok(ev, StripANSI(out.String())) {
				return
			}
		case <-deadline:
			t.Fatalf("%s não aconteceu; saída=%q", what, StripANSI(out.String()))
		}
	}
}

func startTestPTY(t *testing.T) (*PTYManager, string, <-chan PTYEvent) {
	t.Helper()
	events := make(chan PTYEvent, 8192)
	mgr := NewPTYManager(func(ev PTYEvent) {
		select {
		case events <- ev:
		default: // teste já terminou de ler
		}
	})
	root := t.TempDir()
	if _, err := mgr.Start(root, root, 100, 28); err != nil {
		t.Fatal(err)
	}
	return mgr, root, events
}

func TestPTYExitEndsSession(t *testing.T) {
	mgr, root, events := startTestPTY(t)
	defer mgr.CloseAll()
	if err := mgr.Write(root, "exit 7\r"); err != nil {
		t.Fatal(err)
	}
	waitPTY(t, events, "o fim da sessão", func(ev PTYEvent, _ string) bool {
		if ev.Exited && ev.ExitCode != 7 {
			t.Fatalf("código de saída %d, esperado 7", ev.ExitCode)
		}
		return ev.Exited
	})
	if err := mgr.Write(root, "x"); err == nil {
		t.Fatal("a sessão encerrada ainda aceita entrada")
	}
	// O mesmo terminal pode ser aberto de novo.
	if _, err := mgr.Start(root, root, 100, 28); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Write(root, "Write-Output ('OK' + 'DEPOIS')\r"); err != nil {
		t.Fatal(err)
	}
	waitPTY(t, events, "a saída da sessão nova", func(_ PTYEvent, out string) bool {
		return strings.Contains(out, "OKDEPOIS")
	})
}

// Fechar com saída intensa não pode travar esperando alguém ler o resto.
func TestPTYCloseDuringBusyOutput(t *testing.T) {
	mgr, root, events := startTestPTY(t)
	if err := mgr.Write(root, "1..200000 | ForEach-Object { \"linha $_\" }\r"); err != nil {
		t.Fatal(err)
	}
	waitPTY(t, events, "a saída intensa", func(_ PTYEvent, out string) bool {
		return strings.Contains(out, "linha 50")
	})
	done := make(chan struct{})
	go func() {
		mgr.CloseAll()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("CloseAll travou")
	}
}
