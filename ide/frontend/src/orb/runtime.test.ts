import { afterEach, describe, expect, it, vi } from "vitest";
import { isOrbRuntime } from "./runtime";

describe("isOrbRuntime", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("fora de um navegador não é o Orb", () => {
    expect(isOrbRuntime()).toBe(false);
  });

  it("detecta a janela do Orb pelo binding OrbApp", () => {
    vi.stubGlobal("window", { go: { main: { OrbApp: {} } }, location: { search: "" } });
    expect(isOrbRuntime()).toBe(true);
  });

  it("detecta pelo parâmetro ?orb=1 e ignora a janela da IDE", () => {
    vi.stubGlobal("window", { go: { main: { App: {} } }, location: { search: "?orb=1" } });
    expect(isOrbRuntime()).toBe(true);
    vi.stubGlobal("window", { go: { main: { App: {} } }, location: { search: "" } });
    expect(isOrbRuntime()).toBe(false);
    vi.stubGlobal("window", { location: { search: "?orb=0" } });
    expect(isOrbRuntime()).toBe(false);
  });
});
