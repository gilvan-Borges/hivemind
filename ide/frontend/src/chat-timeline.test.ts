import { describe, expect, it, vi } from "vitest";
import {
  appendSanitizedChunk,
  autoResizeTextarea,
  groupConversationItems,
  memoizeMessageText,
  sanitizeAssistantText,
  sanitizeAssistantTextFull,
  summarizeActivityGroup,
} from "./chat-timeline";
import type { ChatMessage } from "./types";

function msg(over: Partial<ChatMessage> & { id: string; kind: ChatMessage["kind"] }): ChatMessage {
  return {
    label: "",
    text: "",
    ...over,
  };
}

describe("sanitizeAssistantText", () => {
  it("remove envelope JSON vazio apenas com tool_calls", () => {
    const raw = '{"text":"","tool_calls":[{"arguments":{"path":"."},"id":"tc_list_root","name":"list_dir"}]}';
    expect(sanitizeAssistantText(raw)).toBe("");
  });

  it("extrai o texto interno de um envelope completo", () => {
    const raw = '{"text":"Olá, encontrei 3 arquivos.","tool_calls":[]}';
    expect(sanitizeAssistantText(raw)).toBe("Olá, encontrei 3 arquivos.");
  });

  it("não vaza JSON parcial de tool_calls em chunks incompletos", () => {
    expect(sanitizeAssistantText('{"text":"","tool_calls":[{"id":"1"')).toBe("");
    expect(sanitizeAssistantText('{"text":"Analisando\\nlinha 2')).toBe("Analisando\nlinha 2");
  });

  it("preserva JSON normal escrito como resposta real e espaços em chunks simples", () => {
    expect(sanitizeAssistantText('{"status":"ok","count":3}')).toBe('{"status":"ok","count":3}');
    expect(sanitizeAssistantText("Vou ver o ")).toBe("Vou ver o ");
  });

  it("remove envelope embutido após prosa e evita duplicar o texto", () => {
    const raw =
      'Lendo arquivos...{"text":"Lendo arquivos...","tool_calls":[{"id":"call-1","name":"read_file","arguments":{"path":"OrderEvent.java"}}]}';
    expect(sanitizeAssistantText(raw)).toBe("Lendo arquivos...");
  });

  it("remove fragmento órfão de cauda de tool_calls sem abrir chaves", () => {
    const raw =
      '"call-5","name":"read_file"},{"arguments":{"end_line":120,"path":"src/OrderEvent.java","start_line":1},"id":"call-6","name":"read_file"}]}';
    expect(sanitizeAssistantText(raw)).toBe("");

    const withProse =
      'Consultando módulo.\n"call-5","name":"read_file"},{"arguments":{"end_line":120,"path":"src/OrderEvent.java","start_line":1},"id":"call-6","name":"read_file"}]}';
    expect(sanitizeAssistantText(withProse)).toBe("Consultando módulo.");
  });

  it("extrai text e remove tool_calls quando envelope vem em cerca markdown", () => {
    const fenced = '```json\n{"text":"Ok","tool_calls":[{"id":"1","name":"list_dir","arguments":{}}]}\n```';
    expect(sanitizeAssistantText(fenced)).toBe("Ok");
  });
});

describe("groupConversationItems", () => {
  it("recolhe thinking, Rota Jev, tools e handoff consecutivos num único bloco e filtra chief JSON vazio", () => {
    const messages: ChatMessage[] = [
      msg({ id: "u1", kind: "user", label: "Usuário", text: "Explique o repo" }),
      msg({ id: "t1", kind: "thinking", label: "Pensando", text: "lendo arquivos", durationMs: 9000 }),
      msg({ id: "r1", kind: "system", label: "Rota Jev", text: "Jev escolheu agy/agy" }),
      msg({
        id: "c-leak",
        kind: "chief",
        label: "Arquiteto (Chefe)",
        text: '{"text":"","tool_calls":[{"id":"tc1","name":"list_dir","arguments":{"path":"."}}]}',
      }),
      msg({ id: "tl1", kind: "tool", label: "Chefe", toolName: "list_dir", toolDetail: ".", text: "list_dir" }),
      msg({ id: "tl2", kind: "tool", label: "Chefe", toolName: "read_file", toolDetail: "README.md", text: "read_file" }),
      msg({ id: "ho1", kind: "handoff", label: "Handoff da Equipe", text: "Devs acionados" }),
      msg({ id: "c1", kind: "chief", label: "Arquiteto (Chefe)", text: "Aqui está o resumo." }),
    ];

    const items = groupConversationItems(messages, false);
    expect(items).toHaveLength(3);
    expect(items[0]).toMatchObject({ kind: "message", id: "u1" });
    expect(items[1]).toMatchObject({ kind: "activity", active: false });
    if (items[1].kind === "activity") {
      expect(items[1].messages).toHaveLength(5);
    }
    expect(items[2]).toMatchObject({ kind: "message", id: "c1" });
  });

  it("mantém aprovações e erros fora do bloco recolhível e marca ativo quando ainda rodando no final", () => {
    const messages: ChatMessage[] = [
      msg({ id: "u1", kind: "user", label: "Você", text: "Editar" }),
      msg({ id: "tl1", kind: "tool", label: "Agent Hive", toolName: "read_file", toolDetail: "go.mod", text: "read_file", active: false }),
      msg({ id: "ap1", kind: "approval", label: "Aprovação", text: "Autorizar escrita?" }),
      msg({ id: "tl2", kind: "tool", label: "Agent Hive", toolName: "write_file", toolDetail: "a.go", text: "write_file", active: true }),
    ];

    const items = groupConversationItems(messages, true);
    expect(items).toHaveLength(4);
    expect(items[1]).toMatchObject({ kind: "activity", active: false });
    expect(items[2]).toMatchObject({ kind: "message", id: "ap1" });
    expect(items[3]).toMatchObject({ kind: "activity", active: true });
  });
});

