// Largura dos painéis: o editor tem prioridade e os lados cedem na proporção da
// folga de cada um. Funções puras; quem mexe no DOM é o shell.

/**
 * Abaixo disso a barra lateral abre por cima do editor, em vez de dividir a linha.
 * É onde os três painéis deixam de caber com o editor em CENTER_COMFORT.
 */
export const NARROW_WINDOW_PX = 1168;

const WORKBENCH_PADDING = 24;
/** Divisória (6 px) e o respiro de cada lado dela (8 px). */
const SEPARATOR = 22;
const LEFT_MIN = 230;
const RIGHT_MIN = 310;
const RIGHT_MIN_NARROW = 260;
const LEFT_MAX = 560;
const RIGHT_MAX = 680;
const CENTER_COMFORT = 560;
const CENTER_FLOOR = 320;

export interface PaneInput {
  windowWidth: number;
  /** Larguras preferidas. */
  left: number;
  right: number;
  showLeft: boolean;
  showRight: boolean;
  /** Fatia do editor escolhida ao arrastar uma divisória; 0 = automática. */
  centerShare: number;
}

export interface PaneWidths {
  left: number;
  right: number;
  center: number;
}

export function isNarrowWindow(windowWidth: number): boolean {
  return windowWidth < NARROW_WINDOW_PX;
}

function layoutOf(p: PaneInput) {
  const narrow = isNarrowWindow(p.windowWidth);
  const showLeft = p.showLeft && !narrow;
  const separators = (showLeft ? 1 : 0) + (p.showRight ? 1 : 0);
  return {
    narrow,
    showLeft,
    rightMin: narrow ? RIGHT_MIN_NARROW : RIGHT_MIN,
    room: Math.max(0, p.windowWidth - WORKBENCH_PADDING - separators * SEPARATOR),
  };
}

export function fitPanes(p: PaneInput): PaneWidths {
  const { narrow, showLeft, rightMin, room } = layoutOf(p);
  const automatic = narrow ? room * 0.6 : Math.max(CENTER_COMFORT, room / 2);
  // Quem alargou um painel de propósito fica com ele; o editor só não some.
  const wanted = p.centerShare > 0
    ? Math.min(automatic, Math.max(CENTER_FLOOR, Math.floor(room * p.centerShare)))
    : automatic;

  const left = showLeft ? p.left : 0;
  const right = p.showRight ? p.right : 0;
  const leftSlack = Math.max(0, left - (showLeft ? LEFT_MIN : 0));
  const rightSlack = Math.max(0, right - (p.showRight ? rightMin : 0));
  const slack = leftSlack + rightSlack;
  const cut = Math.min(slack, Math.max(0, left + right - (room - wanted)));
  const ratio = slack > 0 ? cut / slack : 0;
  const fitted = {
    left: Math.round(left - leftSlack * ratio),
    right: Math.round(right - rightSlack * ratio),
  };
  return { ...fitted, center: room - fitted.left - fitted.right };
}

/** Arraste de uma divisória: parte da largura que está na tela, não da preferida. */
export function dragPane(p: PaneInput, side: "left" | "right", delta: number): Pick<PaneInput, "left" | "right" | "centerShare"> {
  const { rightMin, room } = layoutOf(p);
  const now = fitPanes(p);
  const [min, max] = side === "left" ? [LEFT_MIN, LEFT_MAX] : [rightMin, RIGHT_MAX];
  const limit = Math.min(max, now[side] + Math.max(0, now.center - CENTER_FLOOR));
  const next = { ...now, [side]: Math.max(min, Math.min(limit, now[side] + delta)) };
  const center = room - next.left - next.right;
  return {
    // Um painel escondido mantém a preferência que tinha.
    left: next.left || p.left,
    right: next.right || p.right,
    centerShare: room > 0 ? center / room : 0,
  };
}
