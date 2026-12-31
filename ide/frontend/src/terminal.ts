import { Terminal } from "@xterm/xterm";
import { FitAddon } from "@xterm/addon-fit";
import "@xterm/xterm/css/xterm.css";
import { icons } from "./icons";
import type { PTYEvent } from "./types";
import { escapeHtml } from "./utils";
import { openFileInEditor } from "./editor";
import { countProblems, getAllProblems, runProblemsCheck } from "./lsp";
import { updateStatusBar } from "./shell";
import { api, normalizePathKey, setStatus, state } from "./state";

interface XtermInstance {
  termKey: string;
  workspace: string;
  sessionId?: string;
  term: Terminal;
  fit: FitAddon;
  container: HTMLDivElement;
  started: boolean;
  starting: boolean;
  pendingWrites: string[];
  laneObserver?: ResizeObserver;
}

const xtermSessions = new Map<string, XtermInstance>();
let resizeObserver: ResizeObserver | null = null;
let activeObservedKey = "";

const TERM_HEIGHT_KEY = "hivemind.terminalHeight";
const DEFAULT_TERM_HEIGHT = 250;
let terminalHeightPx = loadTerminalHeight();
let terminalExpanded = false;
let heightBeforeExpand = DEFAULT_TERM_HEIGHT;

function loadTerminalHeight(): number {
  try {
    const raw = localStorage.getItem(TERM_HEIGHT_KEY);
    const n = raw ? parseInt(raw, 10) : DEFAULT_TERM_HEIGHT;
    return Number.isFinite(n) && n >= 130 && n <= 900 ? n : DEFAULT_TERM_HEIGHT;
  } catch {
    return DEFAULT_TERM_HEIGHT;
  }
}

function saveTerminalHeight(px: number): void {
  terminalHeightPx = Math.round(px);
  try {
    localStorage.setItem(TERM_HEIGHT_KEY, String(terminalHeightPx));
  } catch {
    // ignore storage errors
  }
}

function clampTerminalHeight(desiredPx: number): number {
  const center = document.getElementById("center-area");
  const maxAllowed = center ? Math.max(240, Math.floor(center.clientHeight * 0.82)) : Math.floor(window.innerHeight * 0.78);
  return Math.max(130, Math.min(maxAllowed, Math.round(desiredPx)));
}

function applyTerminalDrawerHeight(drawer: HTMLElement): void {
  const h = clampTerminalHeight(terminalHeightPx);
  drawer.style.height = `${h}px`;
}

function bindTerminalResizer(drawer: HTMLElement): void {
  const handle = document.getElementById("terminal-resizer");
  if (!handle) return;
  handle.addEventListener("mousedown", (e) => {
    e.preventDefault();
    const startY = e.clientY;
    const startH = drawer.getBoundingClientRect().height;
    let rafId = 0;
    handle.classList.add("dragging");
    document.body.style.cursor = "ns-resize";

    const onMove = (ev: MouseEvent) => {
      const next = clampTerminalHeight(startH + (startY - ev.clientY));
      terminalHeightPx = next;
      terminalExpanded = false;
      drawer.style.height = `${next}px`;
      if (!rafId) {
        rafId = requestAnimationFrame(() => {
          rafId = 0;
          fitActiveXterm();
        });
      }
    };

    const onUp = () => {
      handle.classList.remove("dragging");
      document.body.style.cursor = "";
      window.removeEventListener("mousemove", onMove);
      window.removeEventListener("mouseup", onUp);
      if (rafId) cancelAnimationFrame(rafId);
      saveTerminalHeight(terminalHeightPx);
      fitActiveXterm();
    };

    window.addEventListener("mousemove", onMove);
    window.addEventListener("mouseup", onUp);
  });
}

function activeTermKey(): string {
  return normalizePathKey(state.project?.root || "");
}

