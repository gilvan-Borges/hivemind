// Cola CodeMirror 6 para o editor de arquivos da IDE.
// O editor.ts monta/desmonta; este módulo é o "dumb component": um EditorView
// persistente por aba, com estado (doc + cursor + scroll + undo) em cache por
// projeto + relPath (ver cm-state-cache.ts).
// Fase 3 do ROADMAP: Ghost Text inline (Tab / Ctrl+→ / Esc), Ctrl+K range apply
// e decorações de revisão hunk-a-hunk diretamente no buffer editável.
import { Annotation, Compartment, EditorSelection, EditorState, Prec, StateEffect, StateField, type Extension } from "@codemirror/state";
import { Decoration, type DecorationSet, EditorView, WidgetType, crosshairCursor, drawSelection, dropCursor, highlightActiveLine, highlightActiveLineGutter, highlightSpecialChars, hoverTooltip, keymap, lineNumbers, rectangularSelection, scrollPastEnd, type Tooltip } from "@codemirror/view";
import { defaultKeymap, history, historyKeymap, indentWithTab } from "@codemirror/commands";
import { HighlightStyle, bracketMatching, defaultHighlightStyle, foldGutter, foldKeymap, indentOnInput, indentUnit, syntaxHighlighting } from "@codemirror/language";
import { tags as highlightTags } from "@lezer/highlight";
import { lintGutter, setDiagnostics, type Diagnostic } from "@codemirror/lint";
import { highlightSelectionMatches, searchKeymap } from "@codemirror/search";
import { EditorStateCache, minimalTextChange, normalizeDocText } from "./cm-state-cache";

export { detectLineEnding, editorTabKey, withLineEnding } from "./cm-state-cache";

// Tema visual Havrus Obsidian & Brand Gold para o CodeMirror 6 (substitui o oneDark azulado).
const hivemindHighlightStyle = syntaxHighlighting(HighlightStyle.define([
  { tag: [highlightTags.keyword, highlightTags.modifier, highlightTags.operatorKeyword], color: "#E8C881", fontWeight: "500" },
  { tag: [highlightTags.controlKeyword, highlightTags.moduleKeyword], color: "#E8C881" },
  { tag: [highlightTags.string, highlightTags.special(highlightTags.string), highlightTags.inserted], color: "#6EE7B7" },
  { tag: [highlightTags.number, highlightTags.bool, highlightTags.null, highlightTags.atom], color: "#F5B971" },
  { tag: [highlightTags.function(highlightTags.variableName), highlightTags.function(highlightTags.propertyName), highlightTags.macroName], color: "#7DD3FC" },
  { tag: [highlightTags.typeName, highlightTags.className, highlightTags.namespace, highlightTags.self], color: "#C4B5FD" },
  { tag: [highlightTags.definition(highlightTags.variableName), highlightTags.definition(highlightTags.propertyName)], color: "#F4F4F5" },
  { tag: [highlightTags.propertyName, highlightTags.attributeName], color: "#BAE6FD" },
  { tag: [highlightTags.variableName], color: "#E4E4E7" },
  { tag: [highlightTags.comment, highlightTags.lineComment, highlightTags.blockComment, highlightTags.docComment], color: "#6F6E68", fontStyle: "italic" },
  { tag: [highlightTags.operator, highlightTags.punctuation, highlightTags.separator, highlightTags.bracket], color: "#8E8E93" },
  { tag: [highlightTags.tagName], color: "#E8C881" },
  { tag: [highlightTags.meta, highlightTags.annotation], color: "#C6A15B" },
  { tag: [highlightTags.heading], color: "#E8C881", fontWeight: "700" },
  { tag: [highlightTags.link], color: "#7DD3FC", textDecoration: "underline" },
  { tag: [highlightTags.invalid, highlightTags.deleted], color: "#E58C98" },
]));

