import { icons } from "./icons";
import { autoResizeTextarea, groupConversationItems, sanitizedMessageText, summarizeActivityGroup } from "./chat-timeline";
import { renderMarkdownLite, renderMarkdownStreamed } from "./markdown";
import { AsyncLruCache } from "./media-cache";
import { setHtmlIfChanged } from "./html-cache";
import { createRequestSequencer } from "./request-seq";
import { RUN_ERROR_ACTION_LABEL, describeRunError, type RunErrorAction } from "./run-errors";
import { formatPlanAnnotationsFeedback, splitPlanBlocks, type PlanAnnotation } from "./plan-annotator";
import type { ChatMessage, PermissionMode, RunMode, TeamLane } from "./types";
import { MAX_DRAFT_IMAGES, chipForAgent, cursorToolPhrase, escapeHtml, exactTokens, formatMicroUsd, formatTokens, imageSlotsAvailable, modelChipHtml, permissionModeLabel, roleHeading, roleLabelPt, runModeLabel, safeImageSrc, splitAssistantBlocks } from "./utils";
import { refreshSessions } from "./boot";
import { bindDesignModeEvents, formatDesignModeContext, loadDesignModePages, renderDesignModeChipHtml, renderDesignModePopoverHtml } from "./design-mode";
import { openDiffInEditor, openFileInEditor, promptDiscardChanges, reloadCleanOpenTabs } from "./editor";
import { refreshExplorerTree, renderLeftSidebar, setProjectPermissionMode, updateTeamStatusPills } from "./explorer";
import { refreshDiffs, refreshDiffsAndSummarize } from "./git";
import { activeLane, buildAgentRuntimes, createLane, ensureThinkingTicker, formatElapsedThinking, getVisibleSplitLanes, markThinkingDone, markToolsDone, renderLaneBarOnly, renderPipelineBar, stopLaneRunningAgents, toggleSplitLanes } from "./lanes";
import { syncHiveBinding } from "./resident";
import { renderModalLayer } from "./modals";
import { openIdeSettingsTab } from "./ide-settings";
import { hasNoConnectedAI, openSidebarView, renderProjectTabsBar, syncChatExpandLayout, toggleChatExpanded, updateStatusBar } from "./shell";
import { api, setRunMode, setStatus, state, toastError } from "./state";
import { mountLanePTY } from "./terminal";
import { openTeamConfigTab, openTeamMemoryFile, updateMissionBoardIfOpen } from "./teamconfig";

export let chatFlushRaf = 0;

export let mentionTimer = 0;
const mentionSearchSeq = createRequestSequencer();

const laneIdleWaiters = new Map<string, Array<() => void>>();
const laneRedirecting = new Set<string>();
const expandedActivityGroups = new Set<string>();
// Imagens locais do chat: Promise em cache por workspace|caminho (pendentes e
// falhas incluídas) com limite LRU, para o streaming não reler o arquivo a cada frame.
const localMediaCache = new AsyncLruCache<string>({
  maxEntries: 32,
  fallback: "",
  isHit: (uri) => uri.length > 0,
  negativeTtlMs: 30_000,
});

function loadLocalMedia(rawPath: string): Promise<string> | null {
  const read = api()?.ReadLocalMedia;
  if (!read) return null;
  const ws = state.project?.root || "";
  return localMediaCache.load(`${ws}|${rawPath}`, async () => (await read(ws, rawPath)) || "");
}
const planAnnotateMode = new Set<string>();
const planAnnotations = new Map<string, PlanAnnotation[]>();
const planActiveLineDraft = new Map<string, number>();

