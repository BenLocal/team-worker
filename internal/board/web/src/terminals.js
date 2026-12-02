// Conversational view for Codex app-server agents.
// Loads bounded persisted history from transcripts.db and streams live
// structured events (messages, streaming assistant text, collapsible tool
// cards, status updates) over WebSocket.
import { workLabel, activityLabel, protocolLabel } from "./member-work.js";
import { openMemberPrompt } from "./prompt-dialog.js";
import { renderMarkdown } from "./markdown.js";

export const initTerminals = () => Promise.resolve();

const DEFAULT_HISTORY_LIMIT = 120;
const MAX_HISTORY_LIMIT = 1000;
const MAX_RENDERED_ITEMS = 1000;

async function request(path, payload) {
  const response = await fetch(new URL(path, location.href), payload
    ? { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(payload) }
    : { cache: "no-store" });
  const data = await response.json();
  if (!response.ok) throw new Error(data.error || `Request failed (${response.status})`);
  return data;
}

let selected = null;
export function selectCard(card) {
  if (selected === card) return;
  selected?.element.classList.remove("selected");
  selected = card;
  card?.element.classList.add("selected");
}
document.addEventListener("pointerdown", (event) => {
  if (!event.target.closest?.(".term-card")) selectCard(null);
}, { capture: true });

let boardHost = { terminals: true };
export function setBoardHost(h) { boardHost = h || boardHost; }

export function describe(member) {
  const a = member.agent;
  if (!a) return { live: false, log: false, reason: "Not started yet" };
  if (a.backend === "subprocess") {
    return { live: false, log: true, reason: "Background process" };
  }
  if (a.backend !== "app-server") {
    return { live: false, log: true, reason: `Backend '${a.backend}'` };
  }
  if (a.status === "exited" || a.alive === false) {
    return { live: false, log: true, reason: "Offline · showing saved history" };
  }
  if (!boardHost.terminals) {
    return { live: false, log: true, reason: "Read-only · showing saved history" };
  }
  return { live: true, log: true, reason: "" };
}

function formatTime(ts) {
  if (!ts) return "";
  const d = new Date(ts);
  if (Number.isNaN(d.getTime())) return "";
  return d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit" });
}

function parseMeta(raw) {
  if (!raw) return {};
  if (typeof raw === "object") return raw;
  try {
    return JSON.parse(raw) || {};
  } catch {
    return {};
  }
}

function toolSummary(kind, meta) {
  if (kind === "commandExecution") {
    return { badge: "Shell", title: meta.command || "command" };
  }
  if (kind === "fileChange") {
    const paths = Array.isArray(meta.paths) ? meta.paths : [];
    const title = paths.length === 0 ? "file change"
      : paths.length === 1 ? paths[0]
      : `${paths[0]} (+${paths.length - 1} more)`;
    return { badge: "Edit", title };
  }
  if (kind === "mcpToolCall") {
    const title = [meta.server, meta.tool].filter(Boolean).join("/") || "mcp tool";
    return { badge: "MCP", title };
  }
  if (kind === "webSearch") {
    return { badge: "Search", title: meta.query || "web search" };
  }
  if (kind === "imageView" || kind === "imageGeneration") {
    return { badge: "Image", title: meta.path || kind };
  }
  if (kind === "dynamicToolCall" || kind === "collabAgentToolCall" || kind === "functionCallOutput") {
    return { badge: "Tool", title: meta.tool || kind };
  }
  return { badge: kind || "Tool", title: meta.command || meta.tool || meta.path || "" };
}