const hivemindTheme = EditorView.theme(
  {
    "&": {
      height: "100%",
      backgroundColor: "#09090B",
      color: "#E4E4E7",
      fontSize: "13px",
    },
    ".cm-scroller": {
      fontFamily: "var(--mono)",
      lineHeight: "1.6",
      overflow: "auto",
      paddingTop: "8px",
      fontVariantLigatures: "contextual",
    },
    ".cm-content": {
      caretColor: "#E8C881",
      paddingBottom: "48px",
    },
    ".cm-line": {
      padding: "0 16px 0 10px",
    },
    ".cm-gutters": {
      backgroundColor: "#09090B",
      color: "#5A5954",
      borderRight: "1px solid rgba(255, 255, 255, 0.05)",
      paddingLeft: "6px",
      paddingRight: "8px",
    },
    ".cm-lineNumbers .cm-gutterElement": {
      minWidth: "34px",
      fontSize: "11.5px",
    },
    ".cm-activeLine": {
      backgroundColor: "rgba(255, 255, 255, 0.03)",
    },
    ".cm-activeLineGutter": {
      backgroundColor: "rgba(198, 161, 91, 0.08)",
      color: "#E8C881",
    },
    ".cm-foldGutter span": {
      color: "#6F6E68",
    },
    "&.cm-focused": { outline: "none" },
    "&.cm-focused .cm-selectionBackground, .cm-selectionBackground, .cm-content ::selection": {
      backgroundColor: "rgba(198, 161, 91, 0.24)",
    },
    ".cm-cursor, .cm-dropCursor": {
      borderLeftColor: "#E8C881",
      borderLeftWidth: "2px",
    },
    ".cm-selectionMatch": {
      backgroundColor: "rgba(198, 161, 91, 0.14)",
      outline: "1px solid rgba(232, 200, 129, 0.25)",
      borderRadius: "2px",
    },
    "&.cm-focused .cm-matchingBracket": {
      backgroundColor: "rgba(232, 200, 129, 0.18)",
      outline: "1px solid rgba(232, 200, 129, 0.45)",
      color: "#FFFFFF",
    },
    ".cm-panels": {
      backgroundColor: "#111111",
      color: "#E5E5E5",
      borderTop: "1px solid #262626",
    },
    ".cm-tooltip": {
      backgroundColor: "#171717",
      border: "1px solid #2A2A2A",
      borderRadius: "8px",
      boxShadow: "0 10px 28px rgba(0, 0, 0, 0.55)",
    },
  },
  { dark: true }
);

// ========================
// Fase 3: Ghost Text (FIM)
// ========================

export interface GhostTextState {
  pos: number;
  text: string;
}

export const setGhostTextEffect = StateEffect.define<GhostTextState | null>();

class GhostTextWidget extends WidgetType {
  constructor(readonly text: string) {
    super();
  }
  eq(other: GhostTextWidget): boolean {
    return this.text === other.text;
  }
  toDOM(): HTMLElement {
    const span = document.createElement("span");
    span.className = "cm-ghost-text";
    span.textContent = this.text;
    span.setAttribute("aria-hidden", "true");
    return span;
  }
  ignoreEvent(): boolean {
    return true;
  }
}

