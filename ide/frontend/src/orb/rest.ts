import type { MascotLifeController } from "./view";

/** Tempo sem interação até o mascote parar de se mexer. */
export const REST_AFTER_MS = 20_000;

/** Estados em que a animação é só enfeite. Os demais avisam algo e não param. */
const CALM_STATES = new Set(["idle", "sleep", "standby"]);

type RestTarget = Pick<HTMLElement, "getAttribute" | "classList">;
type RestEvents = Pick<Window, "addEventListener" | "removeEventListener">;

export interface RestController {
  /** Volta a animar e reinicia a contagem. */
  wake(): void;
  destroy(): void;
}

/**
 * Pausa as animações do mascote (classe `is-resting`) depois de um tempo sem
 * interação. A janela flutuante fica sempre visível, então uma animação
 * infinita redesenha o SVG o dia inteiro mesmo sem ninguém usando a IDE.
 */
export function attachRest(el: RestTarget, events: RestEvents = window, delayMs = REST_AFTER_MS): RestController {
  let timer: ReturnType<typeof setTimeout> | undefined;
  const wake = () => {
    if (timer !== undefined) clearTimeout(timer);
    el.classList.remove("is-resting");
    timer = setTimeout(() => {
      timer = undefined;
      if (CALM_STATES.has(el.getAttribute("data-state") || "")) el.classList.add("is-resting");
    }, delayMs);
  };
  const wakeOn = ["mousemove", "pointerdown", "keydown"] as const;
  for (const name of wakeOn) events.addEventListener(name, wake);
  wake();
  return {
    wake,
    destroy() {
      if (timer !== undefined) clearTimeout(timer);
      for (const name of wakeOn) events.removeEventListener(name, wake);
    },
  };
}

/** Junta o repouso a um mascote: um gesto disparado pelo app também o acorda. */
export function withRest(el: HTMLElement, life: MascotLifeController): MascotLifeController {
  const rest = attachRest(el);
  return {
    tapNow() {
      rest.wake();
      life.tapNow();
    },
    celebrateNow() {
      rest.wake();
      life.celebrateNow();
    },
    destroy() {
      rest.destroy();
      life.destroy();
    },
  };
}