export class AgentTerminal {
  constructor(team, member, tasks) {
    this.team = team;
    this.member = member;
    this.state = describe(member);
    this.generation = 0;
    this.disposed = false;
    this.retryDelay = 1000;
    this.autoScroll = true;
    this.historyLimit = DEFAULT_HISTORY_LIMIT;
    this.ws = null;
    this.retryTimer = null;
    this.pollTimer = null;
    this.activity = member.agent?.activity || "";
    this.action = member.agent?.action || "";
    this.threadId = "";
    this.itemNodes = new Map(); // itemId -> { el, bodyEl, content, kind, meta, stateEl, live }
    // Keys of rendered messages without an item id, to skip a replayed duplicate.
    this.seenMessages = new Set();
    // Stream events held while the transcript reloads after (re)connecting.
    this.buffered = null;
    this.transcriptSeq = 0;

    this.element = document.createElement("section");
    this.element.className = "term-card conv-card";
    this.element.dataset.agent = member.name;
    this.element.setAttribute("aria-label", `${member.name} conversation`);
    this.element.innerHTML = `
      <div class="term-head">
        <span class="dot" aria-hidden="true"></span>
        <strong class="term-name"></strong>
        <span class="term-role"></span>
        <span class="term-status" role="status"></span>
      </div>
      <div class="conv-meta-strip">
        <span class="term-work"></span>
        <span class="term-activity"></span>
        <span class="term-protocol"></span>
        <span class="term-task"></span>
      </div>
      <div class="term-actions">
        <button type="button" class="prompt">Prompt</button>
        <button type="button" class="more-history">Load more</button>
        <button type="button" class="reconnect">Reconnect</button>
        <button type="button" class="expand">Full screen</button>
      </div>
      <div class="conv-viewport">
        <div class="conv-history-bar">
          <span class="conv-history-label">Loading recent history...</span>
          <span class="conv-thread-id"></span>
        </div>
        <div class="conv-feed" role="log" aria-live="polite"></div>
        <button type="button" class="conv-jump-bottom" hidden>↓ Latest</button>
      </div>
      <form class="conv-composer">
        <textarea class="conv-input" rows="1" placeholder="Send a message to Codex (Enter to send, Shift+Enter for newline)..."></textarea>
        <div class="conv-composer-actions">
          <button type="button" class="conv-stop" hidden>Stop</button>
          <button type="submit" class="conv-send">Send</button>
        </div>
      </form>
      <p class="term-error" role="status"></p>`;

    this.statusEl = this.element.querySelector(".term-status");
    this.error = this.element.querySelector(".term-error");
    this.promptButton = this.element.querySelector(".prompt");
    this.moreButton = this.element.querySelector(".more-history");
    this.viewport = this.element.querySelector(".conv-viewport");
    this.feed = this.element.querySelector(".conv-feed");
    this.historyLabel = this.element.querySelector(".conv-history-label");
    this.threadEl = this.element.querySelector(".conv-thread-id");
    this.jumpBtn = this.element.querySelector(".conv-jump-bottom");
    this.composer = this.element.querySelector(".conv-composer");
    this.inputEl = this.element.querySelector(".conv-input");
    this.sendBtn = this.element.querySelector(".conv-send");
    this.stopBtn = this.element.querySelector(".conv-stop");

    this.element.querySelector(".term-name").textContent = member.name;
    this.promptButton.addEventListener("click", () => openMemberPrompt(this.team, this.member.name, this.member.user, this.promptButton));
    this.element.addEventListener("pointerdown", () => selectCard(this));
    this.element.addEventListener("focusin", () => selectCard(this));
    this.element.querySelector(".reconnect").addEventListener("click", () => {
      if (this.state.live) this.connect();
      else this.loadTranscript();
    });
    this.moreButton.addEventListener("click", () => {
      this.historyLimit = Math.min(MAX_HISTORY_LIMIT, this.historyLimit + 120);
      this.loadTranscript();
    });
    this.element.querySelector(".expand").addEventListener("click", async () => {
      try {
        if (document.fullscreenElement === this.element) await document.exitFullscreen();
        else { selectCard(this); await this.element.requestFullscreen(); }
      } catch (error) {
        this.error.textContent = error.message;
      }
    });
    this.stopBtn.addEventListener("click", () => this.sendCommand({ type: "interrupt" }));
    this.jumpBtn.addEventListener("click", () => {
      this.autoScroll = true;
      this.jumpBtn.hidden = true;
      this.scrollToBottom();
    });

    this.viewport.addEventListener("scroll", () => {
      const gap = this.viewport.scrollHeight - this.viewport.scrollTop - this.viewport.clientHeight;
      this.autoScroll = gap < 40;
      this.jumpBtn.hidden = this.autoScroll;
    });

    this.inputEl.addEventListener("input", () => this.autoSizeInput());
    this.inputEl.addEventListener("keydown", (event) => {
      if (event.key === "Enter" && !event.shiftKey && !event.isComposing) {
        event.preventDefault();
        this.submitMessage();
      }
    });
    this.composer.addEventListener("submit", (event) => {
      event.preventDefault();
      this.submitMessage();
    });

    this.update(member, tasks);
    // A live card loads its transcript once the stream is connected.
    if (this.state.live) this.connect();
    else {
      this.loadTranscript();
      if (this.state.log) this.startPoll();
    }
  }