export const ghostTextField = StateField.define<GhostTextState | null>({
  create: () => null,
  update(value, tr) {
    for (const eff of tr.effects) {
      if (eff.is(setGhostTextEffect)) {
        const next = eff.value;
        if (!next || !next.text) return null;
        return { pos: Math.max(0, Math.min(next.pos, tr.state.doc.length)), text: next.text };
      }
    }
    if (!value) return null;
    if (tr.docChanged) {
      // Se o usuário digitou exatamente o prefixo do ghost text na mesma posição,
      // aparar o prefixo mantém a sugestão fluida sem piscar.
      let matchedText = "";
      let matched = false;
      let changeCount = 0;
      tr.changes.iterChanges((fromA, toA, _fromB, _toB, inserted) => {
        changeCount++;
        const ins = inserted.toString();
        if (changeCount === 1 && fromA === value.pos && toA === value.pos && ins.length > 0 && value.text.startsWith(ins)) {
          matchedText = value.text.slice(ins.length);
          matched = true;
        }
      });
      if (changeCount === 1 && matched && matchedText.length > 0) {
        return { pos: tr.state.selection.main.head, text: matchedText };
      }
      return null;
    }
    if (tr.selection && tr.state.selection.main.head !== value.pos) {
      return null;
    }
    return value;
  },
  provide: (field) =>
    EditorView.decorations.from(field, (val): DecorationSet => {
      if (!val || !val.text) return Decoration.none;
      return Decoration.set([
        Decoration.widget({
          widget: new GhostTextWidget(val.text),
          side: 1,
        }).range(val.pos),
      ]);
    }),
});

let ghostAcceptCb: ((acceptedText: string) => void) | null = null;

/** Registra callback disparado quando o usuário aceita uma sugestão Ghost Text (Tab / Ctrl+→). */
export function setGhostAcceptCallback(cb: ((acceptedText: string) => void) | null): void {
  ghostAcceptCb = cb;
}

/** Extrai o próximo bloco de 1 palavra (incluindo espaços iniciais) de uma sugestão Ghost Text. */
export function nextGhostWord(text: string): string {
  if (!text) return "";
  const m = text.match(/^(\s*\S+|\s+)/);
  return m ? m[0] : text.slice(0, 1);
}

/** Aceita integralmente o ghost text ativo no EditorView informado. */
export function acceptGhostTextInView(target: EditorView): boolean {
  const ghost = target.state.field(ghostTextField, false);
  if (!ghost || !ghost.text) return false;
  const insert = ghost.text;
  const pos = ghost.pos;
  target.dispatch({
    changes: { from: pos, to: pos, insert },
    selection: { anchor: pos + insert.length },
    effects: setGhostTextEffect.of(null),
    scrollIntoView: true,
  });
  ghostAcceptCb?.(insert);
  return true;
}

/** Aceita apenas a próxima palavra do ghost text ativo (Ctrl+ArrowRight). */
export function acceptGhostTextWordInView(target: EditorView): boolean {
  const ghost = target.state.field(ghostTextField, false);
  if (!ghost || !ghost.text) return false;
  const chunk = nextGhostWord(ghost.text);
  if (!chunk) return false;
  const rest = ghost.text.slice(chunk.length);
  const pos = ghost.pos;
  target.dispatch({
    changes: { from: pos, to: pos, insert: chunk },
    selection: { anchor: pos + chunk.length },
    effects: setGhostTextEffect.of(rest ? { pos: pos + chunk.length, text: rest } : null),
    scrollIntoView: true,
  });
  ghostAcceptCb?.(chunk);
  return true;
}

const ghostTextKeymap = Prec.highest(
  keymap.of([
    {
      key: "Tab",
      run: (target) => acceptGhostTextInView(target),
    },
    {
      key: "Mod-ArrowRight",
      run: (target) => acceptGhostTextWordInView(target),
    },
    {
      key: "Escape",
      run: (target) => {
        const ghost = target.state.field(ghostTextField, false);
        if (!ghost) return false;
        target.dispatch({ effects: setGhostTextEffect.of(null) });
        return true;
      },
    },
  ])
);

// ===========================================
// Fase 3: Revisão Hunk-a-Hunk Inline no CM6
// ===========================================

export interface InlineDiffHunkDecor {
  index: number;
  header: string;
  anchorLine: number; // 1-based line in the current doc where widget sits above
  addedLines: number[]; // 1-based line numbers highlighted as added
  removedLines: string[]; // removed lines rendered above anchorLine (without leading '-')
  addedCount: number;
  removedCount: number;
}

export interface InlineDiffCallbacks {
  onAcceptHunk: (index: number) => void;
  onRejectHunk: (index: number) => void;
}

