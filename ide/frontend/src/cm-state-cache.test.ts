import { describe, expect, it } from "vitest";
import { EditorSelection, EditorState, StateEffect } from "@codemirror/state";
import { history, undo } from "@codemirror/commands";
import { EditorStateCache, createLineEndingKeeper, detectLineEnding, editorTabKey, minimalTextChange, normalizeDocText, withLineEnding } from "./cm-state-cache";

const makeState = (doc: string) => EditorState.create({ doc, extensions: [history()] });

// Simula a view: monta key e devolve o estado escolhido pelo cache.
function mount(cache: EditorStateCache, live: { state: EditorState | null }, key: string, content: string) {
  if (live.state) cache.saveMounted(live.state, null);
  const resolved = cache.resolve(key, content, () => makeState(content));
  live.state = resolved.state;
  return resolved;
}

describe("EditorStateCache", () => {
  it("devolve doc editado, seleção e undo ao voltar para a aba", () => {
    const cache = new EditorStateCache();
    const live = { state: null as EditorState | null };
    const keyA = editorTabKey("proj-1", "src/app.ts");
    const keyB = editorTabKey("proj-1", "src/util.ts");

    mount(cache, live, keyA, "const a = 1;\n");
    // Usuário digita na aba A: a aba guarda o texto novo em tab.content.
    const edited = live.state!.update({
      changes: { from: 0, insert: "// PROJ-123\n" },
      selection: EditorSelection.single(3, 11),
    }).state;
    live.state = edited;
    const contentA = edited.doc.toString();

    const b = mount(cache, live, keyB, "export const b = 2;\n");
    expect(b.reused).toBe(false);
    expect(cache.mountedKey()).toBe(keyB);

    const back = mount(cache, live, keyA, contentA);
    expect(back.reused).toBe(true);
    expect(back.state.doc.toString()).toBe("// PROJ-123\nconst a = 1;\n");
    expect(back.state.selection.main.from).toBe(3);
    expect(back.state.selection.main.to).toBe(11);

    // O histórico de undo veio junto com o estado.
    let undone: EditorState | null = null;
    const ok = undo({ state: back.state, dispatch: (tr) => { undone = tr.state; } });
    expect(ok).toBe(true);
    expect(undone!.doc.toString()).toBe("const a = 1;\n");
  });

  it("projetos diferentes com o mesmo relPath e mesmo conteúdo têm entradas separadas", () => {
    const cache = new EditorStateCache();
    const live = { state: null as EditorState | null };
    const keyA = editorTabKey("proj-1", "README.md");
    const keyB = editorTabKey("proj-2", "README.md");
    expect(keyA).not.toBe(keyB);

    const a = mount(cache, live, keyA, "# acme\n");
    const b = mount(cache, live, keyB, "# acme\n");
    expect(b.reused).toBe(false);
    expect(b.state).not.toBe(a.state);
    expect(cache.size()).toBe(2);

    // Editar no projeto 2 não muda o que o projeto 1 recebe de volta.
    live.state = live.state!.update({ changes: { from: 0, insert: "x" } }).state;
    const backA = mount(cache, live, keyA, "# acme\n");
    expect(backA.reused).toBe(true);
    expect(backA.state.doc.toString()).toBe("# acme\n");
    expect(cache.get(keyB)!.state.doc.toString()).toBe("x# acme\n");
  });

  it("recria o estado quando o conteúdo da aba mudou por fora", () => {
    const cache = new EditorStateCache();
    const live = { state: null as EditorState | null };
    const key = editorTabKey("proj-1", "main.go");
    mount(cache, live, key, "package main\n");
    const again = mount(cache, live, key, "package app\n");
    expect(again.reused).toBe(false);
    expect(again.state.doc.toString()).toBe("package app\n");
  });

  it("reaproveita o estado de arquivo CRLF (o doc do CodeMirror é normalizado)", () => {
    const cache = new EditorStateCache();
    const live = { state: null as EditorState | null };
    const key = editorTabKey("proj-1", "notes.txt");
    mount(cache, live, key, "a\r\nb\r\n");
    expect(mount(cache, live, key, "a\r\nb\r\n").reused).toBe(true);
  });

  it("guarda o scroll junto com o estado salvo", () => {
    const cache = new EditorStateCache();
    const marker = StateEffect.define<number>().of(42);
    const keyA = editorTabKey("proj-1", "a.ts");
    const first = cache.resolve(keyA, "a", () => makeState("a"));
    expect(first.scroll).toBeNull();
    cache.saveMounted(first.state, marker);
    cache.resolve(editorTabKey("proj-1", "b.ts"), "b", () => makeState("b"));
    expect(cache.resolve(keyA, "a", () => makeState("a")).scroll).toBe(marker);
  });

  it("aba esquecida não é regravada pelo save da view e fechar o projeto limpa só as dele", () => {
    const cache = new EditorStateCache();
    const k1 = editorTabKey("proj-1", "a.ts");
    const k2 = editorTabKey("proj-1", "b.ts");
    const k3 = editorTabKey("proj-10", "a.ts");
    cache.resolve(k3, "z", () => makeState("z"));
    cache.resolve(k2, "y", () => makeState("y"));
    const s1 = cache.resolve(k1, "x", () => makeState("x")).state;

    cache.forget(k1);
    expect(cache.mountedKey()).toBeNull();
    cache.saveMounted(s1, null);
    expect(cache.get(k1)).toBeUndefined();

    cache.forgetProject("proj-1");
    expect(cache.get(k2)).toBeUndefined();
    expect(cache.get(k3)).toBeDefined();
    expect(cache.size()).toBe(1);
  });

  it("release desmarca a aba montada sem perder o cache", () => {
    const cache = new EditorStateCache();
    const key = editorTabKey("proj-1", "a.ts");
    const st = cache.resolve(key, "x", () => makeState("x")).state;
    cache.saveMounted(st, null);
    cache.release();
    expect(cache.isMounted(key)).toBe(false);
    expect(cache.resolve(key, "x", () => makeState("y")).reused).toBe(true);
  });
});