  autoSizeInput() {
    this.inputEl.style.height = "auto";
    this.inputEl.style.height = Math.min(this.inputEl.scrollHeight, 120) + "px";
  }

  submitMessage() {
    const text = this.inputEl.value.trim();
    if (!text) return;
    if (this.sendCommand({ type: "message", text })) {
      this.inputEl.value = "";
      this.autoSizeInput();
      this.autoScroll = true;
      this.scrollToBottom();
    }
  }

  refit() {
    if (this.autoScroll) this.scrollToBottom();
  }

  scrollToBottom() {
    this.viewport.scrollTop = this.viewport.scrollHeight;
  }

  update(member, tasks) {
    const prev = this.state;
    this.member = member;
    this.state = describe(member);
    const a = member.agent;
    if (a?.activity) this.activity = a.activity;
    this.action = a?.action || "";

    this.syncIndicator(a);
    this.element.querySelector(".term-role").textContent =
      (member.leader ? "leader · " : "") + (member.agentType || "member");
    this.element.querySelector(".term-work").textContent = workLabel(member);
    this.element.querySelector(".term-activity").textContent = activityLabel(member);
    this.element.querySelector(".term-protocol").textContent = protocolLabel(member);
    this.element.querySelector(".term-task").textContent = tasks.length ? "Task: " + tasks.join("; ") : "";

    this.element.classList.toggle("offline", !this.state.live);
    this.composer.hidden = !this.state.live;
    this.stopBtn.hidden = !this.state.live || this.activity !== "working";

    if (this.state.live && !prev.live) {
      this.stopPoll();
      this.connect();
    } else if (!this.state.live && prev.live) {
      this.closeWS();
      this.setStatus(this.state.reason || "offline", "disconnected");
      if (this.state.log) this.startPoll();
    }
  }

  liveStatusText() {
    if (!this.activity) return "live";
    if (this.activity === "working" && this.action) return `working · ${this.action}`;
    return `live · ${this.activity}`;
  }

  syncIndicator(a, aliveOverride) {
    const dot = this.element.querySelector(".dot");
    if (!dot) return;
    const isAlive = aliveOverride !== undefined ? aliveOverride : (a && a.status !== "exited" && a.alive !== false);
    const act = this.activity || a?.activity || "";
    dot.className = "dot " + (!a && aliveOverride === undefined ? "idle" : !isAlive ? "dead"
      : act === "blocked" ? "blocked" : act === "working" ? "working" : "live");
  }

  setStatus(text, state) {
    this.statusEl.textContent = text;
    if (state) this.statusEl.dataset.state = state;
    else delete this.statusEl.dataset.state;
  }

  async loadTranscript() {
    const seq = ++this.transcriptSeq;
    try {
      const data = await request(
        `api/teams/${encodeURIComponent(this.team)}/agents/${encodeURIComponent(this.member.name)}/transcript?limit=${this.historyLimit}`,
      );
      // Only the latest request renders; an older answer may arrive last.
      if (this.disposed || seq !== this.transcriptSeq) return;
      const messages = Array.isArray(data.messages) ? data.messages : [];
      const sessions = Array.isArray(data.sessions) ? data.sessions : [];
      if (sessions.length > 0 && sessions[0].threadId) {
        this.threadId = sessions[0].threadId;
        this.threadEl.textContent = `thread ${this.threadId.slice(0, 12)}`;
      }
      // Items still streaming are not saved yet; keep them across the reload
      // only while the agent is still live.
      const streaming = this.state.live ? [...this.itemNodes].filter(([, node]) => node.live) : [];
      this.feed.replaceChildren();
      this.itemNodes.clear();
      this.seenMessages.clear();

      if (messages.length === 0) {
        const empty = document.createElement("div");
        empty.className = "conv-empty";
        empty.textContent = this.state.live
          ? "Connected. Waiting for conversation activity..."
          : (this.state.reason || "No conversation history recorded yet.");
        this.feed.append(empty);
      } else {
        for (const msg of messages) {
          this.appendTranscriptMessage(msg);
        }
      }
      for (const [id, node] of streaming) {
        if (this.itemNodes.has(id)) continue;
        this.clearEmptyState();
        this.feed.append(node.el);
        this.itemNodes.set(id, node);
      }
      this.historyLabel.textContent = messages.length > 0
        ? `Showing latest ${messages.length} items (cap ${this.historyLimit})`
        : "No saved history yet";
      this.moreButton.disabled = messages.length < this.historyLimit || this.historyLimit >= MAX_HISTORY_LIMIT;
      if (this.autoScroll) this.scrollToBottom();
      this.error.textContent = "";
    } catch (err) {
      if (this.disposed || seq !== this.transcriptSeq) return;
      this.historyLabel.textContent = "History unavailable";
      this.error.textContent = err.message;
    }
  }