interface InlineDiffPayload {
  hunks: InlineDiffHunkDecor[];
  callbacks: InlineDiffCallbacks | null;
}

export const setInlineDiffHunksEffect = StateEffect.define<InlineDiffPayload>();

class InlineHunkWidget extends WidgetType {
  constructor(
    readonly hunk: InlineDiffHunkDecor,
    readonly callbacks: InlineDiffCallbacks | null
  ) {
    super();
  }
  eq(other: InlineHunkWidget): boolean {
    return (
      this.hunk.index === other.hunk.index &&
      this.hunk.header === other.hunk.header &&
      this.hunk.addedCount === other.hunk.addedCount &&
      this.hunk.removedCount === other.hunk.removedCount &&
      this.hunk.removedLines.join("\n") === other.hunk.removedLines.join("\n")
    );
  }
  toDOM(): HTMLElement {
    const wrap = document.createElement("div");
    wrap.className = "cm-hunk-widget";

    const bar = document.createElement("div");
    bar.className = "cm-hunk-bar";

    const label = document.createElement("span");
    label.className = "cm-hunk-title";
    label.textContent = `Bloco #${this.hunk.index + 1} · +${this.hunk.addedCount} -${this.hunk.removedCount}`;
    bar.appendChild(label);

    const actions = document.createElement("div");
    actions.className = "cm-hunk-actions";

    const acceptBtn = document.createElement("button");
    acceptBtn.type = "button";
    acceptBtn.className = "cm-hunk-btn accept";
    acceptBtn.textContent = "✓ Aceitar";
    acceptBtn.title = "Aceitar (stage) somente este bloco";
    acceptBtn.addEventListener("mousedown", (e) => e.preventDefault());
    acceptBtn.addEventListener("click", (e) => {
      e.preventDefault();
      e.stopPropagation();
      this.callbacks?.onAcceptHunk(this.hunk.index);
    });

    const rejectBtn = document.createElement("button");
    rejectBtn.type = "button";
    rejectBtn.className = "cm-hunk-btn reject";
    rejectBtn.textContent = "✕ Rejeitar";
    rejectBtn.title = "Reverter somente este bloco";
    rejectBtn.addEventListener("mousedown", (e) => e.preventDefault());
    rejectBtn.addEventListener("click", (e) => {
      e.preventDefault();
      e.stopPropagation();
      this.callbacks?.onRejectHunk(this.hunk.index);
    });

    actions.appendChild(acceptBtn);
    actions.appendChild(rejectBtn);
    bar.appendChild(actions);
    wrap.appendChild(bar);

    if (this.hunk.removedLines.length > 0) {
      const remBox = document.createElement("div");
      remBox.className = "cm-hunk-removed";
      for (const ln of this.hunk.removedLines) {
        const row = document.createElement("div");
        row.className = "cm-hunk-removed-line";
        row.textContent = `- ${ln}`;
        remBox.appendChild(row);
      }
      wrap.appendChild(remBox);
    }

    return wrap;
  }
  ignoreEvent(event: Event): boolean {
    return event.type === "mousedown" || event.type === "click";
  }
}

const addedLineDeco = Decoration.line({ class: "cm-diff-added-line" });

export const inlineDiffField = StateField.define<DecorationSet>({
  create: () => Decoration.none,
  update(decos, tr) {
    for (const eff of tr.effects) {
      if (eff.is(setInlineDiffHunksEffect)) {
        const { hunks, callbacks } = eff.value;
        if (!hunks || hunks.length === 0) return Decoration.none;
        const ranges: Array<ReturnType<Decoration["range"]>> = [];
        const doc = tr.state.doc;
        for (const h of hunks) {
          const clampedAnchor = Math.max(1, Math.min(h.anchorLine, doc.lines));
          const anchorPos = doc.line(clampedAnchor).from;
          ranges.push(
            Decoration.widget({
              widget: new InlineHunkWidget(h, callbacks),
              block: true,
              side: -1,
            }).range(anchorPos)
          );
          for (const ln of h.addedLines) {
            if (ln >= 1 && ln <= doc.lines) {
              ranges.push(addedLineDeco.range(doc.line(ln).from));
            }
          }
        }
        return Decoration.set(ranges, true);
      }
    }
    if (tr.docChanged) {
      return decos.map(tr.changes);
    }
    return decos;
  },
  provide: (field) => EditorView.decorations.from(field),
});

