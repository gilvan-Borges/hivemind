import { describe, expect, it } from "vitest";
import { forgetWrittenHtml, setHtmlIfChanged } from "./html-cache";

// Elemento falso que conta as escritas de innerHTML (ambiente node, sem DOM).
function fakeEl() {
  let html = "";
  const el = {
    writes: 0,
    get innerHTML() { return html; },
    set innerHTML(v: string) { html = v; el.writes++; },
  };
  return el;
}

describe("setHtmlIfChanged", () => {
  it("60 renders com o mesmo HTML fazem uma única escrita", () => {
    const el = fakeEl();
    let rebinds = 0;
    for (let i = 0; i < 60; i++) {
      if (setHtmlIfChanged(el, "<button>Autorizar</button>")) rebinds++;
    }
    expect(el.writes).toBe(1);
    expect(rebinds).toBe(1);
  });

  it("escreve de novo quando o HTML ou a assinatura mudam", () => {
    const el = fakeEl();
    expect(setHtmlIfChanged(el, "<i>a</i>", "lane-1")).toBe(true);
    expect(setHtmlIfChanged(el, "<i>a</i>", "lane-1")).toBe(false);
    expect(setHtmlIfChanged(el, "<i>a</i>", "lane-2")).toBe(true);
    expect(setHtmlIfChanged(el, "<i>b</i>", "lane-2")).toBe(true);
    expect(el.writes).toBe(3);
    expect(el.innerHTML).toBe("<i>b</i>");
  });

  it("elementos diferentes não compartilham memória", () => {
    const a = fakeEl();
    const b = fakeEl();
    setHtmlIfChanged(a, "x");
    expect(setHtmlIfChanged(b, "x")).toBe(true);
  });

  it("forgetWrittenHtml força a próxima escrita", () => {
    const el = fakeEl();
    setHtmlIfChanged(el, "x");
    forgetWrittenHtml(el);
    expect(setHtmlIfChanged(el, "x")).toBe(true);
    expect(el.writes).toBe(2);
  });

  it("uma escrita que lança não fica memorizada: a próxima chamada escreve", () => {
    let html = "";
    let fail = true;
    const el = {
      get innerHTML() { return html; },
      set innerHTML(v: string) {
        if (fail) throw new Error("NotFoundError");
        html = v;
      },
    };
    expect(() => setHtmlIfChanged(el, "x")).toThrow();
    fail = false;
    expect(setHtmlIfChanged(el, "x")).toBe(true);
    expect(el.innerHTML).toBe("x");
  });
});