function getOrCreateXtermSession(workspace: string, customKey?: string, sessionId?: string): XtermInstance {
  const key = normalizePathKey(customKey || workspace);
  const existing = xtermSessions.get(key);
  if (existing) {
    if (sessionId) existing.sessionId = sessionId;
    return existing;
  }

  const container = document.createElement("div");
  container.className = "xterm-host-inner";

  const term = new Terminal({
    cursorBlink: true,
    cursorStyle: "bar",
    fontFamily: "var(--mono), 'Cascadia Code', 'JetBrains Mono', Consolas, monospace",
    fontSize: 12.5,
    lineHeight: 1.35,
    scrollback: 5000,
    allowProposedApi: false,
    theme: {
      background: "#0d0f13",
      foreground: "#d4d8e1",
      cursor: "#4c8dff",
      cursorAccent: "#0d0f13",
      selectionBackground: "rgba(76, 141, 255, 0.30)",
      black: "#181b22",
      red: "#f87171",
      green: "#34d399",
      yellow: "#fbbf24",
      blue: "#60a5fa",
      magenta: "#93c5fd",
      cyan: "#38bdf8",
      white: "#d4d8e1",
      brightBlack: "#5c6475",
      brightRed: "#fca5a5",
      brightGreen: "#6ee7b7",
      brightYellow: "#fcd34d",
      brightBlue: "#93c5fd",
      brightMagenta: "#bfdbfe",
      brightCyan: "#7dd3fc",
      brightWhite: "#f3f5f9",
    },
  });

  const fit = new FitAddon();
  term.loadAddon(fit);
  term.open(container);

  const inst: XtermInstance = {
    termKey: key,
    workspace,
    sessionId,
    term,
    fit,
    container,
    started: false,
    starting: false,
    pendingWrites: [],
  };

  term.onData((data) => {
    const backend = api();
    if (!backend?.WritePTY) return;
    if (!inst.started) {
      inst.pendingWrites.push(data);
      void ensurePTYStarted(inst);
      return;
    }
    void backend.WritePTY(inst.termKey, data).catch(() => {});
  });

  xtermSessions.set(key, inst);
  return inst;
}

async function ensurePTYStarted(inst: XtermInstance): Promise<void> {
  const backend = api();
  if (!backend?.StartPTY || inst.started || inst.starting) return;
  inst.starting = true;
  try {
    try {
      inst.fit.fit();
    } catch {
      // ignore if hidden
    }
    const cols = Math.max(40, inst.term.cols || 100);
    const rows = Math.max(8, inst.term.rows || 18);
    const scrollback =
      inst.sessionId && backend.StartLanePTY
        ? await backend.StartLanePTY(inst.termKey, inst.workspace, inst.sessionId, cols, rows)
        : await backend.StartPTY(inst.termKey, inst.workspace, cols, rows);
    inst.started = true;
    if (scrollback) {
      inst.term.write(scrollback);
    }
    if (inst.pendingWrites.length > 0) {
      const queued = inst.pendingWrites.splice(0);
      for (const chunk of queued) {
        await backend.WritePTY?.(inst.termKey, chunk);
      }
    }
  } catch (err: any) {
    inst.term.writeln(`\r\n\x1b[31m[HiveMind PTY] Falha ao iniciar terminal interativo: ${err?.message || String(err)}\x1b[0m`);
  } finally {
    inst.starting = false;
  }
}

export function handlePTYOutputEvent(ev: PTYEvent): void {
  const key = normalizePathKey(ev?.termId || ev?.workspace || "");
  if (!key) return;
  const inst = xtermSessions.get(key);
  if (!inst) return;
  if (ev.data) {
    inst.term.write(ev.data);
  }
  if (ev.exited) {
    inst.started = false;
    inst.term.writeln(`\r\n\x1b[90m[Shell encerrado (exit ${ev.exitCode ?? 0}) — pressione Enter ou clique em Reiniciar]\x1b[0m`);
  }
}

export function mountLanePTY(hostEl: HTMLElement, laneId: string, workspace: string, sessionId: string): void {
  const key = `lane:${laneId}`;
  const inst = getOrCreateXtermSession(workspace, key, sessionId || laneId);
  hostEl.innerHTML = "";
  hostEl.appendChild(inst.container);

  const fitInst = () => {
    try {
      inst.fit.fit();
      const cols = Math.max(40, inst.term.cols || 100);
      const rows = Math.max(8, inst.term.rows || 18);
      if (inst.started) {
        void api()?.ResizePTY?.(inst.termKey, cols, rows).catch(() => {});
      }
    } catch {
      // ignore hidden/layout race
    }
  };

  if (inst.laneObserver) {
    inst.laneObserver.disconnect();
  }
  inst.laneObserver = new ResizeObserver(() => fitInst());
  inst.laneObserver.observe(hostEl);

  requestAnimationFrame(() => {
    fitInst();
    void ensurePTYStarted(inst).then(() => {
      fitInst();
      inst.term.focus();
    });
  });
}