// ========================
// Fase 4: LSP (Diagnostics, Go-to-Definition, Hover)
// ========================

export interface LSPCallbacks {
  onDefinition?: (line: number, col: number) => void;
  onHover?: (line: number, col: number) => Promise<string | null>;
}

let lspCallbacks: LSPCallbacks = {};

export function setLSPCallbacks(cbs: LSPCallbacks): void {
  lspCallbacks = cbs;
}

/** Aplica diagnósticos (gopls / build) diretamente no editor ativo via @codemirror/lint. */
export function setEditorDiagnostics(diags: Diagnostic[]): void {
  if (!view) return;
  view.dispatch(setDiagnostics(view.state, diags));
}

const lspHoverExtension = hoverTooltip(
  async (targetView, pos): Promise<Tooltip | null> => {
    if (!lspCallbacks.onHover) return null;
    const lineObj = targetView.state.doc.lineAt(pos);
    const line = lineObj.number;
    const col = pos - lineObj.from + 1;
    const text = await lspCallbacks.onHover(line, col);
    if (!text) return null;
    return {
      pos,
      above: true,
      create() {
        const dom = document.createElement("div");
        dom.className = "cm-lsp-hover";
        const pre = document.createElement("pre");
        pre.textContent = text;
        dom.appendChild(pre);
        return { dom };
      },
    };
  },
  { hoverTime: 380 }
);

const lspNavigationKeymap = Prec.high(
  keymap.of([
    {
      key: "F12",
      run: (target) => {
        if (!lspCallbacks.onDefinition) return false;
        const pos = target.state.selection.main.head;
        const lineObj = target.state.doc.lineAt(pos);
        lspCallbacks.onDefinition(lineObj.number, pos - lineObj.from + 1);
        return true;
      },
    },
  ])
);

const lspCtrlClickHandler = EditorView.domEventHandlers({
  mousedown(event, target) {
    if (!(event.ctrlKey || event.metaKey) || event.button !== 0 || !lspCallbacks.onDefinition) {
      return false;
    }
    const pos = target.posAtCoords({ x: event.clientX, y: event.clientY });
    if (pos == null) return false;
    const lineObj = target.state.doc.lineAt(pos);
    event.preventDefault();
    lspCallbacks.onDefinition(lineObj.number, pos - lineObj.from + 1);
    return true;
  },
});

// ========================
// Ciclo de Vida do Editor
// ========================

let view: EditorView | null = null;

// Estado por aba (projeto + relPath): preserva doc/cursor/scroll/undo quando a aba é retomada.
const stateCache = new EditorStateCache();

// Callback da aba montada agora. O listener do estado chama este ponteiro em
// vez de capturar a closure da primeira aba: um estado em cache nunca escreve
// na aba errada.
let currentOnDocChange: CmDocChange | null = null;

// Último scroll conhecido da aba montada (capturado com a view ainda no DOM;
// depois que o host é substituído o scrollTop lido já seria 0).
let liveScroll: StateEffect<unknown> | null = null;

// Marca transações que só espelham o disco (watcher/revert): não são edição do
// usuário, então chegam ao callback com external=true (não sujam a aba, mas o
// LSP ainda precisa saber do conteúdo novo).
const externalSyncAnnotation = Annotation.define<boolean>();

export interface CmDocChange {
  (text: string, external: boolean): void;
}

