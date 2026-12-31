import { describe, expect, it } from "vitest";
import { RUN_ERROR_ACTION_LABEL, describeRunError } from "./run-errors";

describe("describeRunError", () => {
  // Textos copiados das mensagens reais do backend (idecore, modelx, jev).
  it.each([
    ["nenhuma IA conectada: conecte uma conta ou chave em Configurações da IDE → Provedores & Contas", "Conecte uma IA para começar", "connect-ai"],
    ["nenhum modelo adequado para a equipe padrão nas contas conectadas: escolha um modelo em Configurar", "Escolha o modelo da equipe", "configure-team"],
    ["modelo de chefe: não encontrei o agy. Defina HIVEMIND_AGY_PATH, coloque agy no PATH", "A IA desta equipe não está conectada", "connect-ai"],
    ["modelo de chefe: defina ANTHROPIC_API_KEY para usar a API da Anthropic", "A IA desta equipe não está conectada", "connect-ai"],
    ['provedor "openrouter" está desativado em Configurações → Provedores & Contas', "A IA desta equipe está desativada", "connect-ai"],
    ["OpenRouter rejeitou a chave (HTTP 401 Unauthorized): confira", "A IA recusou a chave de acesso", "connect-ai"],
    ["não consegui ler a equipe do projeto (.hivemind/team.yaml): interpretar /x/team.yaml: yaml: line 2", "O arquivo da equipe tem um erro", "open-team-file"],
  ])("explica %s", (raw, title, action) => {
    const view = describeRunError(raw);
    expect(view?.title).toBe(title);
    expect(view?.actions[0]).toBe(action);
    view?.actions.forEach((a) => expect(RUN_ERROR_ACTION_LABEL[a]).toBeTruthy());
  });

  it("não inventa explicação para erros desconhecidos", () => {
    expect(describeRunError("push de feat/x: HTTP 403 forbidden")).toBeNull();
    expect(describeRunError("")).toBeNull();
  });
});