function parseLocalHref(rawHref: string): { path: string; line?: number } {
  const lineMatch = rawHref.match(/#L(\d+)/i);
  const line = lineMatch ? parseInt(lineMatch[1], 10) : undefined;
  let path = rawHref.split("#")[0];
  if (/^file:\/\//i.test(path)) {
    try {
      path = decodeURIComponent(path.replace(/^file:\/\//i, ""));
    } catch {
      path = path.replace(/^file:\/\//i, "");
    }
    if (/^\/[A-Za-z]:\//.test(path)) {
      path = path.slice(1);
    }
  }
  return { path, line };
}

function notifyLaneIdle(laneId: string) {
  const list = laneIdleWaiters.get(laneId);
  if (!list || list.length === 0) return;
  laneIdleWaiters.delete(laneId);
  for (const resolve of list) {
    try {
      resolve();
    } catch {
      // ignore
    }
  }
}

function waitForLaneIdle(laneId: string, timeoutMs = 3000): Promise<void> {
  return new Promise((resolve) => {
    const lane = state.lanes.find((l) => l.id === laneId);
    if (!lane || !lane.running) {
      resolve();
      return;
    }
    let done = false;
    const finish = () => {
      if (done) return;
      done = true;
      window.clearTimeout(timer);
      resolve();
    };
    const timer = window.setTimeout(finish, timeoutMs);
    const list = laneIdleWaiters.get(laneId) || [];
    list.push(finish);
    laneIdleWaiters.set(laneId, list);
  });
}

function refreshDesignModeUI() {
  const slot = document.getElementById("design-mode-popover-slot");
  if (slot) slot.innerHTML = renderDesignModePopoverHtml();
  const chip = document.getElementById("composer-design-chip");
  if (chip) chip.innerHTML = renderDesignModeChipHtml();
  document.getElementById("btn-design-mode")?.classList.toggle("active", Boolean(state.designMode.open));
  bindDesignModeEvents(refreshDesignModeUI);
}

function renderSplitLanesGridHtml(splitLanes: TeamLane[]): string {
  return `
    <div class="lanes-split-grid" id="lanes-split-grid">
      ${splitLanes
        .map((sl) => {
          const isPty = sl.viewMode === "pty";
          const isAct = sl.id === state.activeLaneId;
          const sid = escapeHtml(sl.id);
          return `
            <div class="split-lane-col ${isAct ? "active" : ""}" data-split-col="${sid}">
              <div class="split-lane-head">
                <strong>${escapeHtml(sl.label || sl.teamName)}</strong>
                ${sl.turnCostMicroUsd > 0 ? `<span class="wt-badge wt-num">${formatMicroUsd(sl.turnCostMicroUsd)}</span>` : ""}
                <div class="spacer"></div>
                <div class="lane-mode-seg">
                  <button type="button" class="lane-mode-btn ${!isPty ? "active" : ""}" data-split-mode-chat="${sid}" title="Chat">${icons.sparkle}</button>
                  <button type="button" class="lane-mode-btn ${isPty ? "active" : ""}" data-split-mode-pty="${sid}" title="Terminal PTY compartilhado">${icons.terminal}</button>
                </div>
              </div>
              ${
                isPty
                  ? `<div class="lane-pty-wrap"><div class="lane-pty-host" data-split-pty-lane="${sid}"></div></div>`
                  : `<div class="split-lane-messages" data-split-lane-id="${sid}"></div>`
              }
            </div>
          `;
        })
        .join("")}
    </div>
  `;
}

export function renderRightPane() {
  const right = document.getElementById("right-pane");
  if (!right) return;
  const lane = activeLane();
  const splitLanes = getVisibleSplitLanes(state.lanes, state.splitLaneIds);

  // Preserva instâncias xterm ativas antes de reconstruir o DOM do painel.
  right.querySelectorAll(".xterm-host-inner").forEach((node) => {
    node.parentElement?.removeChild(node);
  });

  const bodyHtml =
    splitLanes.length >= 2
      ? renderSplitLanesGridHtml(splitLanes)
      : lane?.viewMode === "pty"
        ? `<div class="lane-pty-wrap"><div class="lane-pty-host" id="lane-pty-host"></div></div>`
        : `<div class="chat-scroll-wrap">
            <div class="chat-messages" id="chat-messages"></div>
            <button type="button" class="chat-scroll-bottom-btn" id="btn-chat-scroll-bottom" title="Ir para a última mensagem" aria-label="Ir para o final" style="display:none">${icons.arrowDown}</button>
          </div>`;

  const laneIsPty = lane?.viewMode === "pty";
  right.innerHTML = `
    <div class="chat-top">
      <div class="lane-bar" id="lane-bar"></div>
      <div class="chat-run-timer-slot" id="chat-run-timer-slot">${renderChatRunTimerHtml(lane)}</div>
      <button type="button" class="icon-btn chat-add-lane-btn" id="btn-add-lane-inline" title="Abrir conversa paralela" aria-label="Abrir conversa paralela">${icons.plus}</button>
      <div class="chat-actions">
        <button type="button" class="icon-btn" id="btn-chat-actions" title="Ações da conversa" aria-haspopup="menu" aria-expanded="${state.chatActionsOpen ? "true" : "false"}" aria-label="Ações da conversa">${icons.moreHoriz}</button>
        <div class="chat-actions-menu" id="chat-actions-menu" role="menu" ${state.chatActionsOpen ? "" : "hidden"}>
          <button type="button" class="dropdown-item" id="btn-new-session" title="Começar uma nova conversa limpa">Nova conversa</button>
          <button type="button" class="dropdown-item" id="btn-add-lane" title="Abrir uma segunda equipe trabalhando em paralelo">${icons.plus}<span>Paralela</span></button>
          <button type="button" class="dropdown-item" id="btn-toggle-split-lanes" title="Dividir painel com 2 lanes lado a lado" aria-pressed="${splitLanes.length >= 2 ? "true" : "false"}">${icons.swarm}<span>Dividir</span></button>
          <button type="button" class="dropdown-item" id="btn-open-sessions-bar" title="Ver sessões salvas">Histórico</button>
          <button type="button" class="dropdown-item" id="btn-expand-chat" title="Expandir a Equipe IA no centro quando o editor estiver vazio (Ctrl+Shift+E)" aria-pressed="${state.chatExpandedPref ? "true" : "false"}">${icons.expand}<span>${state.chatExpandedPref ? "Recolher" : "Expandir"}</span></button>
          <button type="button" class="dropdown-item ${!laneIsPty ? "active" : ""}" id="btn-lane-mode-chat">${icons.sparkle}<span>Chat</span></button>
          <button type="button" class="dropdown-item ${laneIsPty ? "active" : ""}" id="btn-lane-mode-pty">${icons.terminal}<span>Terminal</span></button>
        </div>
      </div>
    </div>
    ${bodyHtml}
    <div class="composer-wrap">
      <div id="design-mode-popover-slot">${renderDesignModePopoverHtml()}</div>
      <div class="chat-approval-dock" id="chat-approval-dock" hidden></div>
      <div class="mention-popup" id="mention-popup" style="display:none"></div>
      <div class="composer-box">
        <div id="composer-design-chip">${renderDesignModeChipHtml()}</div>
        <div class="composer-images" id="composer-images" style="display:none"></div>
        <textarea id="chat-input" rows="2" placeholder="Descreva o que construir ou resolver… (@arquivo · Ctrl+V print · /ajuda)"></textarea>
        <div class="composer-footer">
          <div class="composer-tools ${state.composerToolsOpen ? "open" : ""}">
            <button type="button" class="composer-tools-trigger" id="btn-composer-tools" aria-expanded="${state.composerToolsOpen ? "true" : "false"}" title="Modo, permissão, Jira e anexos">
              <span id="composer-tools-label">Auto · Governado</span>
              <span class="composer-trigger-caret">${icons.chevronDown}</span>
            </button>
            <div class="composer-tools-menu" id="composer-tools-menu" ${state.composerToolsOpen ? "" : "hidden"}>
              <div class="composer-mode-bar" id="composer-mode-bar"></div>
              <input id="jira-key-input" class="composer-jira-input" placeholder="Jira (PROJ-1)" value="${escapeHtml(state.jiraKeyInput)}" title="Vincular chave de issue Jira (opcional)" />
              <div class="composer-tools-icons">
                <button type="button" class="composer-icon-btn ${state.designMode.open ? "active" : ""}" id="btn-design-mode" title="Design Mode — inspecionar elemento no Chrome via CDP" aria-label="Design Mode">${icons.target}<span>Design</span></button>
                <button type="button" class="composer-icon-btn" id="btn-attach-image" title="Anexar foto ou print (ou cole com Ctrl+V)" aria-label="Anexar imagem">${icons.image}<span>Imagem</span></button>
              </div>
            </div>
          </div>
          <input type="file" id="chat-image-input" accept="image/*" multiple style="display:none" />
          <span class="dim composer-lane-tag" id="composer-team-label"></span>
          <div class="spacer"></div>
          <button type="button" class="danger mini composer-stop-btn" id="btn-cancel-run" ${lane?.running ? "" : "disabled"} style="${lane?.running ? "" : "display:none"}" title="Interromper execução atual">${icons.stop}<span>Parar</span></button>
          <button type="button" class="primary composer-send" id="btn-send-run" title="${lane?.running ? "Interrompe a execução atual imediatamente e envia sua nova instrução" : "Enviar tarefa para a equipe (Enter)"}">${icons.send}<span>${lane?.running ? "Redirecionar" : "Enviar"}</span></button>
        </div>
      </div>
    </div>
  `;

  const chatInput = document.getElementById("chat-input") as HTMLTextAreaElement | null;
  if (chatInput) {
    chatInput.value = state.draftObjective;
    autoResizeTextarea(chatInput);
  }

  renderComposerModeBar();
  renderLaneBarOnly();
  renderPipelineBar();
  const timerSlot = document.getElementById("chat-run-timer-slot");
  if (timerSlot) {
    const timerKey = `${lane?.running ? 1 : 0}|${lane?.runStartedAt || 0}|${lane?.lastRunDurationMs || 0}`;
    if (timerSlot.dataset.timerKey !== timerKey) {
      timerSlot.dataset.timerKey = timerKey;
      timerSlot.innerHTML = renderChatRunTimerHtml(lane);
    }
  }
  renderTokenBar();
  renderComposerImages();
  rebuildChatMessagesFull();
  renderChatApprovalDock();
  bindRightStaticEvents();
  bindDesignModeEvents(refreshDesignModeUI);
  syncChatExpandLayout();

  if (splitLanes.length >= 2 && state.project) {
    splitLanes.forEach((sl) => {
      if (sl.viewMode === "pty") {
        const host = right.querySelector<HTMLElement>(`[data-split-pty-lane="${CSS.escape(sl.id)}"]`);
        if (host) mountLanePTY(host, sl.id, state.project!.root, sl.sessionId || sl.id);
      }
    });
    right.querySelectorAll<HTMLElement>("[data-split-col]").forEach((col) => {
      col.addEventListener("click", (ev) => {
        if ((ev.target as HTMLElement)?.closest(".lane-mode-btn")) return;
        const id = col.dataset.splitCol || "";
        if (id && state.activeLaneId !== id) {
          state.activeLaneId = id;
          renderLaneBarOnly();
          renderPipelineBar();
          renderTokenBar();
          syncComposerButtons();
          right.querySelectorAll<HTMLElement>("[data-split-col]").forEach((c) => {
            c.classList.toggle("active", c.dataset.splitCol === id);
          });
        }
      });
    });
    right.querySelectorAll<HTMLElement>("[data-split-mode-chat]").forEach((btn) => {
      btn.addEventListener("click", () => {
        const l = state.lanes.find((x) => x.id === btn.dataset.splitModeChat);
        if (l) {
          l.viewMode = "chat";
          renderRightPane();
        }
      });
    });
    right.querySelectorAll<HTMLElement>("[data-split-mode-pty]").forEach((btn) => {
      btn.addEventListener("click", () => {
        const l = state.lanes.find((x) => x.id === btn.dataset.splitModePty);
        if (l) {
          l.viewMode = "pty";
          renderRightPane();
        }
      });
    });
  } else if (lane?.viewMode === "pty" && state.project) {
    const host = document.getElementById("lane-pty-host");
    if (host) mountLanePTY(host, lane.id, state.project.root, lane.sessionId || lane.id);
  }
}

export function renderComposerModeBar() {
  const bar = document.getElementById("composer-mode-bar");
  if (!bar) return;
  const perm = (state.project?.teamConfig?.settings?.permission_mode || "governed") as PermissionMode;

  const execModes: Array<{ id: RunMode; label: string; shortLabel: string; tag: string; icon: string; desc: string }> = [
    {
      id: "auto",
      label: "Auto",
      shortLabel: "Auto",
      tag: "Triagem",
      icon: icons.sparkle,
      desc: "Decide sozinho: responde direto ou aciona o Squad em worktree isolada",
    },
    {
      id: "direct",
      label: "Direto",
      shortLabel: "Direto",
      tag: "1 Agente",
      icon: icons.bolt,
      desc: "Resposta direta do Chefe sem delegar — rápido e econômico em tokens",
    },
    {
      id: "squad",
      label: "Squad",
      shortLabel: "Squad",
      tag: "Paralelo",
      icon: icons.swarm,
      desc: "Pipeline completo em worktree: Chefe → Devs paralelos → QA → Fecho",
    },
    {
      id: "race",
      label: "Race",
      shortLabel: "Race",
      tag: "2-4×",
      icon: icons.swarm,
      desc: "Executa candidatos paralelos em worktrees isoladas e aplica o vencedor",
    },
  ];

  const planModes: Array<{ id: RunMode; label: string; shortLabel: string; tag: string; icon: string; desc: string }> = [
    {
      id: "plan",
      label: "Planejar · Feature / Task",
      shortLabel: "Planejar",
      tag: "Gate",
      icon: icons.plan,
      desc: "Plano arquitetural + fatiamento em projeto existente com aprovação humana",
    },
    {
      id: "plan:sdd",
      label: "Planejar · Projeto do Zero",
      shortLabel: "Planejar · SDD",
      tag: "SDD",
      icon: icons.plan,
      desc: "Entrevista → Docs & Arquitetura → Jira → Squad travado por gates",
    },
  ];

  const allModes = [...execModes, ...planModes];
  const curMode = allModes.find((m) => m.id === state.runMode) || execModes[0];
  const modeOpen = state.composerMenuOpen === "mode";
  const permOpen = state.composerMenuOpen === "perm";

  const permOptions: Array<{ id: PermissionMode; label: string; dotClass: string; desc: string }> = [
    {
      id: "governed",
      label: "Governado",
      dotClass: "perm-dot-governed",
      desc: "Pede aprovação antes de gravar arquivos ou executar comandos",
    },
    {
      id: "auto_edit",
      label: "Auto-Edição",
      dotClass: "perm-dot-auto",
      desc: "Edita arquivos automaticamente; pede confirmação para comandos",
    },
    {
      id: "full_access",
      label: "Full Acesso",
      dotClass: "perm-dot-full",
      desc: "Autonomia total no workspace para fluxos contínuos sem pausas",
    },
  ];
  const curPerm = permOptions.find((p) => p.id === perm) || permOptions[0];

  const renderModeOption = (m: (typeof allModes)[number]) => {
    const active = state.runMode === m.id;
    return `
      <button type="button" class="composer-popover-item ${active ? "active" : ""}" data-run-mode="${m.id}">
        <span class="composer-popover-icon">${m.icon}</span>
        <span class="composer-popover-body">
          <span class="composer-popover-title-row">
            <strong>${escapeHtml(m.label)}</strong>
            <span class="composer-popover-tag">${escapeHtml(m.tag)}</span>
          </span>
          <span class="composer-popover-desc">${escapeHtml(m.desc)}</span>
        </span>
        <span class="composer-popover-check">${active ? icons.check : ""}</span>
      </button>
    `;
  };

  bar.innerHTML = `
    <div class="composer-select-wrap">
      <button type="button" class="composer-select-trigger ${modeOpen ? "open" : ""} ${state.runMode.startsWith("plan") ? "is-plan" : ""}" id="btn-composer-mode-select" title="Escolher modo de execução ou planejamento">
        <span class="composer-trigger-icon">${curMode.icon}</span>
        <span class="composer-trigger-label">${escapeHtml(curMode.shortLabel)}</span>
        <span class="composer-trigger-caret">${icons.chevronDown}</span>
      </button>
      ${modeOpen ? `
        <div class="composer-popover composer-popover-mode" id="composer-mode-popover" role="listbox">
          <div class="composer-popover-section">Modo de execução</div>
          ${execModes.map(renderModeOption).join("")}
          <div class="composer-popover-divider"></div>
          <div class="composer-popover-section">Planejamento com aprovação</div>
          ${planModes.map(renderModeOption).join("")}
        </div>
      ` : ""}
    </div>

    <div class="composer-select-wrap">
      <button type="button" class="composer-select-trigger ${permOpen ? "open" : ""}" id="btn-composer-perm-select" title="Escolher nível de permissão e autonomia">
        <span class="perm-dot ${curPerm.dotClass}"></span>
        <span class="composer-trigger-label">${escapeHtml(curPerm.label)}</span>
        <span class="composer-trigger-caret">${icons.chevronDown}</span>
      </button>
      ${permOpen ? `
        <div class="composer-popover composer-popover-perm" id="composer-perm-popover" role="listbox">
          <div class="composer-popover-section">Autonomia da equipe</div>
          ${permOptions.map((p) => {
            const active = perm === p.id;
            return `
              <button type="button" class="composer-popover-item ${active ? "active" : ""}" data-perm-mode="${p.id}">
                <span class="composer-popover-icon"><span class="perm-dot ${p.dotClass}"></span></span>
                <span class="composer-popover-body">
                  <span class="composer-popover-title-row">
                    <strong>${escapeHtml(p.label)}</strong>
                  </span>
                  <span class="composer-popover-desc">${escapeHtml(p.desc)}</span>
                </span>
                <span class="composer-popover-check">${active ? icons.check : ""}</span>
              </button>
            `;
          }).join("")}
          ${state.cursorCLI?.sandboxWarning ? `<div class="composer-popover-desc" style="padding:8px 12px 10px">${escapeHtml(state.cursorCLI.sandboxWarning)}</div>` : ""}
        </div>
      ` : ""}
    </div>

    <button type="button" class="composer-icon-btn" id="btn-composer-memory" title="Abrir Memória Compartilhada (.hivemind/MEMORY.md)" aria-label="Memória compartilhada">
      ${icons.memory}
    </button>
  `;

  bar.querySelector("#btn-composer-mode-select")?.addEventListener("click", (e) => {
    e.stopPropagation();
    state.composerMenuOpen = state.composerMenuOpen === "mode" ? "" : "mode";
    state.planMenuOpen = false;
    renderComposerModeBar();
  });

  bar.querySelector("#btn-composer-perm-select")?.addEventListener("click", (e) => {
    e.stopPropagation();
    state.composerMenuOpen = state.composerMenuOpen === "perm" ? "" : "perm";
    state.planMenuOpen = false;
    renderComposerModeBar();
  });

  bar.querySelectorAll("[data-run-mode]").forEach((btn) => {
    btn.addEventListener("click", (e) => {
      e.stopPropagation();
      setRunMode((btn as HTMLElement).dataset.runMode as RunMode);
      state.composerMenuOpen = "";
      state.planMenuOpen = false;
      renderComposerModeBar();
      updateStatusBar();
      updateMissionBoardIfOpen();
    });
  });

  bar.querySelectorAll("[data-perm-mode]").forEach((btn) => {
    btn.addEventListener("click", (e) => {
      e.stopPropagation();
      const next = (btn as HTMLElement).dataset.permMode as PermissionMode;
      state.composerMenuOpen = "";
      setProjectPermissionMode(next);
      renderComposerModeBar();
    });
  });

  bar.querySelector("#btn-composer-memory")?.addEventListener("click", () => openTeamMemoryFile());
  const toolsLabel = document.getElementById("composer-tools-label");
  if (toolsLabel) toolsLabel.textContent = `${curMode.shortLabel} · ${curPerm.label}`;
}

export function renderTokenBar() {
  const tokEl = document.getElementById("status-tokens");
  const lane = activeLane();
  if (!tokEl || !lane) return;
  const sessTok = lane.sessionTotalTokens || 0;
  const sessCache = lane.sessionCachedTokens || 0;
  const sessSaved = lane.sessionSavedTokens || 0;
  const sessReal = Math.max(0, sessTok - sessCache);
  const turnCache = lane.turnCachedTokens || 0;
  const turnSaved = lane.turnSavedTokens || 0;
  const turnReal = Math.max(0, (lane.turnTotalTokens || 0) - turnCache);
  const avoidedSess = sessCache + sessSaved;
  const turnCost = Number(lane.turnCostMicroUsd || 0);
  const sessCost = Number(lane.sessionCostMicroUsd || 0);
  const roleParts = Object.entries(lane.costByRole || {})
    .filter(([, v]) => v > 0)
    .map(([k, v]) => `${k}: ${formatMicroUsd(v)}`)
    .join(" | ");
  const agentParts = lane.agents
    .filter((a) => (a.costMicroUsd || 0) > 0)
    .map((a) => `${a.name}: ${formatMicroUsd(a.costMicroUsd)}`)
    .join(" · ");
  const costTitle = [roleParts && `Por papel — ${roleParts}`, agentParts && `Por agente — ${agentParts}`]
    .filter(Boolean)
    .join("\n");
  const tokText = sessCache > 0
    ? `${formatTokens(sessReal)} real · ${formatTokens(sessTok)} bruto`
    : `${formatTokens(sessTok)} tok`;
  // Roda a cada frame do streaming: com a estrutura ícone + <span> já montada
  // (aqui ou em updateStatusBar), só o texto é trocado, e só quando muda.
  const tokLabel = tokEl.childElementCount === 2 ? tokEl.lastElementChild : null;
  if (tokLabel && tokLabel.tagName === "SPAN") {
    if (tokLabel.textContent !== tokText) tokLabel.textContent = tokText;
  } else {
    tokEl.innerHTML = `${icons.tokens} <span>${tokText}</span>`;
  }
  const tokTitle = [
    `Turno: ${exactTokens(lane.turnTotalTokens)} bruto (Real: ${exactTokens(turnReal)} · Cache: ${exactTokens(turnCache)} · Evitados: ~${exactTokens(turnCache + turnSaved)})`,
    `Sessão ${lane.sessionId || "nova"}: ${exactTokens(sessTok)} bruto (Real: ${exactTokens(sessReal)} · Cache: ${exactTokens(sessCache)} · Compactação: ${exactTokens(sessSaved)} · Evitados: ~${exactTokens(avoidedSess)})`,
    turnCost > 0 || sessCost > 0 ? `USD turno ${formatMicroUsd(turnCost)} · sessão ${formatMicroUsd(sessCost)}` : "",
    costTitle,
    "Clique para abrir Sessões",
  ].filter(Boolean).join("\n");
  if (tokEl.title !== tokTitle) tokEl.title = tokTitle;
}

export function renderComposerImages() {
  const wrap = document.getElementById("composer-images");
  if (!wrap) return;
  if (state.draftImages.length === 0) {
    wrap.style.display = "none";
    wrap.innerHTML = "";
    return;
  }
  wrap.style.display = "flex";
  wrap.innerHTML = state.draftImages
    .map((img) => {
      const safeSrc = safeImageSrc(img.dataBase64);
      if (!safeSrc) return "";
      return `
        <div class="img-thumb-wrap" title="${escapeHtml(img.name)}">
          <img src="${escapeHtml(safeSrc)}" data-preview-img="${escapeHtml(safeSrc)}" alt="${escapeHtml(img.name)}" />
          <button class="img-thumb-remove" data-remove-img="${escapeHtml(img.id)}" title="Remover imagem" aria-label="Remover imagem">${icons.closeSmall}</button>
        </div>
      `;
    })
    .join("");
  wrap.querySelectorAll("[data-remove-img]").forEach((btn) => {
    btn.addEventListener("click", () => {
      const id = (btn as HTMLElement).dataset.removeImg!;
      state.draftImages = state.draftImages.filter((x) => x.id !== id);
      renderComposerImages();
    });
  });
  wrap.querySelectorAll("[data-preview-img]").forEach((imgEl) => {
    imgEl.addEventListener("click", () => {
      state.imagePreviewUrl = (imgEl as HTMLElement).dataset.previewImg || "";
      renderModalLayer();
    });
  });
}

// Leituras de imagem ainda em voo (FileReader é assíncrono): contam para o
// limite, senão vários drops seguidos passam todos pela checagem de 8 anexos.
let pendingImageReads = 0;

export function attachImageFiles(files: FileList | File[]) {
  const list = Array.from(files).filter((f) => f.type.startsWith("image/"));
  if (list.length === 0) return;
  const accepted = list.slice(0, imageSlotsAvailable(state.draftImages.length, pendingImageReads, MAX_DRAFT_IMAGES));
  for (const file of accepted) {
    pendingImageReads++;
    const reader = new FileReader();
    reader.onload = () => {
      // Revalida no término: o rascunho pode ter enchido enquanto o arquivo era lido.
      if (typeof reader.result === "string" && state.draftImages.length < MAX_DRAFT_IMAGES) {
        state.draftImages.push({
          id: `img-${Date.now()}-${Math.random().toString(36).slice(2, 6)}`,
          name: file.name || "print.png",
          mimeType: file.type || "image/png",
          dataBase64: reader.result,
        });
        renderComposerImages();
      }
    };
    reader.onloadend = () => {
      pendingImageReads = Math.max(0, pendingImageReads - 1);
    };
    reader.readAsDataURL(file);
  }
}

export function messageDigest(m: ChatMessage): string {
  const tasksSig = m.tasks ? m.tasks.map((t) => `${t.status}:${t.title}`).join(",") : "";
  const annSig = m.kind === "plan"
    ? `${planAnnotateMode.has(m.id) ? 1 : 0}:${planActiveLineDraft.get(m.id) || 0}:${(planAnnotations.get(m.id) || []).map((a) => `${a.id}:${a.line}`).join(",")}`
    : "";
  return `${m.kind}|${m.active ? 1 : 0}|${m.solo ? 1 : 0}|${m.approved ? 1 : 0}|${m.resolved || ""}|${m.label}|${m.modelLabel || ""}|${m.modelFullId || ""}|${m.tokens || 0}|${m.durationMs || 0}|${m.stepCount || 0}|${m.toolDetail?.length || 0}|${m.toolOutput?.length || 0}|${m.images?.length || 0}|${m.diffItems?.length || 0}|${tasksSig}|${annSig}|${m.updatedAtText || ""}|${m.text.length}|${m.text.slice(-16)}`;
}

function chiefBadgeHtml(m: ChatMessage): string {
  const lane = activeLane();
  const ag = lane?.agents.find((a) => m.label === a.name || m.label.endsWith(`· ${a.name}`));
  const role = ag ? roleLabelPt(ag.role) : roleHeading(m.label);
  const chip = m.modelLabel
    ? modelChipHtml({ label: m.modelLabel, providerLabel: m.modelProvider || "", fullId: m.modelFullId || "" })
    : ag
      ? modelChipHtml(chipForAgent(ag))
      : "";
  return `<span class="msg-badge badge-chief">${escapeHtml(role)}${chip ? ` ${chip}` : ""}</span>`;
}

function renderRunErrorBody(raw: string): string {
  const view = describeRunError(raw);
  if (!view) return escapeHtml(raw);
  // Sem quebras entre as tags: .msg-body preserva espaços em branco.
  return [
    `<div class="run-error-title">${escapeHtml(view.title)}</div>`,
    `<div class="run-error-hint">${escapeHtml(view.hint)}</div>`,
    `<div class="run-error-actions">${view.actions.map((a, i) => `<button type="button" class="mini ${i === 0 ? "primary" : ""}" data-run-error-action="${a}">${RUN_ERROR_ACTION_LABEL[a]}</button>`).join("")}</div>`,
    `<details class="run-error-details"><summary>Detalhes técnicos</summary><div class="run-error-raw">${escapeHtml(raw)}</div></details>`,
  ].join("");
}

function runErrorAction(action: RunErrorAction): void {
  if (action === "connect-ai") void openIdeSettingsTab("providers", { providersTab: "profiles" });
  else if (action === "configure-team") void openTeamConfigTab();
  else void openFileInEditor(".hivemind/team.yaml", "team.yaml");
}

function renderToolGroup(tools: Array<{ name: string; target: string }>, open: boolean): string {
  const rows = tools.map((t) => {
    const phrase = cursorToolPhrase(t.name, t.target);
    return `<div class="tool-minimal-row stream-tool-row"><span class="tool-step-verb">${escapeHtml(phrase.verb)}</span><span class="tool-step-target">${escapeHtml(phrase.target)}</span></div>`;
  }).join("");
  if (tools.length < 2) return `<div class="stream-tool-group">${rows}</div>`;
  return `<details class="stream-tool-group" ${open ? "open" : ""}><summary class="stream-tool-summary">${tools.length} ações</summary>${rows}</details>`;
}

function renderAssistantBody(text: string, streamOpen: boolean, msgId: string): string {
  const blocks = splitAssistantBlocks(text);
  return blocks.map((b, i) => {
    if (b.kind === "md") return `<div class="md-prose">${renderMarkdownStreamed(`${msgId}:md:${i}`, b.text)}</div>`;
    return renderToolGroup(b.tools, streamOpen && i === blocks.length - 1);
  }).join("");
}

export function createMessageElement(m: ChatMessage): HTMLElement {
  const div = document.createElement("div");
  div.className = `msg-card role-${m.kind}`;
  div.dataset.msgId = m.id;
  updateMessageElement(div, m);
  return div;
}

export function formatToolDuration(ms?: number): string {
  if (!ms || ms <= 0) return "";
  if (ms < 1000) return `${ms}ms`;
  return `${(ms / 1000).toFixed(1)}s`;
}

export function toolLangBadge(fileName: string): { label: string; cls: string } {
  const ext = (fileName.split(".").pop() || "").toLowerCase();
  switch (ext) {
    case "go": return { label: "GO", cls: "lang-go" };
    case "ts": case "mts": return { label: "TS", cls: "lang-ts" };
    case "tsx": return { label: "TSX", cls: "lang-ts" };
    case "js": case "mjs": case "cjs": return { label: "JS", cls: "lang-js" };
    case "jsx": return { label: "JSX", cls: "lang-js" };
    case "css": case "scss": case "less": return { label: "CSS", cls: "lang-css" };
    case "html": case "htm": return { label: "HTML", cls: "lang-html" };
    case "json": return { label: "JSON", cls: "lang-json" };
    case "md": case "mdx": return { label: "MD", cls: "lang-md" };
    case "yaml": case "yml": return { label: "YML", cls: "lang-yaml" };
    case "py": return { label: "PY", cls: "lang-py" };
    case "rs": return { label: "RS", cls: "lang-rs" };
    case "sql": return { label: "SQL", cls: "lang-sql" };
    case "sh": case "bash": case "ps1": return { label: "SH", cls: "lang-sh" };
    case "java": case "kt": return { label: "JVM", cls: "lang-html" };
    case "cs": return { label: "C#", cls: "lang-css" };
    default: return { label: ext ? ext.slice(0, 4).toUpperCase() : "TXT", cls: "lang-default" };
  }
}

export interface MinimalToolRowSpec {
  verb: string;
  filePath?: string;
  fileName?: string;
  fileSub?: string;
  targetText?: string;
  expandChevron?: boolean;
}

export function formatMinimalToolStep(m: ChatMessage): MinimalToolRowSpec {
  const name = (m.toolName || m.text.split(/\s+/)[0] || "").toLowerCase();
  const rawArg = (m.toolDetail || "").split("\n")[0].trim();
  const active = Boolean(m.active);
  const countMatch = m.text.match(/(×\d+)$/);
  const countSuffix = countMatch ? ` ${countMatch[1]}` : "";

  const splitFileTarget = (p: string): { filePath: string; fileName: string; fileSub: string } => {
    const clean = p.replace(/\\/g, "/").replace(/^\.\//, "");
    const lineMatch = clean.match(/^(.+?)(#L[\d-]+|:\d+(?:-\d+)?)$/);
    const realPath = lineMatch ? lineMatch[1] : clean;
    const linePart = lineMatch ? (lineMatch[2].startsWith("#") ? lineMatch[2] : `#L${lineMatch[2].slice(1)}`) : "";
    const parts = realPath.split("/");
    const fileName = parts.pop() || realPath;
    const dirPart = parts.join("/");
    const fileSub = linePart || (dirPart ? dirPart : "");
    return { filePath: realPath, fileName, fileSub };
  };

  if (name === "read_file" && rawArg) {
    const f = splitFileTarget(rawArg);
    return { verb: active ? "Analisando" : "Analisou", ...f, expandChevron: false };
  }
  if (name === "edit_file" && rawArg) {
    const f = splitFileTarget(rawArg);
    return { verb: active ? "Editando" : "Editou", ...f, expandChevron: false };
  }
  if (name === "write_file" && rawArg) {
    const f = splitFileTarget(rawArg);
    return { verb: active ? "Gravando" : "Gravou", ...f, expandChevron: false };
  }
  if (name === "list_dir") {
    return {
      verb: active ? "Listando" : "Listou",
      targetText: `${rawArg || "."}/${countSuffix}`.replace("//", "/"),
      expandChevron: true,
    };
  }
  if (name === "search_text") {
    return {
      verb: active ? "Buscando" : "Buscou",
      targetText: `${rawArg || "código"}${countSuffix}`,
      expandChevron: true,
    };
  }
  if (name === "find_files") {
    return {
      verb: active ? "Localizando" : "Localizou",
      targetText: `${rawArg || "arquivos"}${countSuffix}`,
      expandChevron: true,
    };
  }
  if (name === "run_shell") {
    return {
      verb: active ? "Executando" : "Executou",
      targetText: `${rawArg || "comando"}${countSuffix}`,
      expandChevron: true,
    };
  }
  if (name === "git_status") return { verb: active ? "Verificando" : "Verificou", targetText: `git status${countSuffix}`, expandChevron: true };
  if (name === "git_diff") return { verb: active ? "Analisando" : "Analisou", targetText: `git diff${countSuffix}`, expandChevron: true };
  if (name === "git_commit") return { verb: active ? "Commitando" : "Commitou", targetText: rawArg || "alterações", expandChevron: true };
  if (name === "git_push") return { verb: active ? "Enviando" : "Enviou", targetText: `git push${countSuffix}`, expandChevron: true };
  if (name === "git_pull") return { verb: active ? "Atualizando" : "Atualizou", targetText: `git pull${countSuffix}`, expandChevron: true };

  if (name === "github_get_pr") return { verb: active ? "Inspecionando" : "Inspecionou", targetText: `PR ${rawArg || ""}`.trim(), expandChevron: true };
  if (name === "github_issue_comments") return { verb: active ? "Lendo" : "Leu", targetText: `comentários ${rawArg || ""}`.trim(), expandChevron: true };
  if (name === "github_pr_files") return { verb: active ? "Listando" : "Listou", targetText: `arquivos do PR ${rawArg || ""}`.trim(), expandChevron: true };
  if (name === "github_pr_diff") return { verb: active ? "Analisando" : "Analisou", targetText: `diff do PR ${rawArg || ""}`.trim(), expandChevron: true };
  if (name === "github_list_prs") return { verb: active ? "Listando" : "Listou", targetText: "Pull Requests", expandChevron: true };
  if (name === "github_get_issue") return { verb: active ? "Lendo" : "Leu", targetText: `Issue ${rawArg || ""}`.trim(), expandChevron: true };
  if (name === "github_comment_pr") return { verb: active ? "Comentando" : "Comentou", targetText: `PR ${rawArg || ""}`.trim(), expandChevron: true };
  if (name === "github_reply_review_comment") return { verb: active ? "Respondendo" : "Respondeu", targetText: `thread no PR ${rawArg || ""}`.trim(), expandChevron: true };
  if (name === "github_review_pr") return { verb: active ? "Revisando" : "Revisou", targetText: `PR ${rawArg || ""}`.trim(), expandChevron: true };
  if (name === "github_request_review") return { verb: active ? "Solicitando" : "Solicitou", targetText: `revisão no PR ${rawArg || ""}`.trim(), expandChevron: true };
  if (name === "github_merge_pr") return { verb: active ? "Mesclando" : "Mesclou", targetText: `PR ${rawArg || ""}`.trim(), expandChevron: true };
  if (name === "github_create_pr") return { verb: active ? "Abrindo" : "Abriu", targetText: `PR ${rawArg || ""}`.trim(), expandChevron: true };
  if (name === "github_ci_status") return { verb: active ? "Verificando" : "Verificou", targetText: `CI ${rawArg || ""}`.trim(), expandChevron: true };

  if (name === "jira_get") return { verb: active ? "Consultando" : "Consultou", targetText: `Jira ${rawArg || ""}`.trim(), expandChevron: true };
  if (name === "jira_search") return { verb: active ? "Buscando" : "Buscou", targetText: `Jira ${rawArg || ""}`.trim(), expandChevron: true };
  if (name === "jira_comment") return { verb: active ? "Comentando" : "Comentou", targetText: `Jira ${rawArg || ""}`.trim(), expandChevron: true };
  if (name === "jira_transition") return { verb: active ? "Movendo" : "Moveu", targetText: `Jira ${rawArg || ""}`.trim(), expandChevron: true };
  if (name === "delegate_to_squad") return { verb: active ? "Acionando" : "Acionou", targetText: "equipe paralela", expandChevron: true };
  if (name === "ask_chief") return { verb: active ? "Consultando" : "Consultou", targetText: `Chefe na Mesa Redonda${rawArg ? ` · ${rawArg}` : ""}`, expandChevron: true };
  if (name === "share_team_note") return { verb: active ? "Alinhando" : "Alinhou", targetText: `Mesa Redonda${rawArg ? ` · ${rawArg}` : ""}`, expandChevron: true };
  if (name === "qa_approve") return { verb: "Aprovou", targetText: rawArg || "validação de QA", expandChevron: true };
  if (name === "qa_request_changes") return { verb: "Pediu ajustes", targetText: rawArg || "QA → Devs", expandChevron: true };

  return {
    verb: active ? "Executando" : "Executou",
    targetText: rawArg ? `${m.text} · ${rawArg}` : m.text,
    expandChevron: true,
  };
}

function formatActiveToolSummary(m: ChatMessage): string {
  const spec = formatMinimalToolStep(m);
  if (spec.fileName) return `${spec.verb} ${spec.fileName}`;
  return `${spec.verb} ${spec.targetText || m.toolName || m.text}`.trim();
}

function renderChatRunTimerHtml(lane: TeamLane | undefined): string {
  if (!lane) return "";
  if (lane.running && lane.runStartedAt) {
    const elapsed = formatElapsedThinking(Math.max(0, Date.now() - lane.runStartedAt));
    return `<span class="chat-run-timer is-active" title="Tempo decorrido da conversa/execução atual"><span class="chat-run-dot" aria-hidden="true"></span><span class="chat-run-timer-val" data-thinking-started="${lane.runStartedAt}">${escapeHtml(elapsed)}</span></span>`;
  }
  if (lane.lastRunDurationMs && lane.lastRunDurationMs > 0) {
    return `<span class="chat-run-timer" title="Duração da última execução"><span class="chat-run-timer-val">${escapeHtml(formatElapsedThinking(lane.lastRunDurationMs))}</span></span>`;
  }
  return "";
}

function renderMinimalToolHtml(m: ChatMessage, wasOpen: boolean, subOpenId?: string): string {
  const spec = formatMinimalToolStep(m);
  const durLabel = m.active && m.startedAt
    ? formatElapsedThinking(Math.max(0, Date.now() - m.startedAt))
    : formatToolDuration(m.durationMs);
  const durAttr = m.active && m.startedAt ? ` data-thinking-started="${m.startedAt}"` : "";
  const durCls = m.active ? "tool-minimal-dur is-live" : "tool-minimal-dur";
  const hasDrawer = Boolean(m.toolDetail || m.toolOutput);
  const agentChip = m.solo === false && m.label
    ? `<span class="tool-agent-tag">${escapeHtml(m.label.split("·")[0].trim())}</span>`
    : "";

  let contentHtml = "";
  if (spec.fileName && spec.filePath) {
    const lang = toolLangBadge(spec.fileName);
    contentHtml = `
      ${m.active ? `<span class="tool-step-spin">${icons.spinner}</span>` : ""}
      <span class="tool-step-verb">${escapeHtml(spec.verb)}</span>
      <span class="tool-lang-badge ${lang.cls}">${escapeHtml(lang.label)}</span>
      <button type="button" class="tool-file-link" data-open-chat-file="${escapeHtml(spec.filePath)}" title="Abrir ${escapeHtml(spec.filePath)} no editor">${escapeHtml(spec.fileName)}</button>
      ${spec.fileSub ? `<span class="tool-file-sub">${escapeHtml(spec.fileSub)}</span>` : ""}
      ${agentChip}
    `;
  } else {
    contentHtml = `
      ${m.active ? `<span class="tool-step-spin">${icons.spinner}</span>` : ""}
      <span class="tool-step-verb">${escapeHtml(spec.verb)}</span>
      <span class="tool-step-target">${escapeHtml(spec.targetText || m.text)}</span>
      ${agentChip}
    `;
  }

  if (!hasDrawer) {
    return `<div class="tool-minimal-row">${contentHtml}${durLabel ? `<span class="${durCls}"${durAttr}>${escapeHtml(durLabel)}</span>` : ""}</div>`;
  }

  const drawerLines: string[] = [];
  if (m.toolDetail) drawerLines.push(`Args: ${m.toolDetail}`);
  if (m.toolOutput) drawerLines.push(`Saída:\n${m.toolOutput}`);
  const subAttr = subOpenId ? ` data-sub-open-id="${escapeHtml(subOpenId)}"` : "";
  return `
    <details class="tool-minimal-details"${subAttr} ${wasOpen ? "open" : ""}>
      <summary class="tool-minimal-row">
        ${contentHtml}
        ${spec.expandChevron ? `<span class="tool-step-chev">${icons.chevronRight}</span>` : `<span class="tool-step-chev hover-only">${icons.chevronRight}</span>`}
        ${durLabel ? `<span class="${durCls}"${durAttr}>${escapeHtml(durLabel)}</span>` : ""}
      </summary>
      <div class="tool-drawer">${escapeHtml(drawerLines.join("\n\n"))}</div>
    </details>
  `;
}

function renderActivityRowHtml(m: ChatMessage, openSubIds: Set<string>): string {
  if (m.kind === "thinking") {
    if (!m.text.trim()) return "";
    return `<div class="activity-thought-prose md-prose" data-msg-id="${escapeHtml(m.id)}">${renderMarkdownStreamed(`${m.id}:think`, m.text)}</div>`;
  }
  if (m.kind === "system") {
    if (!m.text.trim()) return "";
    return `
      <div class="activity-meta-row" data-msg-id="${escapeHtml(m.id)}">
        <span class="activity-meta-label">${escapeHtml(m.label)}</span>
        <span class="activity-meta-text">${escapeHtml(m.text)}</span>
      </div>
    `;
  }
  if (m.kind === "handoff") {
    const wasOpen = openSubIds.has(m.id);
    return `
      <details class="activity-handoff-row" data-msg-id="${escapeHtml(m.id)}" data-sub-open-id="${escapeHtml(m.id)}" ${wasOpen ? "open" : ""}>
        <summary>${icons.team}<span>${escapeHtml(m.label)}</span></summary>
        <div class="handoff-body md-prose">${renderMarkdownLite(m.text)}</div>
      </details>
    `;
  }
  if (m.kind === "tool") {
    return `
      <div class="msg-card role-tool tool-minimal" data-msg-id="${escapeHtml(m.id)}">
        ${renderMinimalToolHtml(m, openSubIds.has(m.id), m.id)}
      </div>
    `;
  }
  return "";
}

function updateActivityGroupElement(el: HTMLElement, groupId: string, msgs: ChatMessage[], active: boolean) {
  const digest = `${groupId}|${active ? 1 : 0}|${msgs.map(messageDigest).join(";;")}`;
  if (el.dataset.digest === digest) return;
  el.dataset.digest = digest;

  const openSubIds = new Set<string>();
  el.querySelectorAll<HTMLElement>("[data-sub-open-id]").forEach((node) => {
    if (node.hasAttribute("open") && node.dataset.subOpenId) {
      openSubIds.add(node.dataset.subOpenId);
    }
  });
  const isOpen = expandedActivityGroups.has(groupId)
    || Boolean(el.querySelector("details.activity-fold")?.hasAttribute("open"));

  const sum = summarizeActivityGroup(msgs, active, Date.now(), formatActiveToolSummary);
  const elapsedHtml = sum.elapsedText
    ? `<span class="activity-fold-elapsed" ${sum.activeStartedAt ? `data-thinking-started="${sum.activeStartedAt}"` : ""}>${escapeHtml(sum.elapsedText)}</span>`
    : "";
  const rowsHtml = msgs.map((m) => renderActivityRowHtml(m, openSubIds)).filter(Boolean).join("");
  const bodyHtml = rowsHtml || `<div class="activity-meta-row"><span class="activity-meta-text">${escapeHtml(sum.title)}</span></div>`;

  el.className = "activity-fold-wrap";
  el.innerHTML = `
    <details class="activity-fold ${active ? "is-active" : ""}" data-activity-fold="${escapeHtml(groupId)}" ${isOpen ? "open" : ""}>
      <summary class="activity-fold-summary">
        ${active ? `<span class="activity-fold-spin">${icons.spinner}</span>` : ""}
        <span class="activity-fold-title">${escapeHtml(sum.title)}</span>
        ${elapsedHtml}
        <span class="spacer"></span>
        <span class="activity-fold-chev">${icons.chevronDown}</span>
      </summary>
      <div class="activity-fold-body">${bodyHtml}</div>
    </details>
  `;
  el.querySelector<HTMLDetailsElement>("details.activity-fold")?.addEventListener("toggle", (ev) => {
    const det = ev.currentTarget as HTMLDetailsElement;
    if (det.open) expandedActivityGroups.add(groupId);
    else expandedActivityGroups.delete(groupId);
  });
}

function createActivityGroupElement(groupId: string, msgs: ChatMessage[], active: boolean): HTMLElement {
  const div = document.createElement("div");
  div.className = "activity-fold-wrap";
  updateActivityGroupElement(div, groupId, msgs, active);
  return div;
}

export function updateMessageElement(el: HTMLElement, m: ChatMessage) {
  const digest = messageDigest(m);
  if (el.dataset.digest === digest) return;
  el.dataset.digest = digest;

  if (m.kind === "thinking") {
    el.className = "msg-card role-thinking";
    const wasOpen = el.querySelector("details")?.hasAttribute("open") ?? false;
    const elapsedMs = m.active && m.startedAt
      ? Math.max(0, Date.now() - m.startedAt)
      : (m.durationMs || 0);
    const elapsedText = formatElapsedThinking(elapsedMs);
    const titleWord = m.active ? "Pensando" : "Pensou";
    const thoughtBody = m.text.trim()
      ? renderMarkdownStreamed(`${m.id}:think`, m.text)
      : `<div class="dim" style="font-size:11.5px">${m.active
          ? "Analisando contexto, arquivos e ferramentas disponíveis…"
          : `Concluído em ${escapeHtml(elapsedText)}${m.stepCount ? ` · ${m.stepCount} ação${m.stepCount === 1 ? "" : "es"}` : ""}.`
        }</div>`;
    el.innerHTML = `
      <details class="agent-thought-pill ${m.active ? "is-active" : ""}" ${wasOpen ? "open" : ""}>
        <summary class="agent-thought-summary">
          <span class="agent-thought-title">${escapeHtml(titleWord)}</span>
          <span class="agent-thought-elapsed" ${m.active && m.startedAt ? `data-thinking-started="${m.startedAt}"` : ""}>${escapeHtml(elapsedText)}</span>
          <span class="agent-thought-chev">${icons.chevronDown}</span>
        </summary>
        <div class="agent-thought-body">${thoughtBody}</div>
      </details>
    `;
    return;
  }

  if (m.kind === "tool") {
    el.className = "msg-card role-tool tool-minimal";
    const wasOpen = el.querySelector("details")?.hasAttribute("open") ?? false;
    el.innerHTML = renderMinimalToolHtml(m, wasOpen);
    return;
  }

  if (m.kind === "tasks") {
    el.className = "msg-card role-tasks";
    const tasks = Array.isArray(m.tasks) ? m.tasks : [];
    const doneCount = tasks.filter((t) => t.status === "done").length;
    const current = tasks.find((t) => t.status === "in_progress") || tasks.find((t) => t.status === "pending");
    const existingDet = el.querySelector("details.task-checklist");
    const isOpen = existingDet ? existingDet.hasAttribute("open") : true;
    const headerSuffix = current ? ` · ${current.title}` : doneCount === tasks.length && tasks.length > 0 ? " · Concluído" : "";
    const elapsedHtml = m.active && m.startedAt
      ? `<span class="task-checklist-elapsed is-live" data-thinking-started="${m.startedAt}">${escapeHtml(formatElapsedThinking(Math.max(0, Date.now() - m.startedAt)))}</span>`
      : m.durationMs && m.durationMs > 0
        ? `<span class="task-checklist-elapsed">${escapeHtml(formatElapsedThinking(m.durationMs))}</span>`
        : "";
    const timeHtml = m.updatedAtText ? `<span class="task-checklist-time">${escapeHtml(m.updatedAtText)}</span>` : "";
    const statusIcon = (st: string) => {
      switch (st) {
        case "done": return `<span class="task-ic is-done">${icons.check}</span>`;
        case "in_progress": return `<span class="task-ic is-in_progress">${icons.target}</span>`;
        case "failed": return `<span class="task-ic is-failed">${icons.closeSmall}</span>`;
        case "skipped": return `<span class="task-ic is-skipped">${icons.minus}</span>`;
        default: return `<span class="task-ic is-pending"><span class="task-ring"></span></span>`;
      }
    };
    const itemsHtml = tasks.map((t) => `
      <li class="task-checklist-item is-${escapeHtml(t.status)}">
        ${statusIcon(t.status)}
        <span class="task-checklist-item-text">${escapeHtml(t.title)}</span>
      </li>
    `).join("");
    el.innerHTML = `
      <details class="task-checklist ${m.active ? "is-active" : ""}" ${isOpen ? "open" : ""}>
        <summary class="task-checklist-summary">
          <span class="task-checklist-lead">${icons.plan}</span>
          <span class="task-checklist-title">Tarefas <span class="task-checklist-count">${doneCount}/${tasks.length}</span>${escapeHtml(headerSuffix)}</span>
          <span class="spacer"></span>
          ${elapsedHtml}
          ${timeHtml}
          <span class="task-checklist-chev">${icons.chevronDown}</span>
        </summary>
        <ul class="task-checklist-list">${itemsHtml}</ul>
      </details>
    `;
    return;
  }

  if (m.kind === "plan") {
    el.className = "msg-card role-plan";
    let actionHtml = "";
    let actionHandler: (() => void) | null = null;
    if (m.gate === "docs") {
      actionHtml = `
        <button class="mini primary" data-approve-plan="${escapeHtml(m.id)}" ${m.approved ? "disabled" : ""}>
          ${m.approved ? icons.check : icons.play}
          <span>${m.approved ? "Docs Aprovados · Jira em andamento" : "Aprovar Docs & Criar Tasks no Jira"}</span>
        </button>`;
      actionHandler = () => {
        if (m.approved) return;
        m.approved = true;
        updateMessageElement(el, m);
        void sendToChief(
          "Gate 1 aprovado: Docs & Arquitetura SDD aprovados. Crie agora o backlog no Jira (Epics, Tasks e Subtasks) espelhando specs/05-tarefas.md, grave as chaves de volta na spec e registre as ondas com delegate_to_squad. Pare no Gate 2.",
          "plan:sdd-jira",
        );
      };
    } else if (m.gate === "jira") {
      actionHtml = `
        <button class="mini primary" data-approve-plan="${escapeHtml(m.id)}" ${m.approved ? "disabled" : ""}>
          ${m.approved ? icons.check : icons.play}
          <span>${m.approved ? "Squad Acionado" : "Aprovar Backlog & Disparar Squad"}</span>
        </button>`;
      actionHandler = () => {
        if (m.approved) return;
        m.approved = true;
        updateMessageElement(el, m);
        executeApprovedPlan();
      };
    } else {
      actionHtml = `
        <button class="mini primary" data-approve-plan="${escapeHtml(m.id)}" ${m.approved ? "disabled" : ""}>
          ${m.approved ? icons.check : icons.play}
          <span>${m.approved ? "Squad Acionado" : "Aprovar & Executar Squad"}</span>
        </button>`;
      actionHandler = () => {
        if (m.approved) return;
        m.approved = true;
        updateMessageElement(el, m);
        executeApprovedPlan();
      };
    }
    const isAnnotating = !m.approved && planAnnotateMode.has(m.id);
    const anns = planAnnotations.get(m.id) || [];
    const activeLine = planActiveLineDraft.get(m.id) || 0;
    const annotateBtnHtml = !m.approved
      ? `<button type="button" class="mini ${isAnnotating ? "active" : ""}" data-toggle-annotate-plan="${escapeHtml(m.id)}" title="Anotar trechos do plano e devolver feedback estruturado">${icons.editPen}<span>${isAnnotating ? "Fechar anotações" : `Anotar${anns.length > 0 ? ` (${anns.length})` : ""}`}</span></button>`
      : "";

    let bodyHtml = `<div class="msg-body">${renderMarkdownLite(m.text)}</div>`;
    if (isAnnotating) {
      const blocks = splitPlanBlocks(m.text);
      const rowsHtml = blocks.map((b) => {
        const lineAnns = anns.filter((a) => a.line === b.line);
        const chipsHtml = lineAnns.map((a) => `
          <div class="plan-ann-chip">
            <span class="plan-ann-chip-text">${escapeHtml(a.comment)}</span>
            <button type="button" class="plan-ann-del" data-del-plan-ann="${escapeHtml(a.id)}" title="Remover anotação">${icons.closeSmall}</button>
          </div>
        `).join("");
        const editorHtml = activeLine === b.line ? `
          <div class="plan-ann-editor">
            <input type="text" class="plan-ann-input" data-plan-ann-input="${b.line}" placeholder="Escreva o ajuste para L${b.line}..." />
            <button type="button" class="mini primary" data-save-plan-ann="${b.line}">Salvar</button>
          </div>
        ` : "";
        return `
          <div class="plan-ann-block">
            <div class="plan-ann-row ${b.isHeading ? "is-heading" : ""}">
              <span class="plan-ann-num">L${b.line}</span>
              <span class="plan-ann-text">${escapeHtml(b.text)}</span>
              <button type="button" class="plan-ann-add" data-add-plan-ann="${b.line}" title="Anotar linha L${b.line}">${icons.plus}</button>
            </div>
            ${chipsHtml}
            ${editorHtml}
          </div>
        `;
      }).join("");
      const footerHtml = anns.length > 0 ? `
        <div class="plan-ann-footer">
          <span class="plan-ann-count">${anns.length} anotação${anns.length === 1 ? "" : "ões"} pronta${anns.length === 1 ? "" : "s"}</span>
          <button type="button" class="mini primary" data-send-plan-feedback="1">${icons.send}<span>Enviar feedback ao Chefe</span></button>
        </div>
      ` : `<div class="plan-ann-footer"><span class="plan-ann-count">Clique em + em qualquer linha para anotar</span></div>`;
      bodyHtml = `<div class="plan-ann-lines">${rowsHtml}</div>${footerHtml}`;
    }

    el.innerHTML = `
      <div style="display:flex;align-items:center;justify-content:space-between;gap:8px;flex-wrap:wrap">
        <span class="msg-badge badge-chief" style="margin-bottom:0">${icons.plan}<span>${escapeHtml(m.label)}</span></span>
        <div style="display:flex;align-items:center;gap:6px;flex-wrap:wrap">
          ${annotateBtnHtml}
          ${actionHtml}
        </div>
      </div>
      ${bodyHtml}
    `;
    el.querySelector("[data-approve-plan]")?.addEventListener("click", () => actionHandler?.());
    el.querySelector("[data-toggle-annotate-plan]")?.addEventListener("click", () => {
      if (planAnnotateMode.has(m.id)) {
        planAnnotateMode.delete(m.id);
        planActiveLineDraft.delete(m.id);
      } else {
        planAnnotateMode.add(m.id);
      }
      updateMessageElement(el, m);
    });
    el.querySelectorAll<HTMLElement>("[data-add-plan-ann]").forEach((btn) => {
      btn.addEventListener("click", () => {
        const line = Number(btn.dataset.addPlanAnn || 0);
        if (!line) return;
        planActiveLineDraft.set(m.id, activeLine === line ? 0 : line);
        updateMessageElement(el, m);
        el.querySelector<HTMLInputElement>(`[data-plan-ann-input="${line}"]`)?.focus();
      });
    });
    el.querySelectorAll<HTMLElement>("[data-save-plan-ann]").forEach((btn) => {
      const saveLine = () => {
        const line = Number(btn.dataset.savePlanAnn || 0);
        const inp = el.querySelector<HTMLInputElement>(`[data-plan-ann-input="${line}"]`);
        const comment = (inp?.value || "").trim();
        if (!line || !comment) return;
        const blk = splitPlanBlocks(m.text).find((x) => x.line === line);
        const list = [...(planAnnotations.get(m.id) || [])];
        list.push({ id: `pa-${Date.now()}-${Math.random().toString(36).slice(2, 6)}`, line, quote: blk?.text || "", comment });
        planAnnotations.set(m.id, list);
        planActiveLineDraft.delete(m.id);
        updateMessageElement(el, m);
      };
      btn.addEventListener("click", saveLine);
      const line = Number(btn.dataset.savePlanAnn || 0);
      el.querySelector<HTMLInputElement>(`[data-plan-ann-input="${line}"]`)?.addEventListener("keydown", (ev) => {
        if (ev.key === "Enter") {
          ev.preventDefault();
          saveLine();
        } else if (ev.key === "Escape") {
          planActiveLineDraft.delete(m.id);
          updateMessageElement(el, m);
        }
      });
    });
    el.querySelectorAll<HTMLElement>("[data-del-plan-ann]").forEach((btn) => {
      btn.addEventListener("click", () => {
        const id = btn.dataset.delPlanAnn || "";
        const next = (planAnnotations.get(m.id) || []).filter((a) => a.id !== id);
        if (next.length > 0) planAnnotations.set(m.id, next);
        else planAnnotations.delete(m.id);
        updateMessageElement(el, m);
      });
    });
    el.querySelector("[data-send-plan-feedback]")?.addEventListener("click", () => {
      const feedback = formatPlanAnnotationsFeedback(planAnnotations.get(m.id) || []);
      if (!feedback) return;
      planAnnotations.delete(m.id);
      planAnnotateMode.delete(m.id);
      planActiveLineDraft.delete(m.id);
      updateMessageElement(el, m);
      void sendToChief(feedback, state.runMode === "plan:sdd" ? "plan:sdd" : "plan");
    });
    return;
  }

  if (m.kind === "approval") {
    el.className = "msg-card role-plan";
    const done = !!m.resolved;
    el.innerHTML = `
      <div style="display:flex;align-items:center;justify-content:space-between;gap:8px;flex-wrap:wrap">
        <span class="msg-badge badge-chief" style="margin-bottom:0">${icons.bolt}<span>${escapeHtml(m.label)}</span></span>
        <div style="display:flex;gap:6px">
          <button class="mini primary" data-approve-gate="1" ${done ? "disabled" : ""}>
            ${icons.check}
            <span>${m.resolved === "approved" ? "Autorizado" : "Autorizar"}</span>
          </button>
          <button class="mini danger" data-deny-gate="1" ${done ? "disabled" : ""}>
            <span>${m.resolved === "denied" ? "Negado" : "Negar"}</span>
          </button>
        </div>
      </div>
      <div class="msg-body">${escapeHtml(m.text)}</div>
    `;
    const lane = activeLane();
    const targetId = m.approvalId || lane?.id || "";
    el.querySelector("[data-approve-gate]")?.addEventListener("click", async () => {
      if (m.resolved || !targetId) return;
      m.resolved = "approved";
      updateMessageElement(el, m);
      await api()?.RespondApproval(targetId, true);
    });
    el.querySelector("[data-deny-gate]")?.addEventListener("click", async () => {
      if (m.resolved || !targetId) return;
      m.resolved = "denied";
      updateMessageElement(el, m);
      await api()?.RespondApproval(targetId, false);
    });
    return;
  }

  if (m.kind === "handoff") {
    el.className = "handoff-card";
    el.innerHTML = `
      <details open>
        <summary>${icons.team}<span>${escapeHtml(m.label)}</span></summary>
        <div class="handoff-body">${renderMarkdownLite(m.text)}</div>
      </details>
    `;
    return;
  }

  if (m.kind === "diff") {
    const items = m.diffItems || [];
    el.innerHTML = `
      <div style="display:flex;align-items:center;justify-content:space-between;gap:8px">
        <span class="msg-badge badge-tool">${icons.gitSmall}<span>${escapeHtml(m.label)}</span></span>
        <div style="display:flex;gap:5px">
          <button class="mini primary" data-chat-commit="1">${icons.commit}<span>Commitar</span></button>
          <button class="mini danger" data-chat-discard="1">${icons.trash}<span>Descartar</span></button>
        </div>
      </div>
      <div class="diff-summary-files">
        ${items.map((it) => `
          <span class="diff-chip-group">
            <button class="diff-chip-btn" data-chat-review-file="${escapeHtml(it.path)}" title="Abrir ${escapeHtml(it.path)} no editor com revisão bloco a bloco (Aceitar/Rejeitar)">
              <span>${escapeHtml(it.path)}</span>
              <span style="color:var(--green)">+${it.added}</span>
              <span style="color:var(--red)">-${it.removed}</span>
            </button>
            <button class="diff-chip-split" data-chat-diff-file="${escapeHtml(it.path)}" title="Abrir diff lado a lado">Diff</button>
          </span>
        `).join("")}
      </div>
    `;
    el.querySelectorAll("[data-chat-review-file]").forEach((btn) => {
      btn.addEventListener("click", () => {
        const p = (btn as HTMLElement).dataset.chatReviewFile!;
        const name = p.split("/").pop() || p;
        state.inlineReviewEnabled = true;
        void openFileInEditor(p, name);
      });
    });
    el.querySelectorAll("[data-chat-diff-file]").forEach((btn) => {
      btn.addEventListener("click", () => {
        const p = (btn as HTMLElement).dataset.chatDiffFile!;
        const found = state.diffs.find((d) => d.path === p);
        if (found) openDiffInEditor(found);
      });
    });
    el.querySelector("[data-chat-commit]")?.addEventListener("click", async () => {
      if (!state.project) return;
      try {
        const msg = await api()?.CommitChanges(state.project.root, state.commitMsgInput || "feat: entrega HiveMind IDE", false);
        if (msg) setStatus(msg);
        refreshDiffs();
      } catch (err: any) {
        toastError("criar o commit das alterações", err);
      }
    });
    el.querySelector("[data-chat-discard]")?.addEventListener("click", () => {
      promptDiscardChanges();
    });
    return;
  }

  const laneNow = activeLane();
  const streamOpen = Boolean(laneNow?.running && laneNow.messages[laneNow.messages.length - 1]?.id === m.id);
  const bodyHtml = m.kind === "chief"
    ? renderAssistantBody(sanitizedMessageText(m), streamOpen, m.id)
    : m.kind === "system"
      ? renderMarkdownLite(m.text)
      : m.kind === "error"
        ? renderRunErrorBody(m.text)
        : escapeHtml(m.text);
  const badgeHtml = m.kind === "chief"
    ? chiefBadgeHtml(m)
    : `<span class="msg-badge badge-${m.kind}">${escapeHtml(m.label)}</span>`;
  const validImages = (m.images || []).map(safeImageSrc).filter(Boolean);
  const imgsHtml = validImages.length > 0
    ? `<div class="msg-images">${validImages.map((src) => `<img src="${escapeHtml(src)}" data-preview-img="${escapeHtml(src)}" alt="anexo" />`).join("")}</div>`
    : "";
  const tokHtml = m.kind === "chief" && m.tokens && m.tokens > 0
    ? `<div class="msg-tok-footer">${icons.bolt}<span>${exactTokens(m.tokens)} tokens</span></div>`
    : "";
  el.innerHTML = `
    ${badgeHtml}
    <div class="msg-body">${bodyHtml}</div>
    ${imgsHtml}
    ${tokHtml}
  `;
  el.querySelectorAll<HTMLButtonElement>("[data-run-error-action]").forEach((btn) => {
    btn.addEventListener("click", () => runErrorAction(btn.dataset.runErrorAction as RunErrorAction));
  });
  el.querySelectorAll("[data-preview-img]").forEach((imgEl) => {
    imgEl.addEventListener("click", () => {
      state.imagePreviewUrl = (imgEl as HTMLElement).dataset.previewImg || "";
      renderModalLayer();
    });
  });

  const bindPreviewImg = (imgEl: HTMLElement) => {
    imgEl.addEventListener("click", () => {
      state.imagePreviewUrl = imgEl.dataset.previewImg || "";
      renderModalLayer();
    });
  };

  el.querySelectorAll<HTMLElement>("[data-local-img]").forEach((fig) => {
    const rawPath = fig.dataset.localImg || "";
    const alt = fig.dataset.imgAlt || "imagem";
    if (!rawPath) return;
    const renderImg = (dataUri: string) => {
      const safe = safeImageSrc(dataUri);
      if (!safe) {
        fig.innerHTML = `<div class="md-img-err">Imagem indisponível: ${escapeHtml(rawPath)}</div>`;
        return;
      }
      fig.removeAttribute("data-local-img");
      fig.innerHTML = `<img class="md-inline-img" src="${escapeHtml(safe)}" data-preview-img="${escapeHtml(safe)}" alt="${escapeHtml(alt)}" />`;
      const img = fig.querySelector<HTMLElement>("[data-preview-img]");
      if (img) bindPreviewImg(img);
    };
    const cached = localMediaCache.peek(`${state.project?.root || ""}|${rawPath}`);
    if (cached) {
      renderImg(cached);
      return;
    }
    void loadLocalMedia(rawPath)?.then((uri) => {
      // A figura pode ter sido trocada por um re-render enquanto a leitura corria.
      if (fig.isConnected) renderImg(uri);
    });
  });

  el.querySelectorAll<HTMLElement>("[data-open-img]").forEach((btn) => {
    btn.addEventListener("click", async () => {
      const rawPath = btn.dataset.openImg || "";
      if (!rawPath) return;
      try {
        const uri = (await loadLocalMedia(rawPath)) || "";
        const safe = safeImageSrc(uri);
        if (!safe) {
          toastError("abrir a imagem", "formato ou caminho inválido");
          return;
        }
        state.imagePreviewUrl = safe;
        renderModalLayer();
      } catch (err) {
        toastError("abrir a imagem", err);
      }
    });
  });

  el.querySelectorAll<HTMLElement>("[data-open-pdf]").forEach((btn) => {
    btn.addEventListener("click", async () => {
      const rawPath = btn.dataset.openPdf || "";
      if (!rawPath) return;
      try {
        await api()?.OpenLocalFile?.(state.project?.root || "", rawPath);
      } catch (err) {
        toastError("abrir o PDF", err);
      }
    });
  });

  el.querySelectorAll<HTMLElement>("[data-open-file]").forEach((btn) => {
    btn.addEventListener("click", () => {
      const rawHref = btn.dataset.openFile || "";
      if (!rawHref) return;
      const { path, line } = parseLocalHref(rawHref);
      const normWs = (state.project?.root || "").replace(/\\/g, "/").replace(/\/+$/, "");
      const normPath = path.replace(/\\/g, "/");
      let rel = normPath;
      if (normWs && normPath.toLowerCase().startsWith(`${normWs.toLowerCase()}/`)) {
        rel = normPath.slice(normWs.length + 1);
      }
      const name = rel.split("/").pop() || rel;
      void openFileInEditor(rel, name, line);
    });
  });
}

function syncTimelineContainer(box: HTMLElement, lane: TeamLane) {
  const items = groupConversationItems(lane.messages, lane.running);
  if (items.length > 0) {
    box.querySelector(".chat-empty-state")?.remove();
  }
  const existingByKey = new Map<string, HTMLElement>();
  Array.from(box.children).forEach((child) => {
    const el = child as HTMLElement;
    if (el.dataset.tlKey) existingByKey.set(el.dataset.tlKey, el);
  });
  const desiredKeys = new Set<string>();
  items.forEach((item, idx) => {
    const key = item.kind === "activity" ? `act:${item.id}` : `msg:${item.message.id}`;
    desiredKeys.add(key);
    let el = existingByKey.get(key);
    if (!el) {
      el = item.kind === "activity"
        ? createActivityGroupElement(item.id, item.messages, item.active)
        : createMessageElement(item.message);
      el.dataset.tlKey = key;
    } else if (item.kind === "activity") {
      updateActivityGroupElement(el, item.id, item.messages, item.active);
    } else {
      updateMessageElement(el, item.message);
    }
    const curAtIdx = box.children[idx] as HTMLElement | undefined;
    if (curAtIdx !== el) {
      box.insertBefore(el, curAtIdx ?? null);
    }
  });
  Array.from(box.children).forEach((child) => {
    const el = child as HTMLElement;
    if (el.classList.contains("chat-empty-state")) return;
    const key = el.dataset.tlKey || "";
    if (!desiredKeys.has(key)) el.remove();
  });
}

function syncMessagesContainer(box: HTMLElement, lane: TeamLane) {
  syncTimelineContainer(box, lane);
}

export function rebuildChatMessagesFull() {
  const splitBoxes = document.querySelectorAll<HTMLElement>("[data-split-lane-id]");
  if (splitBoxes.length > 0) {
    splitBoxes.forEach((sb) => {
      const targetLane = state.lanes.find((l) => l.id === sb.dataset.splitLaneId);
      if (!targetLane) return;
      sb.innerHTML = "";
      if (targetLane.messages.length === 0) {
        sb.innerHTML = `<div class="chat-empty-state dim" style="padding:18px">Aguardando mensagens desta lane…</div>`;
        return;
      }
      syncTimelineContainer(sb, targetLane);
    });
  }

  const box = document.getElementById("chat-messages");
  const lane = activeLane();
  if (!box || !lane) return;
  box.innerHTML = "";
  if (lane.messages.length === 0) {
    const empty = document.createElement("div");
    empty.className = "chat-empty-state";
    const starters = [
      { label: "Explicar a arquitetura do projeto", prompt: "Faça um resumo prático da arquitetura deste projeto e dos arquivos principais." },
      { label: "Revisar alterações e achar bugs", prompt: "Revise as alterações atuais do Git e aponte possíveis bugs ou melhorias." },
      { label: "Planejar uma nova funcionalidade", prompt: "Quero planejar uma nova funcionalidade antes de codar: " },
    ];
    empty.innerHTML = `
      <div class="chat-empty-icon">${icons.brandHero}</div>
      <div class="chat-empty-title">Como a equipe pode ajudar?</div>
      <div class="chat-connect-ai" id="chat-connect-ai" ${hasNoConnectedAI() ? "" : "hidden"}>
        <div class="run-error-title">Nenhuma IA conectada</div>
        <div class="chat-empty-sub">Conecte uma conta ou chave para a equipe responder.</div>
        <button type="button" class="mini primary" id="btn-chat-connect-ai">${icons.cloud}<span>Conectar IA</span></button>
      </div>
      <div class="chat-empty-sub">Descreva o objetivo, cole um print ou escolha um ponto de partida:</div>
      <div class="chat-starters">
        ${starters.map((s) => `<button type="button" class="chat-starter-btn" data-starter-prompt="${escapeHtml(s.prompt)}">${icons.sparkle}<span>${escapeHtml(s.label)}</span></button>`).join("")}
      </div>
    `;
    empty.querySelector("#btn-chat-connect-ai")?.addEventListener("click", () => runErrorAction("connect-ai"));
    empty.querySelectorAll<HTMLButtonElement>("[data-starter-prompt]").forEach((btn) => {
      btn.addEventListener("click", () => {
        const prompt = btn.dataset.starterPrompt || "";
        state.draftObjective = prompt;
        const input = document.getElementById("chat-input") as HTMLTextAreaElement | null;
        if (input) {
          input.value = prompt;
          autoResizeTextarea(input);
          input.focus();
          input.selectionStart = input.selectionEnd = prompt.length;
        }
      });
    });
    box.appendChild(empty);
    return;
  }
  syncTimelineContainer(box, lane);
  renderChatApprovalDock();
  scrollChatIfAuto();
}

export function scheduleChatFlush() {
  if (chatFlushRaf) return;
  chatFlushRaf = requestAnimationFrame(() => {
    chatFlushRaf = 0;
    flushChatUpdates();
  });
}

export function flushChatUpdates() {
  const splitBoxes = document.querySelectorAll<HTMLElement>("[data-split-lane-id]");
  if (splitBoxes.length > 0) {
    splitBoxes.forEach((sb) => {
      const targetLane = state.lanes.find((l) => l.id === sb.dataset.splitLaneId);
      if (targetLane) syncMessagesContainer(sb, targetLane);
    });
  }
  const box = document.getElementById("chat-messages");
  const lane = activeLane();
  if (box && lane) {
    syncMessagesContainer(box, lane);
  } else if (splitBoxes.length === 0) {
    return;
  }
  renderLaneBarOnly();
  renderPipelineBar();
  const timerSlot = document.getElementById("chat-run-timer-slot");
  if (timerSlot) {
    const timerKey = `${lane?.running ? 1 : 0}|${lane?.runStartedAt || 0}|${lane?.lastRunDurationMs || 0}`;
    if (timerSlot.dataset.timerKey !== timerKey) {
      timerSlot.dataset.timerKey = timerKey;
      timerSlot.innerHTML = renderChatRunTimerHtml(lane);
    }
  }
  renderTokenBar();
  // syncComposerButtons já atualiza o dock de aprovações.
  syncComposerButtons();
  scrollChatIfAuto();
}

export function syncComposerButtons() {
  const lane = activeLane();
  const running = Boolean(lane?.running);
  const cancelBtn = document.getElementById("btn-cancel-run") as HTMLButtonElement | null;
  const sendBtn = document.getElementById("btn-send-run") as HTMLButtonElement | null;
  const chatInput = document.getElementById("chat-input") as HTMLTextAreaElement | null;
  if (cancelBtn) {
    cancelBtn.disabled = !running;
    cancelBtn.style.display = running ? "" : "none";
  }
  if (sendBtn) {
    sendBtn.disabled = false;
    // Roda a cada frame do streaming: só troca o conteúdo quando o estado muda.
    setHtmlIfChanged(sendBtn, running
      ? `${icons.send}<span>Orientar ao Vivo</span>`
      : `${icons.send}<span>Enviar</span>`);
    const sendTitle = running
      ? "Envia direcionamento em tempo real para a Mesa Redonda (Chefe, Dev e QA) sem interromper a execução"
      : "Enviar tarefa para a equipe (Enter)";
    if (sendBtn.title !== sendTitle) sendBtn.title = sendTitle;
  }
  if (chatInput) {
    const placeholder = running
      ? "Mesa Redonda ao vivo… digite para orientar o Dev/Chefe em tempo real (ex.: 'mexa no arquivo X'), ou clique em Parar"
      : "Descreva a tarefa para a equipe… (Ctrl+V cola print, Ctrl+L envia seleção, @arquivo, /ajuda)";
    if (chatInput.placeholder !== placeholder) chatInput.placeholder = placeholder;
  }
  renderChatApprovalDock();
}

export function renderChatApprovalDock() {
  const dock = document.getElementById("chat-approval-dock");
  const lane = activeLane();
  if (!dock || !lane) return;

  const pendingApprovals = lane.messages.filter((m) => m.kind === "approval" && !m.resolved);
  const pendingPlans = lane.messages.filter((m) => m.kind === "plan" && !m.approved);

  if (pendingApprovals.length === 0 && pendingPlans.length === 0) {
    dock.hidden = true;
    setHtmlIfChanged(dock, "");
    return;
  }

  const parts: string[] = [];

  for (const m of pendingApprovals) {
    const targetId = m.approvalId || lane.id || "";
    const detail = (m.text || m.toolName || "Confirmação solicitada antes de continuar.").trim();
    parts.push(`
      <div class="chat-approval-dock-row" data-dock-msg="${escapeHtml(m.id)}">
        <div class="chat-approval-dock-info">
          <span class="chat-approval-dock-pill">${icons.bolt}<span>Aprovação pendente</span></span>
          <span class="chat-approval-dock-title">${escapeHtml(m.label || "Permissão Solicitada")}</span>
          <span class="chat-approval-dock-detail">${escapeHtml(detail)}</span>
        </div>
        <div class="chat-approval-dock-actions">
          <button type="button" class="mini primary" data-dock-approve="${escapeHtml(m.id)}" data-dock-target="${escapeHtml(targetId)}">
            ${icons.check}<span>Autorizar</span>
          </button>
          <button type="button" class="mini danger" data-dock-deny="${escapeHtml(m.id)}" data-dock-target="${escapeHtml(targetId)}">
            <span>Negar</span>
          </button>
        </div>
      </div>
    `);
  }

  for (const m of pendingPlans) {
    const actionLabel =
      m.gate === "docs"
        ? "Aprovar Docs & Criar Tasks no Jira"
        : m.gate === "jira"
          ? "Aprovar Backlog & Disparar Squad"
          : "Aprovar & Executar Squad";
    parts.push(`
      <div class="chat-approval-dock-row" data-dock-msg="${escapeHtml(m.id)}">
        <div class="chat-approval-dock-info">
          <span class="chat-approval-dock-pill">${icons.plan}<span>Aprovação de etapa</span></span>
          <span class="chat-approval-dock-title">${escapeHtml(m.label || "Plano pronto para aprovação")}</span>
        </div>
        <div class="chat-approval-dock-actions">
          <button type="button" class="mini primary" data-dock-plan="${escapeHtml(m.id)}">
            ${icons.play}<span>${escapeHtml(actionLabel)}</span>
          </button>
        </div>
      </div>
    `);
  }

  dock.hidden = false;
  // Mesmo conteúdo da última escrita (comum a cada frame do streaming): mantém
  // os botões existentes, senão um clique em "Autorizar" podia cair entre a
  // troca do botão e o mouseup e se perder. A lane entra na assinatura porque
  // os handlers abaixo a capturam.
  if (!setHtmlIfChanged(dock, parts.join(""), lane.id)) return;

  const syncInlineCard = (msgId: string) => {
    const msg = lane.messages.find((x) => x.id === msgId);
    if (!msg) return;
    const card = document.querySelector<HTMLElement>(`#chat-messages [data-msg-id="${CSS.escape(msgId)}"]`);
    if (card) updateMessageElement(card, msg);
  };

  dock.querySelectorAll<HTMLElement>("[data-dock-approve]").forEach((btn) => {
    btn.addEventListener("click", async () => {
      const msgId = btn.dataset.dockApprove || "";
      const targetId = btn.dataset.dockTarget || "";
      const msg = lane.messages.find((x) => x.id === msgId);
      if (!msg || msg.resolved || !targetId) return;
      msg.resolved = "approved";
      syncInlineCard(msgId);
      renderChatApprovalDock();
      await api()?.RespondApproval(targetId, true);
    });
  });

  dock.querySelectorAll<HTMLElement>("[data-dock-deny]").forEach((btn) => {
    btn.addEventListener("click", async () => {
      const msgId = btn.dataset.dockDeny || "";
      const targetId = btn.dataset.dockTarget || "";
      const msg = lane.messages.find((x) => x.id === msgId);
      if (!msg || msg.resolved || !targetId) return;
      msg.resolved = "denied";
      syncInlineCard(msgId);
      renderChatApprovalDock();
      await api()?.RespondApproval(targetId, false);
    });
  });

  dock.querySelectorAll<HTMLElement>("[data-dock-plan]").forEach((btn) => {
    btn.addEventListener("click", () => {
      const msgId = btn.dataset.dockPlan || "";
      const msg = lane.messages.find((x) => x.id === msgId);
      if (!msg || msg.approved) return;
      msg.approved = true;
      syncInlineCard(msgId);
      renderChatApprovalDock();
      if (msg.gate === "docs") {
        void sendToChief(
          "Gate 1 aprovado: Docs & Arquitetura SDD aprovados. Crie agora o backlog no Jira (Epics, Tasks e Subtasks) espelhando specs/05-tarefas.md, grave as chaves de volta na spec e registre as ondas com delegate_to_squad. Pare no Gate 2.",
          "plan:sdd-jira",
        );
      } else {
        executeApprovedPlan();
      }
    });
  });
}

export function syncScrollBottomBtn() {
  const box = document.getElementById("chat-messages");
  const btn = document.getElementById("btn-chat-scroll-bottom");
  const lane = activeLane();
  if (!box || !btn || !lane) return;
  const distFromBottom = box.scrollHeight - box.scrollTop - box.clientHeight;
  btn.style.display = distFromBottom > 48 ? "flex" : "none";
}

export function scrollChatIfAuto() {
  const box = document.getElementById("chat-messages");
  const lane = activeLane();
  if (box && lane?.autoScroll) {
    box.scrollTop = box.scrollHeight;
  }
  syncScrollBottomBtn();
}

export function renderMentionPopup() {
  const pop = document.getElementById("mention-popup");
  if (!pop) return;
  if (state.mentionResults.length === 0) {
    pop.style.display = "none";
    pop.innerHTML = "";
    return;
  }
  pop.style.display = "block";
  pop.innerHTML = state.mentionResults
    .map((f) => `<button class="dropdown-item" data-mention="${escapeHtml(f)}">@${escapeHtml(f)}</button>`)
    .join("");
  pop.querySelectorAll("[data-mention]").forEach((el) => {
    el.addEventListener("click", () => {
      const f = (el as HTMLElement).dataset.mention!;
      state.draftObjective = state.draftObjective.replace(/@([^\s@]*)$/, `@${f} `);
      state.mentionResults = [];
      const chatInput = document.getElementById("chat-input") as HTMLTextAreaElement | null;
      if (chatInput) {
        chatInput.value = state.draftObjective;
        autoResizeTextarea(chatInput);
        chatInput.focus();
      }
      renderMentionPopup();
    });
  });
}

const dropBoundPanes = new WeakSet<HTMLElement>();

export function bindRightStaticEvents() {
  document.getElementById("btn-chat-actions")?.addEventListener("click", (e) => {
    e.stopPropagation();
    state.chatActionsOpen = !state.chatActionsOpen;
    const menu = document.getElementById("chat-actions-menu");
    if (menu) menu.hidden = !state.chatActionsOpen;
    (e.currentTarget as HTMLElement).setAttribute("aria-expanded", state.chatActionsOpen ? "true" : "false");
  });
  document.getElementById("btn-composer-tools")?.addEventListener("click", (e) => {
    e.stopPropagation();
    state.composerToolsOpen = !state.composerToolsOpen;
    const menu = document.getElementById("composer-tools-menu");
    if (menu) menu.hidden = !state.composerToolsOpen;
    document.querySelector(".composer-tools")?.classList.toggle("open", state.composerToolsOpen);
    (e.currentTarget as HTMLElement).setAttribute("aria-expanded", state.composerToolsOpen ? "true" : "false");
  });
  document.getElementById("btn-lane-mode-chat")?.addEventListener("click", () => {
    const lane = activeLane();
    if (lane && lane.viewMode !== "chat") {
      lane.viewMode = "chat";
      renderRightPane();
    }
  });
  document.getElementById("btn-lane-mode-pty")?.addEventListener("click", () => {
    const lane = activeLane();
    if (lane && lane.viewMode !== "pty") {
      lane.viewMode = "pty";
      renderRightPane();
    }
  });
  document.getElementById("btn-open-sessions-bar")?.addEventListener("click", () => {
    openSidebarView("sessions");
    refreshSessions();
  });
  document.getElementById("btn-expand-chat")?.addEventListener("click", () => {
    toggleChatExpanded();
  });

  const openParallelLane = () => {
    const lane = activeLane();
    const teams = state.project?.teamConfig?.teams || [];
    const used = new Set(state.lanes.map((l) => l.teamName));
    const next = teams.find((t) => !used.has(t.name))?.name || lane?.teamName || "principal";
    const created = createLane(next);
    state.lanes.push(created);
    state.activeLaneId = created.id;
    state.chatActionsOpen = false;
    const actionsMenu = document.getElementById("chat-actions-menu");
    if (actionsMenu) actionsMenu.hidden = true;
    renderLaneBarOnly();
    renderPipelineBar();
    renderTokenBar();
    rebuildChatMessagesFull();
    syncComposerButtons();
    updateStatusBar();
    updateMissionBoardIfOpen();
    if (state.sidebarView === "team" && state.showLeftSidebar) renderLeftSidebar();
  };
  document.getElementById("btn-add-lane")?.addEventListener("click", openParallelLane);
  document.getElementById("btn-add-lane-inline")?.addEventListener("click", openParallelLane);

  document.getElementById("btn-toggle-split-lanes")?.addEventListener("click", () => {
    const lane = activeLane();
    if (state.splitLaneIds.length < 2 && state.lanes.length < 2) {
      const teams = state.project?.teamConfig?.teams || [];
      const nextTeam = teams.find((t) => t.name !== lane?.teamName)?.name || lane?.teamName || "principal";
      state.lanes.push(createLane(nextTeam));
    }
    state.splitLaneIds = toggleSplitLanes(state.lanes, state.activeLaneId, state.splitLaneIds);
    renderRightPane();
    updateStatusBar();
  });

  document.getElementById("btn-design-mode")?.addEventListener("click", () => {
    state.designMode.open = !state.designMode.open;
    refreshDesignModeUI();
    if (state.designMode.open) {
      void loadDesignModePages(refreshDesignModeUI);
    }
  });

  document.getElementById("btn-new-session")?.addEventListener("click", () => {
    const lane = activeLane();
    if (!lane || lane.running) return;
    lane.sessionId = "";
    lane.turnInTokens = 0;
    lane.turnOutTokens = 0;
    lane.turnTotalTokens = 0;
    lane.sessionInTokens = 0;
    lane.sessionOutTokens = 0;
    lane.sessionTotalTokens = 0;
    lane.turnCostMicroUsd = 0;
    lane.sessionCostMicroUsd = 0;
    lane.costByRole = {};
    lane.agents = buildAgentRuntimes(lane.teamName);
    lane.messages = [];
    rebuildChatMessagesFull();
    renderTokenBar();
    renderLaneBarOnly();
    updateStatusBar();
    updateMissionBoardIfOpen();
    if ((state.sidebarView === "team" || state.sidebarView === "sessions") && state.showLeftSidebar) {
      renderLeftSidebar();
    }
  });

  const chatBox = document.getElementById("chat-messages");
  chatBox?.addEventListener("scroll", () => {
    const lane = activeLane();
    if (!lane || !chatBox) return;
    lane.autoScroll = chatBox.scrollHeight - chatBox.scrollTop - chatBox.clientHeight < 28;
    syncScrollBottomBtn();
  });
  document.getElementById("btn-chat-scroll-bottom")?.addEventListener("click", () => {
    const lane = activeLane();
    const box = document.getElementById("chat-messages");
    if (!lane || !box) return;
    lane.autoScroll = true;
    box.scrollTo({ top: box.scrollHeight, behavior: "smooth" });
    syncScrollBottomBtn();
  });
  chatBox?.addEventListener("click", (e) => {
    const fileBtn = (e.target as HTMLElement)?.closest<HTMLButtonElement>("[data-open-chat-file]");
    if (fileBtn) {
      e.preventDefault();
      e.stopPropagation();
      const rel = fileBtn.dataset.openChatFile || "";
      if (rel) {
        const name = rel.split("/").pop() || rel;
        void openFileInEditor(rel, name);
      }
      return;
    }
    const target = (e.target as HTMLElement)?.closest<HTMLButtonElement>("[data-copy-code]");
    if (!target) return;
    const wrap = target.closest(".md-code-wrap");
    const codeText = wrap?.querySelector("code")?.textContent ?? "";
    if (!codeText) return;
    navigator.clipboard?.writeText(codeText).then(() => {
      const prev = target.textContent;
      target.textContent = "Copiado!";
      window.setTimeout(() => {
        target.textContent = prev || "Copiar";
      }, 1400);
    }).catch(() => {});
  });

  const chatInput = document.getElementById("chat-input") as HTMLTextAreaElement | null;
  chatInput?.addEventListener("input", () => {
    state.draftObjective = chatInput.value;
    autoResizeTextarea(chatInput);
    const m = state.draftObjective.match(/@([^\s@]*)$/);
    if (mentionTimer) window.clearTimeout(mentionTimer);
    // Qualquer digitação torna obsoleta a busca de @menção que ainda está em voo.
    mentionSearchSeq.invalidate();
    if (m && state.project) {
      const q = m[1];
      const root = state.project.root;
      mentionTimer = window.setTimeout(async () => {
        const token = mentionSearchSeq.next();
        const res = await api()?.SearchFiles(root, q);
        if (!mentionSearchSeq.isCurrent(token) || state.project?.root !== root) return;
        state.mentionResults = res || [];
        renderMentionPopup();
      }, 80);
    } else if (state.mentionResults.length > 0) {
      state.mentionResults = [];
      renderMentionPopup();
    }
  });
  chatInput?.addEventListener("keydown", (e) => {
    if (e.key === "Enter" && !e.shiftKey) {
      e.preventDefault();
      sendToChief();
    }
  });
  chatInput?.addEventListener("paste", (e) => {
    const items = e.clipboardData?.items;
    if (!items) return;
    const imgFiles: File[] = [];
    for (let i = 0; i < items.length; i++) {
      if (items[i].type.startsWith("image/")) {
        const f = items[i].getAsFile();
        if (f) imgFiles.push(f);
      }
    }
    if (imgFiles.length > 0) {
      e.preventDefault();
      attachImageFiles(imgFiles);
    }
  });

  const fileInput = document.getElementById("chat-image-input") as HTMLInputElement | null;
  document.getElementById("btn-attach-image")?.addEventListener("click", () => fileInput?.click());
  fileInput?.addEventListener("change", () => {
    if (fileInput.files && fileInput.files.length > 0) {
      attachImageFiles(fileInput.files);
      fileInput.value = "";
    }
  });

  // O <aside id="right-pane"> é persistente (criado uma vez no mountShell) e
  // esta função roda a cada renderRightPane: os listeners de drag&drop entram
  // uma única vez por elemento, senão um drop anexaria a imagem N vezes.
  const rightPane = document.getElementById("right-pane");
  if (rightPane && !dropBoundPanes.has(rightPane)) {
    dropBoundPanes.add(rightPane);
    rightPane.addEventListener("dragover", (e) => {
      e.preventDefault();
      rightPane.classList.add("drag-over");
    });
    rightPane.addEventListener("dragleave", () => {
      rightPane.classList.remove("drag-over");
    });
    rightPane.addEventListener("drop", (e) => {
      e.preventDefault();
      rightPane.classList.remove("drag-over");
      if (e.dataTransfer?.files && e.dataTransfer.files.length > 0) {
        attachImageFiles(e.dataTransfer.files);
      }
    });
  }

  const jiraInput = document.getElementById("jira-key-input") as HTMLInputElement | null;
  jiraInput?.addEventListener("input", () => {
    state.jiraKeyInput = jiraInput.value;
  });

  document.getElementById("btn-send-run")?.addEventListener("click", () => sendToChief());
  document.getElementById("btn-cancel-run")?.addEventListener("click", () => void cancelActiveLane(false));
}

export async function executeApprovedPlan() {
  const lane = activeLane();
  if (!lane || lane.running) return;
  await sendToChief("Plano aprovado. Prossigam com a implementação paralela e validação de QA conforme o plano registrado.", "squad");
}

export async function sendToChief(overrideText?: string, overrideMode?: RunMode) {
  const lane = activeLane();
  const backend = api();
  if (!lane || !backend || !state.project) return;
  const isOverride = typeof overrideText === "string";
  const rawText = (isOverride ? overrideText : state.draftObjective).trim();
  const dmSel = !isOverride ? state.designMode.selected : null;
  const dmContext = dmSel ? formatDesignModeContext(dmSel) : "";
  const text = dmContext ? (rawText ? `${dmContext}\n\n${rawText}` : dmContext) : rawText;
  const attached = isOverride ? [] : [...state.draftImages];
  const effectiveMode = overrideMode || state.runMode;
  if (!text && attached.length === 0) return;
  if (!isOverride && dmSel) {
    state.designMode.selected = null;
    refreshDesignModeUI();
  }

  if (lane.id === "lane-autoreview") {
    state.gitTab = "flow";
    openSidebarView("git");
    setStatus("A lane auto-review é exclusiva da automação. Escolha um PR no Fluxo e use Revisar c/ Equipe.");
    return;
  }

  if (lane.running) {
    // Se a execução já está rodando e o usuário enviou um texto de orientação sem anexos,
    // injeta o direcionamento ao vivo na Mesa Redonda (SteerRun) sem matar o trabalho atual do Dev!
    if (text && attached.length === 0 && typeof (backend as any).SteerRun === "function") {
      try {
        const steered = await (backend as any).SteerRun(lane.id, text);
        if (steered) {
          const chatInputLive = document.getElementById("chat-input") as HTMLTextAreaElement | null;
          lane.messages.push({
            id: `usr-${Date.now()}`,
            kind: "user",
            label: "Usuário · Mesa Redonda ao Vivo",
            text,
          });
          if (!isOverride) {
            state.draftObjective = "";
            state.mentionResults = [];
            if (chatInputLive) {
              chatInputLive.value = "";
              autoResizeTextarea(chatInputLive);
            }
            renderMentionPopup();
          }
          setStatus("Direcionamento enviado ao vivo para a Mesa Redonda.");
          flushChatUpdates();
          return;
        }
      } catch {
        // Fallback para redirecionamento tradicional caso a execução tenha acabado de encerrar
      }
    }
    if (laneRedirecting.has(lane.id)) return;
    laneRedirecting.add(lane.id);
    try {
      await cancelActiveLane(true);
      await waitForLaneIdle(lane.id, 3500);
    } finally {
      laneRedirecting.delete(lane.id);
    }
    if (lane.running) {
      setStatus("Aguardando encerramento da execução anterior…");
      return;
    }
  }

  const chatInput = document.getElementById("chat-input") as HTMLTextAreaElement | null;

  if (!isOverride && text === "/ajuda" && attached.length === 0) {
    lane.messages.push({
      id: `sys-${Date.now()}`,
      kind: "system",
      label: "Sistema",
      text: "Modos & Atalhos:\n- **Auto / Direto / Planejar / Squad** — controle se responde em 1 agente, pede aprovação do plano ou roda todos os Devs em paralelo\n- **Quadro (`Ctrl+Shift+A`)** — painel em tempo real dos agentes + troca rápida de modelo LLM\n- **Memória (`.hivemind/MEMORY.md`)** — contexto persistente compartilhado por todo o time\n- `Ctrl+K` — Paleta de Comandos | `Ctrl+P` — Buscar Arquivo | `Ctrl+Shift+F` — Busca no Código | `Ctrl+L` — Enviar seleção",
    });
    state.draftObjective = "";
    if (chatInput) {
      chatInput.value = "";
      autoResizeTextarea(chatInput);
    }
    flushChatUpdates();
    return;
  }

  lane.messages.push({
    id: `usr-${Date.now()}`,
    kind: "user",
    label: `Usuário · ${runModeLabel(effectiveMode)}`,
    text: text || "(imagem anexada)",
    images: attached.map((x) => x.dataBase64),
  });

  lane.messages.push({
    id: `th-${Date.now()}-${Math.random().toString(36).slice(2, 6)}`,
    kind: "thinking",
    label: "Pensando",
    text: "",
    active: true,
    solo: effectiveMode !== "squad",
    startedAt: Date.now(),
    stepCount: 0,
  });
  ensureThinkingTicker();

  if (!isOverride) {
    state.draftObjective = "";
    state.draftImages = [];
    state.mentionResults = [];
    if (chatInput) {
      chatInput.value = "";
      autoResizeTextarea(chatInput);
    }
    renderComposerImages();
    renderMentionPopup();
  }

  const runProjectId = state.activeProjectId;
  const runProject = state.project;
  const runProjectRoot = runProject.root;
  lane.running = true;
  lane.runStartedAt = Date.now();
  lane.canceledByUser = false;
  lane.stage = effectiveMode === "squad" ? "dev" : "chief";
  lane.doneStages = [];
  lane.turnInTokens = 0;
  lane.turnOutTokens = 0;
  lane.turnTotalTokens = 0;
  lane.turnCachedTokens = 0;
  lane.turnSavedTokens = 0;
  lane.turnCostMicroUsd = 0;
  lane.costByRole = {};
  lane.agents.forEach((a) => {
    a.status = "idle";
    a.tool = "";
  });
  setStatus(`Executando "${lane.teamName}" em modo ${runModeLabel(effectiveMode)}…`);
  renderProjectTabsBar();
  flushChatUpdates();
  updateMissionBoardIfOpen();
  if (state.sidebarView === "team" && state.showLeftSidebar) updateTeamStatusPills();

  try {
    if (lane.conversationKind === "hive" && backend.ResidentStartTurnIn) {
      const hive = await backend.ResidentStartTurnIn(runProjectRoot, "geral", text, lane.sessionId || "");
      if (hive?.sharedSessionId) lane.sessionId = hive.sharedSessionId;
      void syncHiveBinding();
      setStatus("Agent Hive continuou a conversa.");
      return;
    }
    if (!runProject.hasTeam && backend.EnsureTeam) {
      const cfg = await backend.EnsureTeam(runProjectRoot).catch(() => null); // o próprio envio explica o erro
      if (cfg) {
        runProject.teamConfig = cfg;
        runProject.hasTeam = true;
        if (state.project === runProject) {
          lane.agents = buildAgentRuntimes(lane.teamName);
          updateStatusBar();
          updateMissionBoardIfOpen();
        }
      }
    }
    const payloadImgs = attached.map((x) => ({ name: x.name, mimeType: x.mimeType, dataBase64: x.dataBase64 }));
    const res = backend.StartRunWithOptions
      ? await backend.StartRunWithOptions(
          lane.id,
          runProjectRoot,
          lane.teamName,
          text,
          state.jiraKeyInput.trim(),
          lane.sessionId,
          effectiveMode,
          payloadImgs
        )
      : await backend.StartRunWithImages(
          lane.id,
          runProjectRoot,
          lane.teamName,
          text,
          state.jiraKeyInput.trim(),
          lane.sessionId,
          payloadImgs
        );
    const sid = res?.SessionID || res?.sessionID;
    if (sid) lane.sessionId = sid;
    if (!lane.conversationKind) lane.conversationKind = "team";
    void syncHiveBinding();
    setStatus(`Equipe "${lane.teamName}" concluída.`);
  } catch (err: any) {
    const errText = err?.message || String(err);
    const isUserCancel = Boolean(lane.canceledByUser) && /context canceled|canceled/i.test(errText);
    if (!isUserCancel) {
      const prevMsg = lane.messages[lane.messages.length - 1];
      const alreadyShown = prevMsg && prevMsg.kind === "error" && prevMsg.text === errText;
      if (!alreadyShown) {
        lane.messages.push({
          id: `err-${Date.now()}`,
          kind: "error",
          label: "Erro",
          text: errText,
        });
      }
      setStatus("A tarefa não foi concluída.");
      // O erro já aparece na conversa; o aviso flutuante só é útil se ela não estiver à vista.
      const inView = state.showRightAI && state.activeProjectId === runProjectId && activeLane()?.id === lane.id;
      if (!inView) {
        const known = describeRunError(errText);
        toastError("executar a tarefa com a equipe", known ? `${known.title}.` : err);
      }
    }
  } finally {
    lane.running = false;
    lane.canceledByUser = false;
    lane.stage = "";
    stopLaneRunningAgents(lane, "done");
    markToolsDone(lane);
    markThinkingDone(lane);
    notifyLaneIdle(lane.id);
    renderProjectTabsBar();
    await refreshSessions(runProjectRoot);
    if (state.activeProjectId === runProjectId) {
      await refreshExplorerTree();
      await reloadCleanOpenTabs();
      await refreshDiffsAndSummarize(lane);
      flushChatUpdates();
      updateMissionBoardIfOpen();
      if (state.sidebarView === "team" && state.showLeftSidebar) updateTeamStatusPills();
    }
  }
}

export async function cancelActiveLane(forRedirect = false) {
  const lane = activeLane();
  const backend = api();
  if (!lane || !backend || !lane.running) return;
  lane.canceledByUser = true;
  for (const m of lane.messages) {
    if (m.kind === "approval" && !m.resolved) {
      m.resolved = "denied";
    }
  }
  await backend.CancelRun(lane.id);
  stopLaneRunningAgents(lane, "done");
  markToolsDone(lane);
  markThinkingDone(lane);
  lane.messages.push({
    id: `sys-${Date.now()}`,
    kind: "system",
    label: "Sistema",
    text: forRedirect
      ? "Execução anterior interrompida — aplicando nova instrução do usuário."
      : "Execução interrompida pelo usuário.",
  });
  setStatus(forRedirect ? "Redirecionando equipe…" : "Execução interrompida.");
  flushChatUpdates();
}