// As gramáticas (≈ 0,5 MB minificado) ficam em um chunk próprio, carregado sob
// demanda na primeira montagem do editor: a IDE abre sem parseá-las e o arquivo
// aparece na hora em texto puro; o realce entra quando o chunk resolve.
type LanguageModule = typeof import("./cm-languages");
let languageModule: LanguageModule | null = null;
let languageModuleLoading: Promise<void> | null = null;

// Sentinela "ainda sem gramática": distingue um estado criado antes do chunk
// chegar de um arquivo que realmente não tem linguagem (que recebe outro []).
const LANGUAGE_PENDING: Extension = [];
const languageCompartment = new Compartment();
// Nome do arquivo da aba montada, para aplicar a gramática quando ela chegar.
let mountedFileName = "";

function languageSlotFor(fileName: string): Extension {
  return languageCompartment.of(languageModule ? languageModule.languageExtensionFor(fileName) : LANGUAGE_PENDING);
}

/** Aplica a gramática à view montada se o estado dela ainda está na sentinela. */
function upgradeMountedLanguage(): void {
  if (!view || !languageModule || !mountedFileName) return;
  if (languageCompartment.get(view.state) !== LANGUAGE_PENDING) return;
  view.dispatch({ effects: languageCompartment.reconfigure(languageModule.languageExtensionFor(mountedFileName)) });
}

function ensureLanguageModule(): void {
  if (languageModule || languageModuleLoading) return;
  languageModuleLoading = import("./cm-languages")
    .then((mod) => {
      languageModule = mod;
      upgradeMountedLanguage();
    })
    .catch(() => {
      // Sem o chunk o editor segue funcional em texto puro; tenta de novo na próxima montagem.
    })
    .finally(() => {
      languageModuleLoading = null;
    });
}

/** Cria o conjunto de extensões base do editor CM6 (exportado também para testes). */
export function createBaseExtensions(onDocChange: CmDocChange, fileName: string): Extension[] {
  return [
    lineNumbers(),
    lintGutter(),
    highlightActiveLineGutter(),
    highlightSpecialChars(),
    history(),
    foldGutter(),
    drawSelection(),
    dropCursor(),
    EditorState.allowMultipleSelections.of(true),
    indentOnInput(),
    indentUnit.of("  "),
    rectangularSelection(),
    crosshairCursor(),
    highlightActiveLine(),
    scrollPastEnd(),
    highlightSelectionMatches(),
    bracketMatching(),
    syntaxHighlighting(defaultHighlightStyle, { fallback: true }),
    ghostTextField,
    ghostTextKeymap,
    inlineDiffField,
    lspHoverExtension,
    lspNavigationKeymap,
    lspCtrlClickHandler,
    keymap.of([
      ...searchKeymap,
      ...foldKeymap,
      ...defaultKeymap,
      ...historyKeymap,
      indentWithTab,
    ]),
    languageSlotFor(fileName),
    hivemindTheme,
    hivemindHighlightStyle,
    EditorView.updateListener.of((v) => {
      if (!v.docChanged) return;
      if (liveScroll && v.view === view) liveScroll = liveScroll.map(v.changes) ?? null;
      const external = v.transactions.every((tr) => !tr.docChanged || tr.annotation(externalSyncAnnotation));
      onDocChange(v.state.doc.toString(), external);
    }),
  ];
}

function dispatchDocChange(text: string, external: boolean): void {
  currentOnDocChange?.(text, external);
}

/**
 * Estado vivo pronto para o cache: sem Ghost Text pendurado e sem os blocos de
 * revisão, que são recalculados a cada montagem (blocos antigos na tela
 * apontariam para um diff que pode já ter mudado).
 */
function stateForCache(live: EditorState): EditorState {
  const effects: StateEffect<unknown>[] = [];
  if (live.field(ghostTextField, false)) effects.push(setGhostTextEffect.of(null));
  if (live.field(inlineDiffField, false)?.size) effects.push(setInlineDiffHunksEffect.of({ hunks: [], callbacks: null }));
  return effects.length > 0 ? live.update({ effects }).state : live;
}

