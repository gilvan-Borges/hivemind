/** Traduz erros de execução da equipe para linguagem comum, com o próximo passo. */

export type RunErrorAction = "connect-ai" | "configure-team" | "open-team-file";

export interface RunErrorView {
  title: string;
  hint: string;
  actions: RunErrorAction[];
}

export const RUN_ERROR_ACTION_LABEL: Record<RunErrorAction, string> = {
  "connect-ai": "Conectar IA",
  "configure-team": "Escolher outro modelo",
  "open-team-file": "Abrir arquivo da equipe",
};

/** Devolve null quando o erro não é conhecido: nesse caso o texto original é mostrado. */
export function describeRunError(raw: string): RunErrorView | null {
  const text = String(raw || "");
  if (/nenhuma IA conectada/i.test(text)) {
    return {
      title: "Conecte uma IA para começar",
      hint: "A equipe precisa de pelo menos uma conta ou chave de IA. Depois de conectar, envie a mensagem de novo.",
      actions: ["connect-ai"],
    };
  }
  if (/nenhum modelo adequado para a equipe padrão/i.test(text)) {
    return {
      title: "Escolha o modelo da equipe",
      hint: "A IDE não encontrou um modelo para usar sozinha nas contas conectadas. Escolha um para a equipe.",
      actions: ["configure-team", "connect-ai"],
    };
  }
  if (/provedor "[^"]*" está desativado/i.test(text)) {
    return {
      title: "A IA desta equipe está desativada",
      hint: "Ative-a de novo nas configurações ou escolha outro modelo para a equipe.",
      actions: ["connect-ai", "configure-team"],
    };
  }
  if (/rejeitou (a chave|o token)|negou acesso \(HTTP 403\)|(incorrect|invalid)[ _]api[ _]key|api key not valid/i.test(text)) {
    return {
      title: "A IA recusou a chave de acesso",
      hint: "A chave pode ter expirado ou estar incompleta. Confira a conta nas configurações.",
      actions: ["connect-ai"],
    };
  }
  if (
    /não encontrei o agy|token do OpenCode não configurado|nenhum modelo elegível com credencial ativa/i.test(text) ||
    /defina (GOOGLE_API_KEY|GOOGLE_CLOUD_PROJECT|OPENROUTER_API_KEY|ANTHROPIC_API_KEY|OPENAI_API_KEY|CURSOR_API_KEY)/.test(text)
  ) {
    return {
      title: "A IA desta equipe não está conectada",
      hint: "Conecte a conta dela ou escolha outro modelo para a equipe.",
      actions: ["connect-ai", "configure-team"],
    };
  }
  if (/não consegui ler a equipe do projeto/i.test(text)) {
    return {
      title: "O arquivo da equipe tem um erro",
      hint: "O arquivo .hivemind/team.yaml não pôde ser lido. Corrija o trecho indicado nos detalhes técnicos.",
      actions: ["open-team-file"],
    };
  }
  return null;
}
