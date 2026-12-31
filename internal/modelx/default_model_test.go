package modelx

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func isolateDefaultModelEnv(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("APPDATA", t.TempDir())
	prev := profilesFilePathFn
	profiles := filepath.Join(t.TempDir(), "provider-profiles.json")
	profilesFilePathFn = func() (string, error) { return profiles, nil }
	t.Cleanup(func() { profilesFilePathFn = prev })
	t.Setenv("OPENCODE_GO_BASE_URL", "")
	t.Setenv("OPENCODE_ZEN_API_KEY", "")
}

func TestOpenCodeDefaultModelFollowsSubscription(t *testing.T) {
	const notSubscribed = `{"type":"error","error":{"type":"EntitlementError","message":"OpenCode Go subscription required."}}`
	for _, tc := range []struct {
		name    string
		status  int
		body    string
		catalog string
		want    string
	}{
		{"com assinatura", 200, `{}`, `"glm-5.3"`, "opencode-go:glm-5.3"},
		{"sem assinatura 403", 403, notSubscribed, `"big-pickle","glm-5.3"`, "opencode:glm-5.3"},
		{"sem assinatura 400", 400, notSubscribed, `"big-pickle","glm-5.2"`, "opencode:glm-5.2"},
		{"chave não aceita no Go", 401, `{}`, `"claude-sonnet-5"`, "opencode:claude-sonnet-5"},
		{"preferidos retirados", 403, notSubscribed, `"claude-opus-9","glm-9","glm-9-free"`, "opencode:glm-9"},
		{"outra família paga", 403, notSubscribed, `"acme-embedding","big-pickle","kimi-k9"`, "opencode:kimi-k9"},
		{"só gratuitos", 403, notSubscribed, `"big-pickle","glm-9-free"`, ""},
		{"limite de uso", 429, `{"error":"rate limit"}`, `"glm-5.3"`, "opencode-go:glm-5.3"},
		{"servidor fora do ar", 503, ``, `"glm-5.3"`, "opencode-go:glm-5.3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateDefaultModelEnv(t)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer sk-test-fake-0000" {
					t.Errorf("chave ausente em %s", r.URL.Path)
				}
				switch r.URL.Path {
				case "/zen/go/v1/models":
					// Como no serviço real, cada modelo indica o próprio endereço.
					_, _ = fmt.Fprintf(w, `{"data":[{"id":"glm-5.3","api":{"chat-completions":{"base_url":"http://%s/inference/go/v1"}}}]}`, r.Host)
				case "/inference/go/v1/chat/completions":
					if r.Header.Get("x-opencode-session") == "" {
						w.WriteHeader(http.StatusBadRequest)
						_, _ = io.WriteString(w, `{"error":"missing x-opencode-session"}`)
						return
					}
					sent, _ := io.ReadAll(r.Body)
					if !strings.Contains(string(sent), `"max_tokens":1`) {
						t.Errorf("a verificação deveria ser mínima: %s", sent)
					}
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.body)
				case "/zen/v1/models":
					var items []string
					for _, id := range strings.Split(tc.catalog, ",") {
						items = append(items, fmt.Sprintf(`{"id":%s}`, id))
					}
					_, _ = fmt.Fprintf(w, `{"data":[%s]}`, strings.Join(items, ","))
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			t.Setenv("OPENCODE_API_KEY", "sk-test-fake-0000")
			t.Setenv("OPENCODE_BASE_URL", srv.URL+"/zen/v1")

			if got := OpenCodeDefaultModel(context.Background()); got != tc.want {
				t.Fatalf("modelo = %q, esperado %q", got, tc.want)
			}
		})
	}
}

func TestOpenAIDefaultModelFollowsEndpoint(t *testing.T) {
	for _, tc := range []struct{ name, models, want string }{
		{"tem gpt-5", `{"data":[{"id":"grok-4"},{"id":"gpt-5"}]}`, "gpt-5"},
		{"só Grok", `{"data":[{"id":"grok-imagine-image"},{"id":"grok-4"}]}`, "grok-4"},
		{"servidor local", `{"data":[{"id":"nomic-embed-text"},{"id":"llama3.1:8b"}]}`, "openai:llama3.1:8b"},
		{"sem modelo de conversa", `{"data":[{"id":"nomic-embed-text"}]}`, ""},
		{"lista vazia", `{"data":[]}`, ""},
		{"lista nula", `{"data":null}`, ""},
		{"resposta inválida", `oi`, "gpt-5"},
		{"resposta sem lista", `{"error":"x"}`, "gpt-5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateDefaultModelEnv(t)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/models" {
					http.NotFound(w, r)
					return
				}
				_, _ = io.WriteString(w, tc.models)
			}))
			defer srv.Close()
			t.Setenv("OPENAI_API_KEY", "")
			t.Setenv("OPENAI_BASE_URL", srv.URL+"/v1/")
			if got := OpenAIDefaultModel(context.Background()); got != tc.want {
				t.Fatalf("modelo = %q, esperado %q", got, tc.want)
			}
		})
	}
	t.Run("endereço oficial não consulta a lista", func(t *testing.T) {
		isolateDefaultModelEnv(t)
		t.Setenv("OPENAI_BASE_URL", "")
		if got := OpenAIDefaultModel(context.Background()); got != "gpt-5" {
			t.Fatalf("modelo = %q", got)
		}
	})
	if got := WireModelID("openai", "openai:llama3.1:8b"); got != "llama3.1:8b" {
		t.Fatalf("nome enviado ao servidor = %q", got)
	}
}