function saveMountedState(): void {
  if (!view || stateCache.mountedKey() === null) return;
  stateCache.saveMounted(stateForCache(view.state), liveScroll);
}

function trackScroll(target: EditorView): void {
  target.scrollDOM.addEventListener(
    "scroll",
    () => {
      if (target !== view || !target.dom.isConnected) return;
      liveScroll = target.scrollSnapshot();
    },
    { passive: true }
  );
}

/**
 * Monta (ou reusa) o editor CodeMirror para a aba atual dentro de host.
 * tabKey vem de editorTabKey(projectId, relPath).
 */
export function mountCodeMirror(host: HTMLElement, tabKey: string, content: string, fileName: string, onDocChange: CmDocChange): EditorView | null {
  if (!host) return null;
  // Antes de trocar: o estado vivo (undo, cursor, scroll) volta para o cache da aba que sai.
  saveMountedState();
  const resolved = stateCache.resolve(tabKey, content, () =>
    EditorState.create({ doc: content, extensions: createBaseExtensions(dispatchDocChange, fileName) })
  );
  currentOnDocChange = onDocChange;
  liveScroll = resolved.scroll;
  mountedFileName = fileName;
  ensureLanguageModule();
  if (view) {
    if (view.dom.parentElement !== host) {
      host.replaceChildren(view.dom);
    }
    view.setState(resolved.state);
  } else {
    view = new EditorView({ state: resolved.state, parent: host });
    trackScroll(view);
  }
  // Estado que ficou em cache desde antes de a gramática carregar.
  upgradeMountedLanguage();
  if (resolved.scroll) {
    view.dispatch({ effects: resolved.scroll });
  }
  return view;
}

/** View ativa (para find/replace, seleção, Ghost Text e Ctrl+K). */
export function activeEditorView(): EditorView | null {
  return view;
}

/** Desmonta o editor (aba não-arquivo ou nenhuma aba ativa). */
export function unmountCodeMirror(): void {
  if (view) {
    saveMountedState();
    view.destroy();
    view = null;
  }
  stateCache.release();
  currentOnDocChange = null;
  liveScroll = null;
  mountedFileName = "";
}

/** Esquece o estado em cache de uma aba fechada. */
export function forgetTabState(tabKey: string): void {
  if (stateCache.isMounted(tabKey)) {
    currentOnDocChange = null;
    liveScroll = null;
  }
  stateCache.forget(tabKey);
}

/** Esquece o estado em cache de todas as abas de um projeto (aba de projeto fechada). */
export function forgetProjectTabStates(projectId: string): void {
  const mounted = stateCache.mountedKey();
  stateCache.forgetProject(projectId);
  if (mounted !== null && stateCache.mountedKey() === null) {
    currentOnDocChange = null;
    liveScroll = null;
  }
}

/**
 * Sincroniza o doc da view quando o arquivo mudou no disco (file watcher ou revert de hunk).
 * Retorna true quando a aba está montada e a view ficou com o conteúdo novo
 * (troca mínima, sem re-render: viewport, cursor e undo preservados).
 */
export function syncCodeMirrorDoc(tabKey: string, content: string): boolean {
  if (view && stateCache.isMounted(tabKey)) {
    const change = minimalTextChange(view.state.doc.toString(), normalizeDocText(content));
    if (change) {
      view.dispatch({ changes: change, annotations: externalSyncAnnotation.of(true) });
    }
    return true;
  }
  // Aba fora da view: se o estado em cache ficou velho, será recriado na próxima montagem.
  const cached = stateCache.get(tabKey);
  if (cached && cached.state.doc.toString() !== normalizeDocText(content)) {
    stateCache.forget(tabKey);
  }
  return false;
}