  clearEmptyState() {
    const empty = this.feed.querySelector(".conv-empty");
    if (empty) empty.remove();
  }

  trimFeed() {
    while (this.feed.children.length > MAX_RENDERED_ITEMS) {
      const first = this.feed.firstElementChild;
      if (!first) break;
      const id = first.dataset.itemId;
      if (id) this.itemNodes.delete(id);
      first.remove();
    }
  }

  appendTranscriptMessage(msg) {
    if (msg.itemId && this.itemNodes.has(msg.itemId)) return;
    if (!msg.itemId && msg.turnId) {
      const key = [msg.role, msg.kind, msg.turnId, msg.content ?? msg.data ?? ""].join("\u0000");
      if (this.seenMessages.has(key)) return;
      this.seenMessages.add(key);
    }
    this.clearEmptyState();
    const meta = parseMeta(msg.metadata);
    const ts = formatTime(msg.createdAt || msg.timestamp);
    if (msg.role === "user") {
      const el = this.buildUserBubble(msg.content ?? msg.data ?? "", msg.kind, ts);
      if (msg.itemId) {
        el.dataset.itemId = msg.itemId;
        this.itemNodes.set(msg.itemId, { el, live: false });
      }
      this.feed.append(el);
    } else if (msg.role === "assistant") {
      const node = msg.kind === "reasoning"
        ? this.buildThinkingBlock(msg.content ?? msg.data ?? "", ts, false)
        : this.buildAssistantBlock(msg.content ?? msg.data ?? "", ts, false, msg.kind);
      if (msg.itemId) {
        node.el.dataset.itemId = msg.itemId;
        this.itemNodes.set(msg.itemId, node);
      }
      this.feed.append(node.el);
    } else if (msg.role === "tool") {
      const node = this.buildToolCard(msg.kind, meta, msg.content ?? msg.data ?? "", false);
      if (msg.itemId) {
        node.el.dataset.itemId = msg.itemId;
        this.itemNodes.set(msg.itemId, node);
      }
      this.feed.append(node.el);
    } else if (msg.role === "system") {
      const label = msg.kind === "instructionsSync" ? "Session instructions updated"
        : msg.kind === "contextCompaction" ? "Context compacted"
        : (msg.content ?? msg.data ?? msg.kind ?? "System event");
      const el = this.buildSystemDivider(label, ts);
      if (msg.itemId) {
        el.dataset.itemId = msg.itemId;
        this.itemNodes.set(msg.itemId, { el, live: false });
      }
      this.feed.append(el);
    } else if (msg.role === "error") {
      const el = this.buildErrorBanner(msg.content ?? msg.data ?? "", ts);
      if (msg.itemId) {
        el.dataset.itemId = msg.itemId;
        this.itemNodes.set(msg.itemId, { el, live: false });
      }
      this.feed.append(el);
    } else {
      const node = this.buildToolCard(msg.kind || msg.role || "event", meta, msg.content ?? msg.data ?? "", false);
      if (msg.itemId) {
        node.el.dataset.itemId = msg.itemId;
        this.itemNodes.set(msg.itemId, node);
      }
      this.feed.append(node.el);
    }
    this.trimFeed();
  }

  buildUserBubble(text, kind, ts) {
    const row = document.createElement("div");
    row.className = "conv-row conv-row-user";
    const bubble = document.createElement("div");
    bubble.className = "conv-bubble-user";
    const body = document.createElement("div");
    body.className = "conv-user-text conv-md";
    body.innerHTML = renderMarkdown(text);
    bubble.append(body);
    if (kind === "steer" || ts) {
      const foot = document.createElement("div");
      foot.className = "conv-msg-meta";
      foot.textContent = [kind === "steer" ? "steer" : "", ts].filter(Boolean).join(" · ");
      bubble.append(foot);
    }
    row.append(bubble);
    return row;
  }