export function disposeLanePTY(laneId: string): void {
  const key = normalizePathKey(`lane:${laneId}`);
  const inst = xtermSessions.get(key);
  if (!inst) return;
  inst.laneObserver?.disconnect();
  try {
    inst.term.dispose();
  } catch {
    // ignore dispose race
  }
  xtermSessions.delete(key);
  void api()?.ClosePTY?.(key)?.catch(() => {});
}

/**
 * Libera o xterm (scrollback + DOM) do terminal do workspace de uma aba de
 * projeto fechada. O chamador garante que nenhuma outra aba usa o mesmo root.
 */
export function disposeWorkspaceTerminal(root: string): void {
  const key = normalizePathKey(root);
  if (!key) return;
  const inst = xtermSessions.get(key);
  if (!inst) return;
  if (activeObservedKey === key) {
    resizeObserver?.disconnect();
    activeObservedKey = "";
  }
  inst.laneObserver?.disconnect();
  try {
    inst.term.dispose();
  } catch {
    // ignore dispose race
  }
  inst.container.remove();
  xtermSessions.delete(key);
  void api()?.ClosePTY?.(key)?.catch(() => {});
}

export function toggleTerminal(): void {
  if (state.terminal.open && state.bottomTab === "terminal") {
    state.terminal.open = false;
    renderTerminalDrawer();
    return;
  }
  state.terminal.open = true;
  state.bottomTab = "terminal";
  renderTerminalDrawer();
}

export function openProblemsPanel(): void {
  if (state.terminal.open && state.bottomTab === "problems") {
    state.terminal.open = false;
    renderTerminalDrawer();
    return;
  }
  state.terminal.open = true;
  state.bottomTab = "problems";
  renderTerminalDrawer();
}

export async function runTerminalCommand(rawCmd: string): Promise<void> {
  const cmd = rawCmd.trim();
  const backend = api();
  if (!cmd || !backend || !state.project) return;
  state.terminal.open = true;
  state.bottomTab = "terminal";
  renderTerminalDrawer();

  const inst = getOrCreateXtermSession(state.project.root);
  if (backend.StartPTY && backend.WritePTY) {
    await ensurePTYStarted(inst);
    await backend.WritePTY(inst.termKey, `${cmd}\r`);
    inst.term.focus();
    setStatus(`Comando enviado ao terminal: ${cmd}`);
    return;
  }

  // Fallback para modo preview / ambiente sem PTY
  inst.term.writeln(`\x1b[36m$ ${cmd}\x1b[0m`);
  try {
    const res = await backend.RunCommand(state.project.root, cmd);
    inst.term.writeln((res.output || "(sem saída)").replace(/\r?\n/g, "\r\n"));
  } catch (err: any) {
    inst.term.writeln(`\x1b[31m${err?.message || String(err)}\x1b[0m`);
  }
}

function fitActiveXterm(): void {
  const key = activeTermKey();
  const inst = xtermSessions.get(key);
  if (!inst || !state.terminal.open || state.bottomTab !== "terminal") return;
  try {
    inst.fit.fit();
    const cols = Math.max(40, inst.term.cols || 100);
    const rows = Math.max(8, inst.term.rows || 18);
    if (inst.started) {
      void api()?.ResizePTY?.(inst.termKey, cols, rows).catch(() => {});
    }
  } catch {
    // ignore layout race
  }
}