/** Exibe uma sugestão Ghost Text na posição pos da view ativa. */
export function setGhostText(pos: number, text: string): void {
  if (!view) return;
  view.dispatch({ effects: setGhostTextEffect.of(text ? { pos, text } : null) });
}

/** Remove qualquer sugestão Ghost Text ativa. */
export function clearGhostText(): void {
  if (!view) return;
  if (!view.state.field(ghostTextField, false)) return;
  view.dispatch({ effects: setGhostTextEffect.of(null) });
}

/** Retorna o estado atual do Ghost Text na view ativa. */
export function getGhostText(): GhostTextState | null {
  if (!view) return null;
  return view.state.field(ghostTextField, false) ?? null;
}

/** Aplica decorações de revisão hunk-a-hunk diretamente na view ativa. */
export function setInlineDiffHunks(hunks: InlineDiffHunkDecor[], callbacks: InlineDiffCallbacks | null): void {
  if (!view) return;
  view.dispatch({ effects: setInlineDiffHunksEffect.of({ hunks, callbacks }) });
}

/** Remove as decorações de revisão hunk-a-hunk da view ativa. */
export function clearInlineDiffHunks(): void {
  if (!view) return;
  view.dispatch({ effects: setInlineDiffHunksEffect.of({ hunks: [], callbacks: null }) });
}

/** Substitui [from, to] em uma única transação undoable no CodeMirror 6 (usado pelo Ctrl+K). */
export function replaceEditorRange(from: number, to: number, insert: string): boolean {
  if (!view) return false;
  const docLen = view.state.doc.length;
  const safeFrom = Math.max(0, Math.min(from, docLen));
  const safeTo = Math.max(safeFrom, Math.min(to, docLen));
  view.dispatch({
    changes: { from: safeFrom, to: safeTo, insert },
    selection: EditorSelection.single(safeFrom, safeFrom + insert.length),
    effects: setGhostTextEffect.of(null),
    scrollIntoView: true,
  });
  view.focus();
  return true;
}

export interface EditorCursorContext {
  from: number;
  to: number;
  head: number;
  selectedText: string;
  startLine: number;
  endLine: number;
  prefix: string;
  suffix: string;
  beforeContext: string;
  afterContext: string;
  docLength: number;
}

/** Coleta contexto estruturado ao redor do cursor/seleção para Ghost Text e Ctrl+K. */
export function getCursorContext(): EditorCursorContext | null {
  if (!view) return null;
  const doc = view.state.doc;
  const sel = view.state.selection.main;
  const startLineObj = doc.lineAt(sel.from);
  const endLineObj = doc.lineAt(sel.to);
  const beforeStart = doc.line(Math.max(1, startLineObj.number - 60)).from;
  const afterEnd = doc.line(Math.min(doc.lines, endLineObj.number + 40)).to;

  return {
    from: sel.from,
    to: sel.to,
    head: sel.head,
    selectedText: doc.sliceString(sel.from, sel.to),
    startLine: startLineObj.number,
    endLine: endLineObj.number,
    prefix: doc.sliceString(Math.max(0, sel.head - 4000), sel.head),
    suffix: doc.sliceString(sel.head, Math.min(doc.length, sel.head + 1500)),
    beforeContext: doc.sliceString(beforeStart, sel.from),
    afterContext: doc.sliceString(sel.to, afterEnd),
    docLength: doc.length,
  };
}

/** Seleção atual como {start, end} de offsets absolutos do doc (para Ctrl+L e find). */
export function currentSelection(): { start: number; end: number; text: string } | null {
  if (!view) return null;
  const sel = view.state.selection.main;
  return { start: sel.from, end: sel.to, text: view.state.doc.sliceString(sel.from, sel.to) };
}

/** Seleciona um trecho e rola até ele (find e jump-to-line). */
export function selectRange(start: number, end: number): void {
  if (!view) return;
  view.dispatch({
    selection: EditorSelection.single(start, end),
    scrollIntoView: true,
  });
  view.focus();
}