  buildAssistantBlock(text, ts, streaming, kind = "agentMessage") {
    const row = document.createElement("div");
    row.className = "conv-row conv-row-assistant";
    if (kind === "plan") {
      const tag = document.createElement("div");
      tag.className = "conv-plan-label";
      tag.textContent = "Plan";
      row.append(tag);
    }
    const body = document.createElement("div");
    body.className = "conv-assistant-body conv-md" + (streaming ? " streaming" : "");
    body.innerHTML = renderMarkdown(text);
    row.append(body);
    if (ts) {
      const meta = document.createElement("div");
      meta.className = "conv-msg-meta";
      meta.textContent = ts;
      row.append(meta);
    }
    return { el: row, bodyEl: body, content: text, role: "assistant", kind, live: Boolean(streaming) };
  }

  thinkingTitle(text, streaming) {
    const base = streaming ? "Thinking..." : "Thought process";
    const snippet = String(text || "").replace(/\s+/g, " ").trim();
    if (!snippet) return base;
    return `${base} · ${snippet.length > 90 ? snippet.slice(0, 90) + "…" : snippet}`;
  }

  buildThinkingBlock(text, ts, streaming) {
    const details = document.createElement("details");
    details.className = "conv-thinking";
    if (streaming) details.open = true;

    const summary = document.createElement("summary");
    summary.className = "conv-thinking-head";
    const label = document.createElement("span");
    label.className = "conv-thinking-label";
    label.textContent = this.thinkingTitle(text, streaming);
    summary.append(label);
    if (ts) {
      const timeEl = document.createElement("span");
      timeEl.className = "conv-msg-meta";
      timeEl.textContent = ts;
      summary.append(timeEl);
    }

    const body = document.createElement("div");
    body.className = "conv-thinking-body conv-md" + (streaming ? " streaming" : "");
    body.innerHTML = renderMarkdown(text);

    details.append(summary, body);
    return { el: details, bodyEl: body, labelEl: label, content: text, role: "assistant", kind: "reasoning", live: Boolean(streaming) };
  }

  buildToolCard(kind, meta, output, running) {
    const details = document.createElement("details");
    details.className = "conv-tool";
    if (running) details.open = true;

    const summary = document.createElement("summary");
    summary.className = "conv-tool-head";
    const info = toolSummary(kind, meta);

    const statusDot = document.createElement("span");
    const exitCode = meta.exitCode;
    statusDot.className = "conv-tool-dot " + (running ? "running" : (exitCode !== undefined && exitCode !== 0 ? "fail" : "ok"));

    const badge = document.createElement("span");
    badge.className = "conv-tool-badge";
    badge.textContent = info.badge;

    const title = document.createElement("span");
    title.className = "conv-tool-title";
    title.textContent = info.title;
    title.title = info.title;

    const stateEl = document.createElement("span");
    stateEl.className = "conv-tool-state";
    stateEl.textContent = running ? "running..." : (exitCode !== undefined && exitCode !== 0 ? `exit ${exitCode}` : "done");

    summary.append(statusDot, badge, title, stateEl);

    const pre = document.createElement("pre");
    pre.className = "conv-tool-out";
    pre.textContent = output || "(no output)";

    details.append(summary, pre);
    return { el: details, bodyEl: pre, stateEl, dotEl: statusDot, titleEl: title, content: output || "", role: "tool", kind, meta, live: Boolean(running) };
  }

  buildSystemDivider(text, ts) {
    const el = document.createElement("div");
    el.className = "conv-system";
    el.textContent = ts ? `${text} · ${ts}` : text;
    return el;
  }

  buildErrorBanner(text, ts) {
    const el = document.createElement("div");
    el.className = "conv-error-item";
    el.textContent = ts ? `[${ts}] ${text}` : text;
    return el;
  }

  settleLiveNodes() {
    for (const node of this.itemNodes.values()) {
      if (!node.live) continue;
      node.live = false;
      node.el?.classList.remove("streaming");
      if (node.statusEl && node.statusEl.textContent === "running...") {
        node.statusEl.textContent = "interrupted";
      }
    }
  }