export function renderTerminalDrawer(): void {
  const drawer = document.getElementById("terminal-drawer");
  if (!drawer) return;
  drawer.classList.toggle("hidden", !state.terminal.open);
  if (!state.terminal.open) {
    if (resizeObserver) {
      resizeObserver.disconnect();
      activeObservedKey = "";
    }
    return;
  }

  const hint = state.project?.stack?.testHint || "";
  const counts = countProblems();
  const isTerm = state.bottomTab === "terminal";

  // Detach existing xterm host node before rewriting drawer innerHTML so it survives tab switches!
  const existingXterm = drawer.querySelector(".xterm-host-inner");
  if (existingXterm && existingXterm.parentElement) {
    existingXterm.parentElement.removeChild(existingXterm);
  }

  const probBadgeClass = counts.errors > 0 ? "err" : counts.warnings > 0 ? "warn" : "";
  applyTerminalDrawerHeight(drawer);

  drawer.innerHTML = `
    <div class="terminal-resizer" id="terminal-resizer" title="Arraste para cima ou para baixo para ajustar a altura do terminal"></div>
    <div class="terminal-header">
      <div class="drawer-tabs">
        <button type="button" class="drawer-tab ${isTerm ? "active" : ""}" id="tab-bottom-terminal">
          ${icons.terminal}
          <span>Terminal</span>
        </button>
        <button type="button" class="drawer-tab ${!isTerm ? "active" : ""}" id="tab-bottom-problems">
          <span>Problemas</span>
          <span class="drawer-count-pill ${probBadgeClass}">${counts.total}</span>
        </button>
      </div>
      ${isTerm ? `
        ${hint ? `<button type="button" class="mini success term-hint-btn" id="term-run-hint" title="Executar: ${escapeHtml(hint)}">${icons.play}<span class="term-hint-text">${escapeHtml(hint)}</span></button>` : ""}
        <button type="button" class="mini term-nowrap-btn" id="term-run-status">git status</button>
        <div class="spacer"></div>
        <button type="button" class="mini ghost term-nowrap-btn" id="term-check-problems" title="Executar verificação e preencher o painel Problemas">${icons.check}<span>Verificar</span></button>
        <button type="button" class="mini ghost term-nowrap-btn" id="term-restart" title="Reiniciar shell PowerShell (ConPTY)">${icons.refresh}<span>Reiniciar</span></button>
        <button type="button" class="mini ghost term-nowrap-btn" id="term-clear">Limpar</button>
      ` : `
        <div class="problems-filter-pills">
          <button type="button" class="mini ${state.problemsFilter === "all" ? "primary" : "ghost"}" data-prob-filter="all">Todos (${counts.total})</button>
          <button type="button" class="mini ${state.problemsFilter === "error" ? "primary" : "ghost"}" data-prob-filter="error">Erros (${counts.errors})</button>
          <button type="button" class="mini ${state.problemsFilter === "warning" ? "primary" : "ghost"}" data-prob-filter="warning">Avisos (${counts.warnings})</button>
        </div>
        <div class="spacer"></div>
        <button type="button" class="mini primary term-nowrap-btn" id="btn-run-problems-check" ${state.problemsChecking ? "disabled" : ""}>
          ${state.problemsChecking ? icons.spinner : icons.play}
          <span>${state.problemsChecking ? "Verificando…" : "Verificar Projeto"}</span>
        </button>
        ${state.buildProblems.length > 0 ? `<button type="button" class="mini ghost term-nowrap-btn" id="btn-clear-build-problems">Limpar Build</button>` : ""}
      `}
      <button type="button" class="icon-btn" id="term-toggle-expand" title="${terminalExpanded ? "Restaurar altura do painel" : "Expandir altura do painel"}">${terminalExpanded ? icons.chevronDown : icons.winMax}</button>
      <button type="button" class="icon-btn" id="term-close" title="Fechar Painel Inferior (Ctrl+J)">${icons.closeSmall}</button>
    </div>
    ${isTerm
      ? `<div class="xterm-stage" id="xterm-stage"></div>`
      : renderProblemsBodyHtml()
    }
  `;

  bindTerminalResizer(drawer);

  document.getElementById("tab-bottom-terminal")?.addEventListener("click", () => {
    state.bottomTab = "terminal";
    renderTerminalDrawer();
  });
  document.getElementById("tab-bottom-problems")?.addEventListener("click", () => {
    state.bottomTab = "problems";
    renderTerminalDrawer();
  });
  document.getElementById("term-toggle-expand")?.addEventListener("click", () => {
    const center = document.getElementById("center-area");
    const targetExpanded = center ? Math.floor(center.clientHeight * 0.72) : Math.floor(window.innerHeight * 0.65);
    if (!terminalExpanded) {
      heightBeforeExpand = terminalHeightPx;
      terminalExpanded = true;
      saveTerminalHeight(clampTerminalHeight(targetExpanded));
    } else {
      terminalExpanded = false;
      saveTerminalHeight(clampTerminalHeight(heightBeforeExpand || DEFAULT_TERM_HEIGHT));
    }
    renderTerminalDrawer();
  });
  document.getElementById("term-close")?.addEventListener("click", () => {
    state.terminal.open = false;
    renderTerminalDrawer();
  });

  if (isTerm) {
    const stage = document.getElementById("xterm-stage");
    if (stage && state.project) {
      const inst = getOrCreateXtermSession(state.project.root);
      stage.appendChild(inst.container);

      if (!resizeObserver) {
        resizeObserver = new ResizeObserver(() => fitActiveXterm());
      }
      if (activeObservedKey !== inst.termKey) {
        resizeObserver.disconnect();
        resizeObserver.observe(stage);
        activeObservedKey = inst.termKey;
      }

      requestAnimationFrame(() => {
        fitActiveXterm();
        void ensurePTYStarted(inst).then(() => {
          fitActiveXterm();
          inst.term.focus();
        });
      });

      document.getElementById("term-run-hint")?.addEventListener("click", () => {
        if (hint) void runTerminalCommand(hint);
      });
      document.getElementById("term-run-status")?.addEventListener("click", () => {
        void runTerminalCommand("git status");
      });
      document.getElementById("term-check-problems")?.addEventListener("click", () => {
        void runProblemsCheck();
      });
      document.getElementById("term-clear")?.addEventListener("click", () => {
        inst.term.clear();
        inst.term.focus();
      });
      document.getElementById("term-restart")?.addEventListener("click", async () => {
        const backend = api();
        if (!backend?.RestartPTY || !state.project) return;
        inst.term.reset();
        inst.started = false;
        const cols = Math.max(40, inst.term.cols || 100);
        const rows = Math.max(8, inst.term.rows || 18);
        try {
          await backend.RestartPTY(inst.termKey, inst.workspace, cols, rows);
          inst.started = true;
          inst.term.focus();
          setStatus("Shell ConPTY reiniciado.");
        } catch (err: any) {
          inst.term.writeln(`\x1b[31mErro ao reiniciar shell: ${err?.message || String(err)}\x1b[0m`);
        }
      });
    }
    return;
  }

  // Problems tab bindings
  drawer.querySelectorAll("[data-prob-filter]").forEach((btn) => {
    btn.addEventListener("click", () => {
      state.problemsFilter = ((btn as HTMLElement).dataset.probFilter || "all") as "all" | "error" | "warning";
      renderTerminalDrawer();
    });
  });
  document.getElementById("btn-run-problems-check")?.addEventListener("click", () => {
    void runProblemsCheck();
  });
  document.getElementById("btn-clear-build-problems")?.addEventListener("click", () => {
    state.buildProblems = [];
    updateStatusBar();
    renderTerminalDrawer();
  });
  drawer.querySelectorAll("[data-problem-idx]").forEach((row) => {
    row.addEventListener("click", () => {
      const idx = parseInt((row as HTMLElement).dataset.problemIdx || "-1", 10);
      const list = filteredProblems();
      const p = list[idx];
      if (!p) return;
      const name = p.file.split("/").pop() || p.file;
      void openFileInEditor(p.file, name, p.line, p.col);
    });
  });
}

