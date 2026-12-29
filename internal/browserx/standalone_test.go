package browserx

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// processesUsingDir lista PIDs cuja linha de comando cita dir. Só funciona onde
// existe /proc (Linux); nos demais SOs devolve ok=false e o chamador pula.
func processesUsingDir(dir string) (pids []string, ok bool) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, false
	}
	for _, e := range entries {
		name := e.Name()
		if name == "" || name[0] < '0' || name[0] > '9' {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("/proc", name, "cmdline"))
		if err != nil {
			continue
		}
		if bytes.Contains(raw, []byte(dir)) {
			pids = append(pids, name)
		}
	}
	return pids, true
}

func TestStandaloneCDPNavigateReadTypeClick(t *testing.T) {
	if lookStandaloneBrowser() == "" {
		t.Skip("Chrome/Edge não encontrado neste ambiente")
	}
	tmp := t.TempDir()
	t.Setenv("APPDATA", tmp)
	t.Setenv("XDG_CONFIG_HOME", tmp)
	defer CloseStandalone()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html>
<html>
<head><title>Pagina Teste Hive</title></head>
<body>
  <h1>Busca Local</h1>
  <input id="q" type="text" placeholder="Pesquisar" />
  <button id="go" onclick="document.getElementById('out').textContent = 'Resultado: ' + document.getElementById('q').value">Buscar Agora</button>
  <div id="out">aguardando</div>
</body>
</html>`))
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	nav, err := CallStandalone(ctx, "navigate", map[string]any{"url": srv.URL})
	if err != nil {
		t.Fatalf("navigate failed: %v", err)
	}
	if !strings.Contains(nav, "Pagina Teste Hive") || !strings.Contains(nav, "Buscar Agora") {
		t.Fatalf("unexpected navigate snapshot:\n%s", nav)
	}

	if _, err := CallStandalone(ctx, "type", map[string]any{"name": "Pesquisar", "text": "acme-search"}); err != nil {
		t.Fatalf("type failed: %v", err)
	}
	if _, err := CallStandalone(ctx, "click", map[string]any{"name": "Buscar Agora"}); err != nil {
		t.Fatalf("click failed: %v", err)
	}
	txt, err := CallStandalone(ctx, "text", nil)
	if err != nil {
		t.Fatalf("text failed: %v", err)
	}
	if !strings.Contains(txt, "Resultado: acme-search") {
		t.Fatalf("expected clicked output 'Resultado: acme-search', got:\n%s", txt)
	}

	// Fechar tem de encerrar a árvore inteira do navegador: matar só o processo
	// pai deixava renderers/GPU órfãos, ainda escrevendo no perfil.
	CloseStandalone()
	if pids, ok := processesUsingDir(tmp); ok && len(pids) > 0 {
		t.Fatalf("CloseStandalone deixou %d processo(s) do navegador vivos: %v", len(pids), pids)
	}
}