  handleStreamEvent(msg) {
    if (msg.type === "status") {
      const prevThread = this.threadId;
      this.activity = msg.activity || "";
      this.action = msg.action || "";
      if (msg.threadId) {
        this.threadId = msg.threadId;
        this.threadEl.textContent = `thread ${this.threadId.slice(0, 12)}`;
      }
      if (msg.alive === false || this.activity !== "working" || (msg.threadId && prevThread && msg.threadId !== prevThread)) {
        this.settleLiveNodes();
      }
      this.syncIndicator(this.member.agent, msg.alive !== false);
      this.stopBtn.hidden = !this.state.live || this.activity !== "working";
      this.setStatus(msg.alive === false ? "offline" : this.liveStatusText(), msg.alive === false ? "disconnected" : "connected");
      return;
    }
    if (msg.type === "error") {
      this.error.textContent = msg.data || "Stream error";
      return;
    }
    if (msg.type === "message") {
      this.appendTranscriptMessage({
        role: msg.role,
        kind: msg.kind,
        content: msg.data,
        metadata: msg.metadata,
        itemId: msg.itemId,
        turnId: msg.turnId,
        createdAt: msg.timestamp,
      });
      if (this.autoScroll) this.scrollToBottom();
      return;
    }
    if (msg.type === "item_start") {
      this.clearEmptyState();
      const id = msg.itemId;
      if (id && this.itemNodes.has(id)) return;
      let node;
      if (msg.role === "assistant") {
        node = msg.kind === "reasoning"
          ? this.buildThinkingBlock("", formatTime(msg.timestamp), true)
          : this.buildAssistantBlock("", formatTime(msg.timestamp), true, msg.kind);
      } else {
        node = this.buildToolCard(msg.kind, msg.metadata || {}, "", true);
      }
      if (id) {
        node.el.dataset.itemId = id;
        this.itemNodes.set(id, node);
      }
      this.feed.append(node.el);
      this.trimFeed();
      if (this.autoScroll) this.scrollToBottom();
      return;
    }
    if (msg.type === "item_delta") {
      this.clearEmptyState();
      const id = msg.itemId;
      let node = id ? this.itemNodes.get(id) : null;
      // A finished node came from the saved transcript; it is already complete.
      if (node && !node.live) return;
      if (!node) {
        node = msg.role === "assistant"
          ? (msg.kind === "reasoning"
            ? this.buildThinkingBlock("", formatTime(msg.timestamp), true)
            : this.buildAssistantBlock("", formatTime(msg.timestamp), true, msg.kind))
          : this.buildToolCard(msg.kind, msg.metadata || {}, "", true);
        if (id) {
          node.el.dataset.itemId = id;
          this.itemNodes.set(id, node);
        }
        this.feed.append(node.el);
        this.trimFeed();
      }
      node.content += msg.data || "";
      if (node.role === "assistant") {
        node.bodyEl.innerHTML = renderMarkdown(node.content);
        if (node.kind === "reasoning" && node.labelEl) {
          node.labelEl.textContent = this.thinkingTitle(node.content, true);
        }
      } else {
        node.bodyEl.textContent = node.content;
      }
      if (this.autoScroll) this.scrollToBottom();
      return;
    }
    if (msg.type === "item_done") {
      const id = msg.itemId;
      let node = id ? this.itemNodes.get(id) : null;
      if (node && !node.live) return;
      if (!node) {
        this.appendTranscriptMessage({
          role: msg.role,
          kind: msg.kind,
          content: msg.data,
          metadata: msg.metadata,
          itemId: id,
          createdAt: msg.timestamp,
        });
        if (this.autoScroll) this.scrollToBottom();
        return;
      }
      if (msg.data) node.content = msg.data;
      node.live = false;
      if (node.role === "assistant") {
        node.bodyEl.classList.remove("streaming");
        node.bodyEl.innerHTML = renderMarkdown(node.content);
        if (node.kind === "reasoning") {
          if (node.labelEl) node.labelEl.textContent = this.thinkingTitle(node.content, false);
          if (!node.content.trim()) {
            node.el.remove();
            if (id) this.itemNodes.delete(id);
          } else {
            node.el.open = false;
          }
        }
      } else {
        const meta = { ...(node.meta || {}), ...(msg.metadata || {}) };
        node.meta = meta;
        const info = toolSummary(node.kind, meta);
        node.titleEl.textContent = info.title;
        node.titleEl.title = info.title;
        const exitCode = meta.exitCode;
        node.dotEl.className = "conv-tool-dot " + (exitCode !== undefined && exitCode !== 0 ? "fail" : "ok");
        node.stateEl.textContent = exitCode !== undefined && exitCode !== 0 ? `exit ${exitCode}` : "done";
        node.bodyEl.textContent = node.content || "(no output)";
        // Collapse successful commands automatically once done.
        if (exitCode === undefined || exitCode === 0) node.el.open = false;
      }
      if (this.autoScroll) this.scrollToBottom();
    }
  }