describe("summarizeActivityGroup", () => {
  it("gera títulos concisos para estado ativo e concluído", () => {
    const activeMsgs: ChatMessage[] = [
      msg({ id: "t1", kind: "thinking", label: "Pensando", active: true, startedAt: 1_000 }),
      msg({ id: "tl1", kind: "tool", label: "Chefe", toolName: "read_file", toolDetail: "README.md", text: "read_file", active: true }),
      msg({ id: "tl2", kind: "tool", label: "Chefe", toolName: "list_dir", toolDetail: "ide", text: "list_dir", active: false }),
    ];
    const activeSum = summarizeActivityGroup(activeMsgs, true, 6_000, () => "Analisando README.md");
    expect(activeSum.title).toBe("Analisando README.md · 2 passos");
    expect(activeSum.elapsedText).toBe("5s");

    const doneMsgs: ChatMessage[] = [
      msg({ id: "t1", kind: "thinking", label: "Pensando", durationMs: 9_000 }),
      msg({ id: "tl1", kind: "tool", label: "Chefe", toolName: "read_file", text: "read_file" }),
    ];
    const doneSum = summarizeActivityGroup(doneMsgs, false, 10_000);
    expect(doneSum.title).toBe("Pensou por 9s · 1 passo");
    expect(doneSum.elapsedText).toBe("");
  });
});

describe("autoResizeTextarea", () => {
  it("ajusta a altura entre minPx e maxPx conforme scrollHeight", () => {
    const fakeEl = {
      scrollHeight: 68,
      style: { height: "", overflowY: "" },
    } as unknown as HTMLTextAreaElement;

    autoResizeTextarea(fakeEl, 22, 180);
    expect(fakeEl.style.height).toBe("68px");
    expect(fakeEl.style.overflowY).toBe("hidden");

    Object.defineProperty(fakeEl, "scrollHeight", { value: 320, configurable: true });
    autoResizeTextarea(fakeEl, 22, 180);
    expect(fakeEl.style.height).toBe("180px");
    expect(fakeEl.style.overflowY).toBe("auto");
  });

  it("mantém cartão de tarefas (kind=tasks) visível fora do bloco recolhido de atividade", () => {
    const items = groupConversationItems([
      msg({ id: "u1", kind: "user", label: "Você", text: "implementar feature" }),
      msg({ id: "t1", kind: "thinking", label: "Pensando", text: "lendo arquivos" }),
      msg({ id: "tk1", kind: "tasks", label: "Tarefas", text: "" }),
      msg({ id: "tl1", kind: "tool", label: "Chefe", toolName: "read_file", text: "read_file" }),
    ], true);
    expect(items.map((i) => i.kind)).toEqual(["message", "activity", "message", "activity"]);
    expect(items[2].kind === "message" && items[2].message.kind).toBe("tasks");
  });
});

// Gerador determinístico (LCG) para os testes diferenciais abaixo.
function makeRng(seed: number) {
  let x = seed >>> 0;
  return () => {
    x = (Math.imul(x, 1664525) + 1013904223) >>> 0;
    return x / 0x100000000;
  };
}

const ENVELOPE_FRAGMENTS = [
  "Vou ler o arquivo. ", "ok\n", "{", "}", "[", "]", ",", ":", '"', "```", "```json\n", "\n", " ",
  '"text"', '"tool_calls"', '"arguments"', '"name"', '"id"', '"call-1"', '"read_file"',
  '{"text":"', '","tool_calls":[', '{"arguments":{', '"path":"src/app.ts"}', '"name":"list_dir"}', "]}",
  "texto", "tool_calls", "arguments", "\\n", "PROJ-123", "{\"status\":\"ok\"}",
];

function randomEnvelopeText(rng: () => number): string {
  const parts: string[] = [];
  const n = 1 + Math.floor(rng() * 9);
  for (let i = 0; i < n; i++) parts.push(ENVELOPE_FRAGMENTS[Math.floor(rng() * ENVELOPE_FRAGMENTS.length)]);
  return parts.join("");
}

