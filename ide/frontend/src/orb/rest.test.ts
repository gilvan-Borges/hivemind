import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { attachRest } from "./rest";

function fakeMascot(state: string) {
  const classes = new Set<string>();
  const el = {
    getAttribute: () => state,
    classList: { add: (c: string) => classes.add(c), remove: (c: string) => classes.delete(c) },
  } as unknown as HTMLElement;
  return { el, resting: () => classes.has("is-resting") };
}

function fakeWindow() {
  const target = new EventTarget();
  return { events: target as unknown as Window, fire: (name: string) => target.dispatchEvent(new Event(name)) };
}

describe("repouso do mascote", () => {
  beforeEach(() => void vi.useFakeTimers());
  afterEach(() => void vi.useRealTimers());

  it("para depois do tempo sem interação e volta com o mouse", () => {
    const m = fakeMascot("idle");
    const w = fakeWindow();
    attachRest(m.el, w.events, 1000);
    vi.advanceTimersByTime(900);
    w.fire("mousemove");
    vi.advanceTimersByTime(900);
    expect(m.resting()).toBe(false);
    vi.advanceTimersByTime(200);
    expect(m.resting()).toBe(true);
    w.fire("mousemove");
    expect(m.resting()).toBe(false);
    vi.advanceTimersByTime(1000);
    expect(m.resting()).toBe(true);
  });

  it("nunca para em estados que avisam algo", () => {
    for (const state of ["working", "notify", "error"]) {
      const m = fakeMascot(state);
      attachRest(m.el, fakeWindow().events, 1000);
      vi.advanceTimersByTime(60_000);
      expect(m.resting(), state).toBe(false);
    }
  });

  it("não deixa timer nem ouvinte depois de destruído", () => {
    const m = fakeMascot("idle");
    const w = fakeWindow();
    const rest = attachRest(m.el, w.events, 1000);
    rest.destroy();
    w.fire("mousemove");
    expect(vi.getTimerCount()).toBe(0);
    expect(m.resting()).toBe(false);
  });
});