describe("minimalTextChange", () => {
  const apply = (oldText: string, newText: string) => {
    const ch = minimalTextChange(oldText, newText);
    if (!ch) return oldText;
    return oldText.slice(0, ch.from) + ch.insert + oldText.slice(ch.to);
  };

  it("retorna null quando nada mudou", () => {
    expect(minimalTextChange("abc", "abc")).toBeNull();
  });

  it("troca só o miolo alterado", () => {
    // O "2" final é sufixo comum: só "line" -> "LINE" entra na transação.
    expect(minimalTextChange("line1\nline2\nline3\n", "line1\nLINE2\nline3\n")).toEqual({ from: 6, to: 10, insert: "LINE" });
  });

  it.each([
    ["", "abc"],
    ["abc", ""],
    ["aaa", "aa"],
    ["aa", "aaa"],
    ["abcabc", "abc"],
    ["prefix-old-suffix", "prefix-new-and-longer-suffix"],
    ["x", "y"],
  ])("aplicar a troca de %j leva a %j", (oldText, newText) => {
    expect(apply(oldText, newText)).toBe(newText);
  });

  it("normalizeDocText converte CRLF e CR soltos", () => {
    expect(normalizeDocText("a\r\nb\rc\n")).toBe("a\nb\nc\n");
    expect(normalizeDocText("sem cr")).toBe("sem cr");
  });
});

describe("fim de linha do arquivo", () => {
  it("detecta o predominante", () => {
    expect(detectLineEnding("")).toBe("\n");
    expect(detectLineEnding("sem quebra")).toBe("\n");
    expect(detectLineEnding("a\nb\n")).toBe("\n");
    expect(detectLineEnding("a\r\nb\r\n")).toBe("\r\n");
    expect(detectLineEnding("a\r\nb\nc\r\n")).toBe("\r\n");
    expect(detectLineEnding("\na\r\n")).toBe("\n");
  });

  it("editar um arquivo CRLF muda só a linha editada", () => {
    const disk = "um\r\ndois\r\ntres\r\n";
    const state = EditorState.create({ doc: disk });
    const edited = state.update({ changes: { from: 0, to: 2, insert: "UM" } }).state;
    expect(withLineEnding(edited.doc.toString(), detectLineEnding(disk))).toBe("UM\r\ndois\r\ntres\r\n");
  });

  it("segue o disco quando só o fim de linha muda por fora", () => {
    const keep = createLineEndingKeeper("a\nb\n");
    expect(keep("a\nb\n", "a1\nb\n")).toBe("a1\nb\n");
    expect(keep("a1\r\nb\r\n", "a1\nb2\n")).toBe("a1\r\nb2\r\n");
    expect(keep("a1\nb2\n", "a1\nb3\n")).toBe("a1\nb3\n");
  });

  it("apagar todas as quebras não troca o fim de linha do arquivo", () => {
    const keep = createLineEndingKeeper("a\r\nb");
    const joined = keep("a\r\nb", "ab");
    expect(keep(joined, "a\nb")).toBe("a\r\nb");
  });

  it("não duplica \\r nem toca em arquivos LF", () => {
    expect(withLineEnding("a\r\nb", "\r\n")).toBe("a\r\nb");
    expect(withLineEnding("a\nb", "\n")).toBe("a\nb");
  });
});
