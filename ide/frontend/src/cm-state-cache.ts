// Cache de EditorState por aba do editor (lógica pura, sem DOM).
// A chave combina o projeto com o relPath: dois projetos abertos com o mesmo
// caminho relativo (ex.: o mesmo repo em dois worktrees) nunca dividem estado.
// O estado VIVO da view é gravado de volta ao trocar de aba, então histórico de
// undo, cursor e scroll sobrevivem à troca.
import type { EditorState, StateEffect } from "@codemirror/state";

const KEY_SEP = "\u0000";

/** Chave de cache de uma aba de arquivo: identidade do projeto + caminho relativo. */
export function editorTabKey(projectId: string, relPath: string): string {
  return `${projectId}${KEY_SEP}${relPath}`;
}

/** O CodeMirror guarda o doc com "\n"; normaliza CRLF/CR para comparar com o conteúdo do disco. */
export function normalizeDocText(text: string): string {
  return text.includes("\r") ? text.replace(/\r\n?/g, "\n") : text;
}

export type LineEnding = "\n" | "\r\n";

/** Fim de linha predominante do arquivo (empate ou sem quebra de linha = "\n"). */
export function detectLineEnding(text: string): LineEnding {
  let crlf = 0;
  let lf = 0;
  for (let i = text.indexOf("\n"); i !== -1; i = text.indexOf("\n", i + 1)) {
    if (i > 0 && text.charCodeAt(i - 1) === 13) crlf++;
    else lf++;
  }
  return crlf > lf ? "\r\n" : "\n";
}

/**
 * Devolve ao texto do CodeMirror (sempre "\n") o fim de linha do arquivo. Sem
 * isso, editar uma linha de um arquivo CRLF regravava todas as outras.
 */
export function withLineEnding(text: string, eol: LineEnding): string {
  return eol === "\r\n" ? normalizeDocText(text).replace(/\n/g, "\r\n") : text;
}

/**
 * Aplica às edições de uma aba o fim de linha que o arquivo tem agora. O
 * conteúdo da aba pode ser trocado por fora sem que o CodeMirror perceba: uma
 * mudança só de LF para CRLF não altera o doc normalizado. A detecção percorre o
 * texto todo, então só se repete quando o conteúdo não é o da última edição.
 */
export function createLineEndingKeeper(content: string): (current: string, edited: string) => string {
  let seen = content;
  let eol = detectLineEnding(content);
  return (current, edited) => {
    if (current !== seen) eol = detectLineEnding(current);
    seen = withLineEnding(edited, eol);
    return seen;
  };
}

/** Menor troca (prefixo/sufixo comuns preservados) que leva oldText a newText. */
export function minimalTextChange(oldText: string, newText: string): { from: number; to: number; insert: string } | null {
  if (oldText === newText) return null;
  const max = Math.min(oldText.length, newText.length);
  let prefix = 0;
  while (prefix < max && oldText.charCodeAt(prefix) === newText.charCodeAt(prefix)) prefix++;
  let suffix = 0;
  while (
    suffix < max - prefix &&
    oldText.charCodeAt(oldText.length - 1 - suffix) === newText.charCodeAt(newText.length - 1 - suffix)
  ) {
    suffix++;
  }
  return { from: prefix, to: oldText.length - suffix, insert: newText.slice(prefix, newText.length - suffix) };
}

export interface CachedEditorEntry {
  state: EditorState;
  /** Efeito de scrollSnapshot() válido para o doc de state (ou null = topo). */
  scroll: StateEffect<unknown> | null;
}

export interface ResolvedEditorState extends CachedEditorEntry {
  /** true quando o estado veio do cache (undo/cursor preservados). */
  reused: boolean;
}

export class EditorStateCache {
  private entries = new Map<string, CachedEditorEntry>();
  private mounted: string | null = null;

  /** Chave da aba atualmente montada na view (null = nenhuma). */
  mountedKey(): string | null {
    return this.mounted;
  }

  isMounted(key: string): boolean {
    return this.mounted !== null && this.mounted === key;
  }

  get(key: string): CachedEditorEntry | undefined {
    return this.entries.get(key);
  }

  size(): number {
    return this.entries.size;
  }

  /**
   * Grava o estado vivo da aba montada. Chamar antes de montar outra aba ou
   * desmontar a view; sem aba montada (ou aba já esquecida) é no-op.
   */
  saveMounted(live: EditorState, scroll: StateEffect<unknown> | null): void {
    if (this.mounted === null) return;
    this.entries.set(this.mounted, { state: live, scroll });
  }

  /**
   * Decide qual estado montar para key: reutiliza o cache quando o doc ainda
   * bate com content (conteúdo da aba); senão cria um novo via create().
   * Marca key como a aba montada.
   */
  resolve(key: string, content: string, create: () => EditorState): ResolvedEditorState {
    const cached = this.entries.get(key);
    this.mounted = key;
    if (cached) {
      const wanted = normalizeDocText(content);
      if (cached.state.doc.length === wanted.length && cached.state.doc.toString() === wanted) {
        return { state: cached.state, scroll: cached.scroll, reused: true };
      }
    }
    const fresh: CachedEditorEntry = { state: create(), scroll: null };
    this.entries.set(key, fresh);
    return { state: fresh.state, scroll: null, reused: false };
  }

  /** A view foi desmontada: nenhuma aba está montada. */
  release(): void {
    this.mounted = null;
  }

  /** Esquece o estado de uma aba fechada. */
  forget(key: string): void {
    this.entries.delete(key);
    if (this.mounted === key) this.mounted = null;
  }

  /** Esquece todas as abas de um projeto (aba de projeto fechada). */
  forgetProject(projectId: string): void {
    const prefix = `${projectId}${KEY_SEP}`;
    for (const key of [...this.entries.keys()]) {
      if (key.startsWith(prefix)) this.forget(key);
    }
    if (this.mounted !== null && this.mounted.startsWith(prefix)) this.mounted = null;
  }
}