function filteredProblems() {
  const all = getAllProblems();
  if (state.problemsFilter === "error") return all.filter((p) => p.severity === "error");
  if (state.problemsFilter === "warning") return all.filter((p) => p.severity === "warning");
  return all;
}

function renderProblemsBodyHtml(): string {
  const list = filteredProblems();
  const lspHint = state.lspStatus
    ? state.lspStatus.available
      ? `LSP ${state.lspStatus.server}: ${state.lspStatus.running ? "ativo" : "pronto (abra um arquivo .go)"}`
      : state.lspStatus.error || "gopls indisponível"
    : "";

  if (state.problemsChecking) {
    return `<div class="problems-body"><div class="dim" style="padding:14px">${icons.spinner} Executando verificação do projeto…</div></div>`;
  }
  if (list.length === 0) {
    return `
      <div class="problems-body">
        <div class="problems-empty">
          <span>Nenhum problema detectado${state.problemsLastCmd ? ` (${escapeHtml(state.problemsLastCmd)})` : ""}.</span>
          ${lspHint ? `<span class="dim" style="font-size:var(--fs-note)">${escapeHtml(lspHint)}</span>` : ""}
        </div>
      </div>
    `;
  }
  return `
    <div class="problems-body">
      ${list.map((p, idx) => {
        const sevCls = p.severity === "warning" ? "warn" : p.severity === "info" ? "info" : "err";
        const sevMark = p.severity === "warning" ? "▲" : p.severity === "info" ? "i" : "✕";
        return `
          <button type="button" class="problem-row" data-problem-idx="${idx}" title="${escapeHtml(`${p.file}:${p.line}:${p.col} — ${p.message}`)}">
            <span class="problem-sev ${sevCls}">${sevMark}</span>
            <span class="problem-msg">${p.code ? `<span class="problem-code">${escapeHtml(p.code)}</span>` : ""}${escapeHtml(p.message)}</span>
            <span class="problem-loc">${escapeHtml(p.file)}:${p.line}:${p.col}</span>
            <span class="problem-src">${escapeHtml(p.source || "lsp")}</span>
          </button>
        `;
      }).join("")}
    </div>
  `;
}
