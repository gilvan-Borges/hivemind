import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const syncCodeMirrorDoc = vi.hoisted(() => vi.fn((_key: string, _text: string) => true));
vi.mock("./cm-editor", async (original) => ({
  ...(await original<typeof import("./cm-editor")>()),
  syncCodeMirrorDoc,
}));

import { reloadCleanOpenTabs } from "./editor";
import { state } from "./state";
import type { EditorTab, ProjectInfo } from "./types";

const readme = (content: string): EditorTab =>
  ({ kind: "file", relPath: "README.md", name: "README.md", content, dirty: false, mdView: "source" }) as EditorTab;

describe("reloadCleanOpenTabs", () => {
  let release: (content: string) => void;

  beforeEach(() => {
    syncCodeMirrorDoc.mockClear();
    const ReadFile = () => new Promise<string>((resolve) => { release = resolve; });
    vi.stubGlobal("window", { go: { main: { App: { ReadFile } } } });
    vi.stubGlobal("document", {
      getElementById: () => null,
      querySelector: () => null,
      querySelectorAll: () => [],
    });
    state.project = { root: "/work/acme/app-mobile", name: "app-mobile" } as unknown as ProjectInfo;
    state.activeProjectId = "proj-1";
    state.editorTabs = [readme("antigo")];
    state.activeEditorPath = "README.md";
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    state.project = null;
    state.activeProjectId = "";
    state.editorTabs = [];
    state.activeEditorPath = "";
  });

  it("leva o conteúdo novo do disco para o editor ativo", async () => {
    const reloading = reloadCleanOpenTabs();
    release("do disco");
    await reloading;
    expect(syncCodeMirrorDoc).toHaveBeenCalledTimes(1);
    expect(state.editorTabs[0].content).toBe("do disco");
  });

  it("não escreve no editor do projeto que substituiu este na mesma aba", async () => {
    const reloading = reloadCleanOpenTabs();
    state.project = { root: "/work/acme/app-web", name: "app-web" } as unknown as ProjectInfo;
    state.editorTabs = [readme("outro projeto")];
    release("do projeto antigo");
    await reloading;
    expect(syncCodeMirrorDoc).not.toHaveBeenCalled();
    expect(state.editorTabs[0].content).toBe("outro projeto");
  });
});