  sendCommand(payload) {
    if (!this.ws || this.ws.readyState !== WebSocket.OPEN) {
      this.error.textContent = "Stream is not connected";
      return false;
    }
    this.ws.send(JSON.stringify(payload));
    return true;
  }

  async connect() {
    if (this.disposed || !this.state.live) return;
    this.closeWS();
    const gen = ++this.generation;
    this.error.textContent = "";
    this.setStatus("connecting...", "");

    try {
      const data = await request("api/terminal/ticket", {
        team: this.team,
        agent: this.member.name,
        control: true,
      });
      if (this.disposed || gen !== this.generation) return;
      const wsURL = new URL("api/terminal/ws", location.href);
      wsURL.protocol = wsURL.protocol === "https:" ? "wss:" : "ws:";
      wsURL.searchParams.set("ticket", data.ticket);
      const ws = new WebSocket(wsURL);
      this.ws = ws;
      // Hold events until the transcript is reloaded, so nothing said while
      // the stream was down is missing and nothing is shown twice.
      this.buffered = [];

      ws.addEventListener("open", async () => {
        if (this.disposed || gen !== this.generation || this.ws !== ws) return;
        this.retryDelay = 1000;
        this.setStatus(this.liveStatusText(), "connected");
        await this.loadTranscript();
        if (this.disposed || gen !== this.generation || this.ws !== ws) return;
        const held = this.buffered || [];
        this.buffered = null;
        for (const msg of held) this.handleStreamEvent(msg);
      });

      ws.addEventListener("message", (event) => {
        if (this.disposed || gen !== this.generation) return;
        let msg;
        try {
          msg = JSON.parse(event.data);
        } catch {
          return; // Ignore malformed frames.
        }
        if (this.buffered) this.buffered.push(msg);
        else this.handleStreamEvent(msg);
      });

      ws.addEventListener("close", (event) => {
        if (this.disposed || gen !== this.generation) return;
        this.ws = null;
        this.buffered = null;
        this.setStatus(event.reason || "disconnected", "disconnected");
        if (this.state.live) this.scheduleReconnect();
      });

      ws.addEventListener("error", () => {
        if (this.disposed || gen !== this.generation) return;
        this.error.textContent = "Stream connection interrupted";
      });
    } catch (err) {
      if (this.disposed || gen !== this.generation) return;
      this.setStatus("offline", "disconnected");
      this.error.textContent = err.message;
      // Show the saved history meanwhile, and try again while the agent runs.
      this.loadTranscript();
      if (this.state.live) this.scheduleReconnect();
    }
  }

  scheduleReconnect() {
    clearTimeout(this.retryTimer);
    this.retryTimer = setTimeout(() => {
      this.retryDelay = Math.min(this.retryDelay * 2, 10000);
      this.connect();
    }, this.retryDelay);
  }

  closeWS() {
    // Invalidate a connect still waiting for its ticket, too.
    this.generation++;
    this.buffered = null;
    clearTimeout(this.retryTimer);
    this.retryTimer = null;
    if (this.ws) {
      try { this.ws.close(); } catch {}
      this.ws = null;
    }
  }

  startPoll() {
    this.stopPoll();
    this.setStatus(this.state.reason || "history", "");
    this.pollTimer = setInterval(() => {
      if (!this.disposed) this.loadTranscript();
    }, 5000);
  }

  stopPoll() {
    clearInterval(this.pollTimer);
    this.pollTimer = null;
  }

  dispose() {
    this.disposed = true;
    this.generation++;
    this.closeWS();
    this.stopPoll();
    this.element.remove();
    if (selected === this) selectCard(null);
  }
}
