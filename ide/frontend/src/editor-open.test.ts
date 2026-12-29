import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { openFileInEditor } from "./editor";
import { state } from "./state";
import type { EditorTab, ProjectInfo } from "./types";

// Leituras controladas: cada ReadFile fica pendente até o teste liberar.
function deferredBackend() {
  const waiting = new Map<string, Array<(content: string) => void>>();
  const ReadFile = vi.fn((_root: string, relPath: string) =>
    new Promise<string>((resolve) => {
      const list = waiting.get(relPath) || [];
      list.push(resolve);
      waiting.set(relPath, list);
    })
  );
  const release = (relPath: string, content: string) => {
    for (const resolve of waiting.get(relPath) || []) resolve(content);
    waiting.delete(relPath);
  };
  return { ReadFile, release };
}

const fileTabs = () => state.editorTabs.filter((t) => t.kind === "file").map((t) => t.relPath);

describe("openFileInEditor (corridas de abertura)", () => {
  let backend: ReturnType<typeof deferredBackend>;

  beforeEach(() => {
    backend = deferredBackend();
    vi.stubGlobal("window", { go: { main: { App: { ReadFile: backend.ReadFile } } } });
    // Sem DOM (ambiente node): os renders encontram contêineres nulos e saem cedo.
    vi.stubGlobal("document", {
      getElementById: () => null,
      querySelector: () => null,
      querySelectorAll: () => [],
    });
    state.project = { root: "/work/acme/app-mobile", name: "app-mobile" } as unknown as ProjectInfo;
    state.activeProjectId = "proj-1";
    state.editorTabs = [];
    state.activeEditorPath = "";
    state.busyOps.clear();
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    state.project = null;
    state.activeProjectId = "";
    state.editorTabs = [];
    state.activeEditorPath = "";
  });

  it("duplo clique faz uma leitura e cria uma única aba", async () => {
    const first = openFileInEditor("src/app.ts", "app.ts");
    const second = openFileInEditor("src/app.ts", "app.ts");
    expect(backend.ReadFile).toHaveBeenCalledTimes(1);
    backend.release("src/app.ts", "export {};\n");
    await Promise.all([first, second]);
    expect(fileTabs()).toEqual(["src/app.ts"]);
    expect(state.activeEditorPath).toBe("src/app.ts");
    expect(state.busyOps.has("open-file")).toBe(false);
  });

  it("abrir A e depois B deixa B ativa mesmo quando A resolve por último", async () => {
    const a = openFileInEditor("a.ts", "a.ts");
    const b = openFileInEditor("b.ts", "b.ts");
    backend.release("b.ts", "b");
    await b;
    expect(state.activeEditorPath).toBe("b.ts");
    expect(state.busyOps.has("open-file")).toBe(true); // A ainda carregando
    backend.release("a.ts", "a");
    await a;
    expect(state.activeEditorPath).toBe("b.ts");
    expect(fileTabs().sort()).toEqual(["a.ts", "b.ts"]);
    expect(state.busyOps.has("open-file")).toBe(false);
  });

  it("trocar de projeto durante a leitura não empurra a aba para o outro projeto", async () => {
    const pending = openFileInEditor("README.md", "README.md");
    const otherTabs: EditorTab[] = [];
    state.activeProjectId = "proj-2";
    state.project = { root: "/work/acme/app-web", name: "app-web" } as unknown as ProjectInfo;
    state.editorTabs = otherTabs;
    state.activeEditorPath = "";
    backend.release("README.md", "# acme\n");
    await pending;
    expect(otherTabs).toEqual([]);
    expect(state.activeEditorPath).toBe("");
    expect(backend.ReadFile).toHaveBeenCalledWith("/work/acme/app-mobile", "README.md");
  });

  it("substituir o projeto na mesma aba lê de novo o arquivo de mesmo caminho", async () => {
    const old = openFileInEditor("README.md", "README.md");
    // Mesmo id de aba, outra raiz.
    state.project = { root: "/work/acme/app-web", name: "app-web" } as unknown as ProjectInfo;
    const current = openFileInEditor("README.md", "README.md");
    expect(backend.ReadFile).toHaveBeenCalledTimes(2);
    expect(backend.ReadFile).toHaveBeenLastCalledWith("/work/acme/app-web", "README.md");
    backend.release("README.md", "# acme\n");
    await Promise.all([old, current]);
    expect(fileTabs()).toEqual(["README.md"]);
    expect(state.activeEditorPath).toBe("README.md");
    expect(state.busyOps.has("open-file")).toBe(false);
  });

  it("o pedido mais recente para o mesmo arquivo define a linha de destino", async () => {
    const first = openFileInEditor("docs/guia.md", "guia.md");
    const second = openFileInEditor("docs/guia.md", "guia.md", 12);
    backend.release("docs/guia.md", "# guia\n");
    await Promise.all([first, second]);
    const tab = state.editorTabs.find((t) => t.relPath === "docs/guia.md");
    // Com linha de destino o Markdown abre em modo código para o salto funcionar.
    expect(tab?.mdView).toBe("source");
    expect(fileTabs()).toEqual(["docs/guia.md"]);
  });

  it("aba já aberta é só ativada, sem nova leitura", async () => {
    state.editorTabs = [{ kind: "file", relPath: "a.ts", name: "a.ts", content: "a", dirty: true, mdView: "source" } as EditorTab];
    await openFileInEditor("a.ts", "a.ts");
    expect(backend.ReadFile).not.toHaveBeenCalled();
    expect(state.activeEditorPath).toBe("a.ts");
    expect(state.editorTabs[0].content).toBe("a");
  });
});
