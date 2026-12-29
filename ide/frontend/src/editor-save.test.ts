import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { renameOpenFileTabs, saveActiveEditor } from "./editor";
import { state } from "./state";
import type { EditorTab, ProjectInfo } from "./types";

const fileTab = (relPath: string, content = "", dirty = false): EditorTab => ({
  kind: "file",
  relPath,
  name: relPath.split("/").pop() || relPath,
  content,
  dirty,
});

const flush = async () => {
  for (let i = 0; i < 5; i++) await Promise.resolve();
};

describe("saveActiveEditor", () => {
  let releases: Array<() => void>;
  let SaveFile: ReturnType<typeof vi.fn>;
  let tab: EditorTab;

  beforeEach(() => {
    releases = [];
    SaveFile = vi.fn(() => new Promise<void>((resolve) => { releases.push(resolve); }));
    vi.stubGlobal("window", { go: { main: { App: { SaveFile } } } });
    vi.stubGlobal("document", {
      getElementById: () => null,
      querySelector: () => null,
      querySelectorAll: () => [],
    });
    tab = fileTab("notes.txt", "v1", true);
    state.project = { root: "/work/acme/app-mobile", name: "app-mobile" } as unknown as ProjectInfo;
    state.activeProjectId = "proj-1";
    state.editorTabs = [tab];
    state.activeEditorPath = "notes.txt";
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    state.project = null;
    state.activeProjectId = "";
    state.editorTabs = [];
    state.activeEditorPath = "";
  });

  it("limpa o indicador quando nada mudou durante a gravação", async () => {
    const saving = saveActiveEditor();
    await flush();
    releases[0]();
    await saving;
    expect(SaveFile).toHaveBeenCalledWith("/work/acme/app-mobile", "notes.txt", "v1");
    expect(tab.dirty).toBe(false);
  });

  it("mantém a aba suja quando o usuário digita durante a gravação", async () => {
    const saving = saveActiveEditor();
    await flush();
    tab.content = "v2";
    releases[0]();
    await saving;
    expect(tab.dirty).toBe(true);
  });

  it("grava em ordem quando dois salvamentos se sobrepõem", async () => {
    const first = saveActiveEditor();
    await flush();
    tab.content = "v2";
    const second = saveActiveEditor();
    await flush();
    expect(SaveFile).toHaveBeenCalledTimes(1);
    releases[0]();
    await first;
    await flush();
    expect(SaveFile).toHaveBeenCalledTimes(2);
    expect(SaveFile).toHaveBeenLastCalledWith("/work/acme/app-mobile", "notes.txt", "v2");
    releases[1]();
    await second;
    expect(tab.dirty).toBe(false);
  });
});

describe("renameOpenFileTabs", () => {
  it("acompanha arquivos dentro de uma pasta renomeada", () => {
    const tabs = [fileTab("src/a.ts"), fileTab("src/lib/b.ts"), fileTab("srcs/c.ts")];
    const renamed = renameOpenFileTabs(tabs, "src", "app/core");
    expect(tabs.map((t) => t.relPath)).toEqual(["app/core/a.ts", "app/core/lib/b.ts", "srcs/c.ts"]);
    expect(renamed.get("src/a.ts")).toBe("app/core/a.ts");
    expect(renamed.size).toBe(2);
  });

  it("renomear um arquivo atualiza o nome da aba", () => {
    const tabs = [fileTab("src/a.ts")];
    renameOpenFileTabs(tabs, "src/a.ts", "src/z.ts");
    expect(tabs[0]).toMatchObject({ relPath: "src/z.ts", name: "z.ts" });
  });
});
