import { describe, expect, it } from "vitest";
import { NARROW_WINDOW_PX, dragPane, fitPanes, isNarrowWindow, type PaneInput } from "./pane-layout";

const base: PaneInput = { windowWidth: 1180, left: 320, right: 435, showLeft: true, showRight: true, centerShare: 0 };
const at = (windowWidth: number, extra: Partial<PaneInput> = {}) => fitPanes({ ...base, windowWidth, ...extra });

describe("fitPanes", () => {
  it("na janela padrão o editor fica com pelo menos metade do espaço", () => {
    const w = at(1180);
    expect(w.center).toBeGreaterThanOrEqual(560);
    expect(w.left).toBeGreaterThanOrEqual(230);
    expect(w.right).toBeGreaterThanOrEqual(310);
  });

  it("em tela grande mantém as larguras preferidas", () => {
    expect(at(1920)).toMatchObject({ left: 320, right: 435 });
  });

  it("a soma dos painéis cabe em qualquer janela a partir da mínima", () => {
    for (let width = 760; width <= 2560; width += 20) {
      for (const [showLeft, showRight] of [[true, true], [true, false], [false, true], [false, false]]) {
        const w = at(width, { showLeft, showRight });
        const separators = (showLeft && !isNarrowWindow(width) ? 1 : 0) + (showRight ? 1 : 0);
        expect(w.left + w.center + w.right + 24 + separators * 22).toBe(width);
        expect(w.center).toBeGreaterThanOrEqual(420);
      }
    }
  });

  it("com os três painéis na linha o editor nunca fica abaixo do confortável", () => {
    for (let width = NARROW_WINDOW_PX; width <= 2560; width++) {
      expect(at(width).center).toBeGreaterThanOrEqual(560);
    }
  });

  it("em janela estreita a lateral não ocupa a linha", () => {
    expect(at(760).left).toBe(0);
    expect(at(760).right).toBeGreaterThanOrEqual(260);
  });
});

describe("dragPane", () => {
  it("responde já no primeiro pixel, mesmo com a largura reduzida para caber", () => {
    const before = fitPanes(base);
    const after = fitPanes({ ...base, ...dragPane(base, "right", 10) });
    expect(after.right).toBe(before.right + 10);
    expect(after.left).toBe(before.left);
  });

  it("deixa alargar o chat além do automático sem sumir com o editor", () => {
    const wide = { ...base, ...dragPane(base, "right", 2000) };
    expect(fitPanes(wide).right).toBeGreaterThan(fitPanes(base).right + 100);
    expect(fitPanes(wide).center).toBeGreaterThanOrEqual(319);
  });

  it("respeita os mínimos ao encolher", () => {
    expect(fitPanes({ ...base, ...dragPane(base, "left", -2000) }).left).toBe(230);
    expect(fitPanes({ ...base, ...dragPane(base, "right", -2000) }).right).toBe(310);
  });

  it("não perde a preferência da lateral escondida", () => {
    expect(dragPane({ ...base, showLeft: false }, "right", 20).left).toBe(320);
  });
});
