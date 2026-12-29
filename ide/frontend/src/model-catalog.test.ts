import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { bindModelPickerPairs, ensureCursorCatalog, ensureOpenRouterCatalog, resetModelCatalogCacheForTests } from "./models";
import { state } from "./state";

// Select falso: só o que bindModelPickerPairs usa (sem DOM, ambiente node).
function fakeSelect(value: string, key: string) {
  return {
    value,
    innerHTML: "",
    disabled: false,
    options: [] as Array<{ value: string }>,
    dataset: { mpProvider: key },
    addEventListener: vi.fn(),
  };
}

function fakeContainer(provider: string) {
  const provSel = fakeSelect(provider, "sb-dev");
  const modelSel = fakeSelect(`${provider}:auto`, "sb-dev");
  return {
    provSel,
    modelSel,
    container: {
      querySelectorAll: (sel: string) => (sel === "[data-mp-provider]" ? [provSel] : [modelSel]),
      querySelector: () => modelSel,
    } as unknown as ParentNode,
  };
}

function stubBackend(app: Record<string, unknown>) {
  vi.stubGlobal("window", { go: { main: { App: app } } });
  vi.stubGlobal("document", { getElementById: () => null });
  vi.stubGlobal("CSS", { escape: (s: string) => s });
}

describe("catálogos de modelos (single-flight)", () => {
  beforeEach(() => {
    resetModelCatalogCacheForTests();
    state.cursorModels = [];
    state.openRouterModels = [];
    state.cursorCLI = null;
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    vi.useRealTimers();
  });

  it("N binds com provedor cursor disparam no máximo uma chamada a ListCursorModels", async () => {
    let release: (v: Array<{ slug: string }>) => void = () => {};
    const ListCursorModels = vi.fn(() => new Promise<Array<{ slug: string }>>((resolve) => { release = resolve; }));
    const CursorCLIStatus = vi.fn(async () => ({ found: true, detail: "" }));
    stubBackend({ ListCursorModels, CursorCLIStatus });

    const first = fakeContainer("cursor");
    for (let i = 0; i < 40; i++) bindModelPickerPairs(first.container);
    expect(ListCursorModels).toHaveBeenCalledTimes(1);

    release([{ slug: "auto" }, { slug: "model-alpha" }]);
    await ensureCursorCatalog();
    await Promise.resolve();
    expect(state.cursorModels).toEqual(["model-alpha"]);
    // O select que esperava a carga em voo recebe o catálogo.
    expect(first.modelSel.innerHTML).toContain("cursor:model-alpha");

    // Binds posteriores (re-render por evento de lane) não chamam o Go de novo
    // nem reconstroem o select já renderizado com o catálogo.
    const later = fakeContainer("cursor");
    for (let i = 0; i < 40; i++) bindModelPickerPairs(later.container);
    await Promise.resolve();
    expect(ListCursorModels).toHaveBeenCalledTimes(1);
    expect(CursorCLIStatus).toHaveBeenCalledTimes(1);
    expect(later.modelSel.innerHTML).toBe("");
  });

  it("só a troca explícita de provedor força um novo refresh do Cursor", async () => {
    const ListCursorModels = vi.fn(async () => [{ slug: "model-alpha" }]);
    stubBackend({ ListCursorModels });
    await ensureCursorCatalog();
    await ensureCursorCatalog();
    expect(ListCursorModels).toHaveBeenCalledTimes(1);

    const picker = fakeContainer("cursor");
    bindModelPickerPairs(picker.container);
    const onChange = picker.provSel.addEventListener.mock.calls.find((c) => c[0] === "change")?.[1] as () => void;
    onChange();
    expect(ListCursorModels).toHaveBeenCalledTimes(2);
    await ensureCursorCatalog();
  });

  it("falha fica em cooldown em vez de repetir a cada bind", async () => {
    vi.useFakeTimers();
    const ListCursorModels = vi.fn(async () => { throw new Error("cli ausente"); });
    stubBackend({ ListCursorModels });
    expect(await ensureCursorCatalog()).toBe(false);
    for (let i = 0; i < 20; i++) await ensureCursorCatalog();
    expect(ListCursorModels).toHaveBeenCalledTimes(1);
    vi.advanceTimersByTime(61_000);
    await ensureCursorCatalog();
    expect(ListCursorModels).toHaveBeenCalledTimes(2);
  });

  it("OpenRouter: binds concorrentes compartilham uma única chamada", async () => {
    const ListOpenRouterModels = vi.fn(async () => [{ id: "acme/model-beta" }]);
    stubBackend({ ListOpenRouterModels });
    const picker = fakeContainer("openrouter");
    for (let i = 0; i < 25; i++) bindModelPickerPairs(picker.container);
    expect(ListOpenRouterModels).toHaveBeenCalledTimes(1);
    await ensureOpenRouterCatalog();
    await Promise.resolve();
    expect(picker.modelSel.innerHTML).toContain("acme/model-beta");
    for (let i = 0; i < 25; i++) bindModelPickerPairs(picker.container);
    expect(ListOpenRouterModels).toHaveBeenCalledTimes(1);
  });
});
