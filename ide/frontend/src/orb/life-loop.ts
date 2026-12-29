// Loop de animação dos mascotes do Orb que dorme quando não há o que animar.
// O tick antigo rodava a 60 fps para sempre (getBoundingClientRect + dois
// setAttribute por frame) mesmo com o mascote parado; este só agenda o próximo
// frame enquanto o passo disser que ainda há movimento.

export interface IdleLoop {
  /** Garante um frame agendado (no-op se já houver um ou se o loop foi parado). */
  wake(): void;
  /** Encerra de vez: cancela o frame pendente e ignora wake() futuros. */
  stop(): void;
  /** Há um frame agendado agora? */
  isRunning(): boolean;
}

type RafLike = (cb: () => void) => number;
type CafLike = (id: number) => void;

/**
 * step devolve true enquanto ainda há movimento (agenda outro frame) e false
 * quando os valores convergiram (o loop fica parado até o próximo wake()).
 */
export function createIdleLoop(
  step: () => boolean,
  raf: RafLike = (cb) => requestAnimationFrame(cb),
  caf: CafLike = (id) => cancelAnimationFrame(id),
): IdleLoop {
  let frameId = 0;
  let alive = true;
  const frame = () => {
    frameId = 0;
    if (!alive) return;
    if (step() && alive && !frameId) frameId = raf(frame);
  };
  return {
    wake() {
      if (alive && !frameId) frameId = raf(frame);
    },
    stop() {
      alive = false;
      if (frameId) caf(frameId);
      frameId = 0;
    },
    isRunning: () => frameId !== 0,
  };
}

/**
 * Aproxima cur de target por um fator (easing exponencial) e encaixa
 * exatamente no alvo quando a diferença fica abaixo de eps, para o loop
 * conseguir detectar a convergência.
 */
export function easeToward(cur: number, target: number, factor: number, eps = 0.005): number {
  const next = cur + (target - cur) * factor;
  return Math.abs(target - next) < eps ? target : next;
}
