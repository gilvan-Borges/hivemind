import { describe, expect, it } from "vitest";
import { createRequestSequencer } from "./request-seq";

describe("createRequestSequencer", () => {
  it("respostas fora de ordem: só a do pedido mais recente é aplicada", async () => {
    const seq = createRequestSequencer();
    let shown = "";
    const resolvers: Record<string, (v: string[]) => void> = {};
    const search = async (query: string) => {
      const token = seq.next();
      const res = await new Promise<string[]>((resolve) => { resolvers[query] = resolve; });
      if (!seq.isCurrent(token)) return;
      shown = res.join(",");
    };
    const ab = search("ab");
    const abc = search("abc");
    // "abc" responde primeiro; "ab" (mais lenta) chega depois e deve ser descartada.
    resolvers.abc(["src/abc.ts"]);
    await abc;
    expect(shown).toBe("src/abc.ts");
    resolvers.ab(["src/ab.ts", "src/abc.ts"]);
    await ab;
    expect(shown).toBe("src/abc.ts");
  });

  it("invalidate descarta o pedido em voo (campo limpo, modal fechado)", () => {
    const seq = createRequestSequencer();
    const token = seq.next();
    expect(seq.isCurrent(token)).toBe(true);
    seq.invalidate();
    expect(seq.isCurrent(token)).toBe(false);
    expect(seq.isCurrent(seq.next())).toBe(true);
  });

  it("sequenciadores são independentes entre si", () => {
    const a = createRequestSequencer();
    const b = createRequestSequencer();
    const ta = a.next();
    b.next();
    b.next();
    expect(a.isCurrent(ta)).toBe(true);
  });
});
