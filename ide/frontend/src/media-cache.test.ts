import { describe, expect, it, vi } from "vitest";
import { AsyncLruCache } from "./media-cache";

function makeCache(now: () => number = Date.now, maxEntries = 32) {
  return new AsyncLruCache<string>({
    maxEntries,
    fallback: "",
    isHit: (v) => v.length > 0,
    negativeTtlMs: 30_000,
    now,
  });
}

describe("AsyncLruCache", () => {
  it("promise que nunca resolve: 30 renders fazem 1 leitura", () => {
    const cache = makeCache();
    const loader = vi.fn(() => new Promise<string>(() => {}));
    for (let i = 0; i < 30; i++) void cache.load("/work/acme|shots/a.png", loader);
    expect(loader).toHaveBeenCalledTimes(1);
    expect(cache.peek("/work/acme|shots/a.png")).toBeUndefined();
  });

  it("rejeição é lembrada: 1 leitura e fallback para todos", async () => {
    let clock = 1_000;
    const cache = makeCache(() => clock);
    const loader = vi.fn(async () => { throw new Error("arquivo ausente"); });
    for (let i = 0; i < 30; i++) expect(await cache.load("k", loader)).toBe("");
    expect(loader).toHaveBeenCalledTimes(1);
    expect(cache.peek("k")).toBeUndefined();

    // Depois do TTL negativo o arquivo pode ter aparecido: tenta de novo.
    clock += 30_000;
    const second = vi.fn(async () => "data:image/png;base64,AAAA");
    expect(await cache.load("k", second)).toBe("data:image/png;base64,AAAA");
    expect(second).toHaveBeenCalledTimes(1);
    expect(cache.peek("k")).toBe("data:image/png;base64,AAAA");
  });

  it("resultado vazio também conta como negativo e não é repetido", async () => {
    const cache = makeCache(() => 5);
    const loader = vi.fn(async () => "");
    await cache.load("k", loader);
    await cache.load("k", loader);
    expect(loader).toHaveBeenCalledTimes(1);
  });

  it("loader que lança de forma síncrona não quebra o chamador", async () => {
    const cache = makeCache();
    const loader = vi.fn((): Promise<string> => { throw new Error("sem backend"); });
    expect(await cache.load("k", loader)).toBe("");
    expect(await cache.load("k", loader)).toBe("");
    expect(loader).toHaveBeenCalledTimes(1);
  });

  it("acerto fica disponível de forma síncrona e não recarrega", async () => {
    const cache = makeCache();
    const loader = vi.fn(async () => "data:image/png;base64,BBBB");
    await cache.load("k", loader);
    expect(cache.peek("k")).toBe("data:image/png;base64,BBBB");
    await cache.load("k", loader);
    expect(loader).toHaveBeenCalledTimes(1);
  });

  it("expulsa a entrada menos recentemente usada ao passar do limite", async () => {
    const cache = makeCache(Date.now, 3);
    const load = (k: string) => cache.load(k, async () => `data:${k}`);
    await load("a");
    await load("b");
    await load("c");
    expect(cache.peek("a")).toBe("data:a"); // "a" volta a ser a mais recente
    await load("d");
    expect(cache.size).toBe(3);
    expect(cache.has("b")).toBe(false);
    expect(cache.has("a")).toBe(true);
    expect(cache.has("c")).toBe(true);
    expect(cache.has("d")).toBe(true);
  });
});
