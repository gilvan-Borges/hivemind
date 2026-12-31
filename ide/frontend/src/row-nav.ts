// Navegação por teclado em listas desenhadas com <div>: uma linha por lista
// entra na ordem do Tab e as setas andam entre as outras. A marcação é
// declarativa, para sobreviver às re-renderizações por innerHTML:
//   lista:  id, data-row-list="y" (setas ↑ ↓) ou "x" (setas ← →)
//   linha:  rowAttrs(chave)
//   botões: data-row-rename (F2) e data-row-delete (Delete), dentro da linha
import { escapeHtml } from "./utils";

export interface NavRow {
  /** Profundidade na árvore; 1 = raiz. */
  level: number;
  /** null = não é uma pasta. */
  expanded: boolean | null;
}

export type NavMove = { focus: number } | { toggle: number } | null;

/** O que uma tecla faz a partir da linha `at`; null = a lista não usa essa tecla. */
export function moveInRows(rows: NavRow[], at: number, key: string, axis: "x" | "y"): NavMove {
  const last = rows.length - 1;
  const row = rows[at];
  if (!row) return null;
  if (key === "Home") return { focus: 0 };
  if (key === "End") return { focus: last };
  if (key === (axis === "y" ? "ArrowDown" : "ArrowRight")) return { focus: Math.min(last, at + 1) };
  if (key === (axis === "y" ? "ArrowUp" : "ArrowLeft")) return { focus: Math.max(0, at - 1) };
  if (axis === "x") return null;
  if (key === "ArrowRight" && row.expanded !== null) {
    if (!row.expanded) return { toggle: at };
    return rows[at + 1]?.level > row.level ? { focus: at + 1 } : null;
  }
  if (key === "ArrowLeft") {
    if (row.expanded) return { toggle: at };
    for (let i = at - 1; i >= 0; i--) if (rows[i].level < row.level) return { focus: i };
  }
  return null;
}

export function rowAttrs(key: string): string {
  return `data-row="${escapeHtml(key)}" tabindex="-1"`;
}

function rowsOf(list: Element): HTMLElement[] {
  return [...list.querySelectorAll<HTMLElement>("[data-row]")];
}

function setStop(rows: HTMLElement[], stop: HTMLElement | undefined): void {
  for (const row of rows) {
    const next = row === stop ? 0 : -1;
    if (row.tabIndex !== next) row.tabIndex = next;
  }
}

/** Chame depois de desenhar uma lista: garante uma linha alcançável pelo Tab. */
export function syncRowStops(): void {
  for (const list of document.querySelectorAll("[data-row-list]")) {
    const rows = rowsOf(list);
    if (rows.some((r) => r.tabIndex === 0)) continue;
    setStop(rows, rows.find((r) => r.classList.contains("active")) ?? rows[0]);
  }
}

/**
 * Redesenha preservando o foco da linha. Se a linha sumiu, o foco vai para a
 * que o Tab alcança; se outro elemento tomou o foco no caminho, nada muda.
 */
export function keepRowFocus(render: () => void): void {
  const row = (document.activeElement as HTMLElement | null)?.closest?.<HTMLElement>("[data-row]");
  const listId = row?.closest("[data-row-list]")?.id;
  render();
  syncRowStops();
  if (!row || !listId || row.isConnected) return;
  const active = document.activeElement;
  if (active && active !== document.body) return;
  const list = document.getElementById(listId);
  if (!list) return;
  const rows = rowsOf(list);
  const next = rows.find((r) => r.dataset.row === row.dataset.row) ?? rows.find((r) => r.tabIndex === 0);
  if (!next) return;
  setStop(rows, next);
  next.focus({ preventScroll: true });
}

export function setupRowNav(): void {
  // Clicar numa linha também muda por onde o Tab entra na lista.
  document.addEventListener("focusin", (e) => {
    const row = (e.target as HTMLElement).closest?.<HTMLElement>("[data-row]");
    const list = row?.closest("[data-row-list]");
    if (row && list) setStop(rowsOf(list), row);
  });
  document.addEventListener("keydown", (e) => {
    const row = e.target as HTMLElement;
    if (e.defaultPrevented || e.ctrlKey || e.altKey || e.metaKey || e.shiftKey || !row.matches?.("[data-row]")) return;
    const list = row.closest<HTMLElement>("[data-row-list]");
    if (!list) return;
    if (e.key === "Enter" || e.key === " ") {
      e.preventDefault();
      row.click();
      return;
    }
    const action = e.key === "F2" ? "[data-row-rename]" : e.key === "Delete" ? "[data-row-delete]" : "";
    if (action) {
      const btn = row.querySelector<HTMLElement>(action);
      if (!btn) return;
      e.preventDefault();
      btn.click();
      return;
    }
    const rows = rowsOf(list);
    const move = moveInRows(
      rows.map((r) => ({
        level: Number(r.getAttribute("aria-level") || 1),
        expanded: r.hasAttribute("aria-expanded") ? r.getAttribute("aria-expanded") === "true" : null,
      })),
      rows.indexOf(row),
      e.key,
      list.dataset.rowList === "x" ? "x" : "y",
    );
    if (!move) return;
    e.preventDefault();
    if ("toggle" in move) rows[move.toggle].click();
    else rows[move.focus].focus();
  });
}
