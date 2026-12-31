package modelx

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	openAIDefaultModel = "gpt-5"
	openCodeGoDefault  = "glm-5.3"
	defaultModelProbe  = 10 * time.Second
)

// Ordem de preferência no Zen, conferida contra o catálogo ao vivo. Modelos
// gratuitos ficam de fora: alguns usam os dados enviados para treinamento.
var openCodeZenDefaults = []string{"glm-5.3", "glm-5.2", "claude-sonnet-5", "claude-sonnet-4-6"}

// OpenCodeDefaultModel escolhe o modelo inicial do OpenCode. A mesma chave vale
// para o Go (assinatura) e o Zen (pré-pago), e o catálogo do Go aparece mesmo
// para quem não assina; por isso faz um pedido mínimo ao Go e, se for recusado,
// usa o Zen. Devolve "" quando o catálogo do Zen não tem modelo pago de conversa.
func OpenCodeDefaultModel(ctx context.Context) string {
	apiKey, zenBase, err := openCodeCredentials(ctx)
	if err != nil || apiKey == "" || !openCodeGoRefused(ctx, zenBase, apiKey) {
		return "opencode-go:" + openCodeGoDefault
	}
	models, err := fetchOpenCodeCatalog(ctx, "zen", zenBase, apiKey)
	if err != nil {
		return "opencode:" + openCodeZenDefaults[0]
	}
	if id := pickZenModel(models); id != "" {
		return "opencode:" + id
	}
	return ""
}

// pickZenModel só devolve modelos que estão no catálogo: os preferidos, depois
// outra versão das mesmas famílias, depois qualquer modelo pago de conversa.
func pickZenModel(models []AgyModel) string {
	for _, want := range openCodeZenDefaults {
		for _, m := range models {
			if strings.EqualFold(m.Slug, want) {
				return m.Slug
			}
		}
	}
	for _, family := range []string{"glm-", "claude-sonnet-", ""} {
		for _, m := range models {
			if strings.HasPrefix(strings.ToLower(m.Slug), family) && isChatModelID(m.Slug) && !isOpenCodeFreeModel(m.Slug) {
				return m.Slug
			}
		}
	}
	return ""
}

// openCodeGoRefused só devolve true quando o servidor nega o acesso. Falha de
// rede ou qualquer outra resposta não prova que falta a assinatura. O pedido usa
// o mesmo endereço e os mesmos cabeçalhos do uso real, porém sem novas tentativas.
func openCodeGoRefused(ctx context.Context, zenBase, apiKey string) bool {
	reqCtx, cancel := context.WithTimeout(ctx, defaultModelProbe)
	defer cancel()
	goBase := resolveGoCatalogURL(zenBase)
	if rt := lookupOpenCodeRoute(reqCtx, "go", openCodeGoDefault, apiKey, zenBase); rt.Protocol == "chat-completions" {
		goBase = rt.BaseURL
	}
	body := fmt.Sprintf(`{"model":%q,"max_tokens":1,"messages":[{"role":"user","content":"ok"}]}`, openCodeGoDefault)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, strings.TrimRight(goBase, "/")+"/chat/completions", strings.NewReader(body))
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Transport: &openCodeTransport{base: sharedHTTPTransport(), fallback: newFallbackSessionID()}}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return true
	}
	if resp.StatusCode < 400 {
		return false
	}
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	low := strings.ToLower(string(msg))
	return strings.Contains(low, "entitlementerror") || strings.Contains(low, "subscription required")
}

// OpenAIDefaultModel escolhe o modelo inicial da OpenAI. Um OPENAI_BASE_URL
// próprio (Grok, servidor local…) pode não ter o gpt-5, então consulta a lista
// de modelos dele. Sem resposta, mantém o gpt-5; devolve "" quando a lista não
// tem nenhum modelo de conversa.
func OpenAIDefaultModel(ctx context.Context) string {
	base := strings.TrimRight(strings.TrimSpace(resolveEnvForContext(ctx, "openai", "OPENAI_BASE_URL")), "/")
	if u, err := url.Parse(base); base == "" || err != nil || strings.EqualFold(u.Hostname(), "api.openai.com") {
		return openAIDefaultModel
	}
	ids := listOpenAICompatibleModels(ctx, base, resolveEnvForContext(ctx, "openai", "OPENAI_API_KEY"))
	for _, want := range []string{openAIDefaultModel, "grok-4.7", "grok-4"} {
		for _, id := range ids {
			if strings.EqualFold(id, want) {
				return want
			}
		}
	}
	for _, id := range ids {
		if isChatModelID(id) {
			return "openai:" + id
		}
	}
	if len(ids) > 0 {
		return ""
	}
	return openAIDefaultModel
}

func listOpenAICompatibleModels(ctx context.Context, base, apiKey string) []string {
	reqCtx, cancel := context.WithTimeout(ctx, defaultModelProbe)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, base+"/models", nil)
	if err != nil {
		return nil
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	var parsed struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&parsed) != nil {
		return nil
	}
	ids := make([]string, 0, len(parsed.Data))
	for _, m := range parsed.Data {
		if id := strings.TrimSpace(m.ID); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

// isChatModelID descarta modelos que não conversam. O "@" também sai porque
// separa provedor e conta nas especificações de modelo do HiveMind.
func isChatModelID(id string) bool {
	low := strings.ToLower(id)
	for _, bad := range []string{"@", "embed", "image", "imagine", "video", "audio", "tts", "whisper", "transcri", "moderation", "rerank", "dall-e"} {
		if strings.Contains(low, bad) {
			return false
		}
	}
	return true
}