describe("sanitizeAssistantText — atalho sem marcadores", () => {
  it("é idêntico ao caminho completo em um corpus com e sem envelope", () => {
    const rng = makeRng(20261228);
    for (let i = 0; i < 4000; i++) {
      const text = randomEnvelopeText(rng);
      expect(sanitizeAssistantText(text)).toBe(sanitizeAssistantTextFull(text));
    }
  });

  it("texto comum longo volta intacto (mesma string)", () => {
    const prose = "Linha de resposta sem JSON. ".repeat(2000);
    expect(sanitizeAssistantText(prose)).toBe(prose);
  });
});

describe("appendSanitizedChunk", () => {
  // Referência: o que o handler de streaming fazia antes (sanitiza tudo a cada token).
  const streamReference = (chunks: string[]) => {
    let text = "";
    const steps: string[] = [];
    for (const c of chunks) {
      text = sanitizeAssistantTextFull(text + c);
      steps.push(text);
    }
    return steps;
  };
  const streamIncremental = (chunks: string[]) => {
    const m = { text: "" };
    const steps: string[] = [];
    for (const c of chunks) {
      m.text = appendSanitizedChunk(m, c);
      steps.push(m.text);
    }
    return steps;
  };

  it("produz o mesmo texto que sanitizar tudo a cada token, inclusive com envelope partido entre chunks", () => {
    const rng = makeRng(7);
    for (let i = 0; i < 1500; i++) {
      const full = randomEnvelopeText(rng) + randomEnvelopeText(rng);
      const chunks: string[] = [];
      for (let pos = 0; pos < full.length; ) {
        const size = 1 + Math.floor(rng() * 7);
        chunks.push(full.slice(pos, pos + size));
        pos += size;
      }
      expect(streamIncremental(chunks)).toEqual(streamReference(chunks));
    }
  });

  it("marcador partido exatamente na emenda cai no caminho completo", () => {
    const chunks = ["Lendo arquivos...", '{"te', 'xt":"Lendo arquivos...","tool_', 'calls":[{"id":"call-1","name":"read_file","arguments":{"path":"src/app.ts"}}]}'];
    // Só a equivalência com o comportamento anterior é garantida aqui: o
    // re-sanitizar token a token já era com perda para envelopes partidos.
    const out = streamIncremental(chunks);
    expect(out).toEqual(streamReference(chunks));
    // No 3º chunk o marcador "text" se completa atravessando a emenda.
    expect(out[1]).toBe('Lendo arquivos...{"te');
    expect(out[2]).toBe("Lendo arquivos...");
  });

  it("texto trocado por fora (mensagem final) não reaproveita a verificação antiga", () => {
    const m = { text: "abc" };
    m.text = appendSanitizedChunk(m, "def");
    m.text = '{"text":"novo"';
    m.text = appendSanitizedChunk(m, ',"tool_calls":[]}');
    expect(m.text).toBe("novo");
  });
});

describe("memoização da sanitização por mensagem", () => {
  it("um flush re-sanitiza só as mensagens que mudaram, não a lane inteira", () => {
    const sanitize = vi.fn((text: string) => sanitizeAssistantText(text));
    const cleanText = memoizeMessageText(sanitize);
    const messages: ChatMessage[] = [];
    for (let i = 0; i < 200; i++) {
      messages.push(msg({ id: `c${i}`, kind: "chief", label: "Chefe", text: `resposta ${i}` }));
    }

    groupConversationItems(messages, true, cleanText);
    expect(sanitize).toHaveBeenCalledTimes(200);

    // 30 frames de streaming: só a última mensagem recebe tokens.
    const tail = messages[messages.length - 1];
    for (let frame = 0; frame < 30; frame++) {
      tail.text += " token";
      groupConversationItems(messages, true, cleanText);
    }
    expect(sanitize).toHaveBeenCalledTimes(200 + 30);

    // Flush sem mudança nenhuma: zero chamadas novas.
    groupConversationItems(messages, true, cleanText);
    expect(sanitize).toHaveBeenCalledTimes(230);
  });

  it("o resultado memoizado acompanha a troca do texto", () => {
    const cleanText = memoizeMessageText(sanitizeAssistantText);
    const m = { text: '{"text":"Olá","tool_calls":[]}' };
    expect(cleanText(m)).toBe("Olá");
    m.text = "outro";
    expect(cleanText(m)).toBe("outro");
  });

  it("groupConversationItems mantém o filtro de mensagens vazias com a memoização padrão", () => {
    const messages = [
      msg({ id: "u1", kind: "user", text: "oi" }),
      msg({ id: "c1", kind: "chief", text: '{"text":"","tool_calls":[{"id":"1","name":"list_dir","arguments":{}}]}' }),
      msg({ id: "c2", kind: "chief", text: "resposta" }),
    ];
    const ids = () => groupConversationItems(messages, false).map((it) => it.id);
    expect(ids()).toEqual(["u1", "c2"]);
    messages[1].text = "agora tem texto";
    expect(ids()).toEqual(["u1", "c1", "c2"]);
  });
});
