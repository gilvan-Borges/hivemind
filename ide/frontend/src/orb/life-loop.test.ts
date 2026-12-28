import { describe, expect, it, vi } from "vitest";
import { createIdleLoop, easeToward } from "./life-loop";

// requestAnimationFrame falso: os frames só rodam quando o teste manda.
function fakeRaf() {
  let nextId = 1;
  const queue = new Map<number, () => void>();
  return {
    raf: (cb: () => void) => { const id = nextId++; queue.set(id, cb); return id; },
    caf: (id: number) => { queue.delete(id); },
    pending: () => queue.size,
    runFrame: () => {
      const batch = [...queue.entries()];
      queue.clear();
      for (const [, cb] of batch) cb();
    },
  };
}

describe("createIdleLoop", () => {
  it("para de agendar frames quando o passo converge e volta com wake()", () => {
    const clock = fakeRaf();
    let value = 0;
    let target = 4.2;
    const step = vi.fn(() => {
      value = easeToward(value, target, 0.14);
      return value !== target;
    });
    const loop = createIdleLoop(step, clock.raf, clock.caf);

    loop.wake();
    let frames = 0;
    while (clock.pending() > 0 && frames < 1000) { clock.runFrame(); frames++; }
    expect(value).toBe(4.2);
    expect(frames).toBeLessThan(120);
    expect(loop.isRunning()).toBe(false);

    // Parado: 600 "frames" de tela não executam nenhum passo.
    const callsAtRest = step.mock.calls.length;
    for (let i = 0; i < 600; i++) clock.runFrame();
    expect(step).toHaveBeenCalledTimes(callsAtRest);

    // O ponteiro mexeu: novo alvo + wake() religa o loop até convergir de novo.
    target = -1;
    loop.wake();
    expect(loop.isRunning()).toBe(true);
    while (clock.pending() > 0) clock.runFrame();
    expect(value).toBe(-1);
    expect(step.mock.calls.length).toBeGreaterThan(callsAtRest);
  });

  it("wake() repetido não empilha frames", () => {
    const clock = fakeRaf();
    const loop = createIdleLoop(() => false, clock.raf, clock.caf);
    loop.wake();
    loop.wake();
    loop.wake();
    expect(clock.pending()).toBe(1);
  });

  it("stop() cancela o frame pendente e ignora wake() depois", () => {
    const clock = fakeRaf();
    const step = vi.fn(() => true);
    const loop = createIdleLoop(step, clock.raf, clock.caf);
    loop.wake();
    loop.stop();
    expect(clock.pending()).toBe(0);
    loop.wake();
    expect(clock.pending()).toBe(0);
    expect(step).not.toHaveBeenCalled();
  });

  it("wake() chamado de dentro do passo não agenda dois frames", () => {
    const clock = fakeRaf();
    let runs = 0;
    const loop = createIdleLoop(() => { runs++; loop.wake(); return runs < 3; }, clock.raf, clock.caf);
    loop.wake();
    clock.runFrame();
    expect(clock.pending()).toBe(1);
  });
});

describe("easeToward", () => {
  it("segue o mesmo easing até encostar no alvo", () => {
    expect(easeToward(0, 10, 0.1)).toBeCloseTo(1);
    expect(easeToward(1, 10, 0.1)).toBeCloseTo(1.9);
  });

  it("encaixa exatamente no alvo dentro da tolerância", () => {
    expect(easeToward(4.199, 4.2, 0.14)).toBe(4.2);
    expect(easeToward(0, 0, 0.14)).toBe(0);
  });
});
