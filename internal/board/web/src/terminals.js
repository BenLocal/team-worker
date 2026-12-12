// Conversational view for Codex app-server agents.
// Loads bounded persisted history from transcripts.db and streams live
// structured events (messages, streaming assistant text, collapsible tool
// cards, status updates) over WebSocket.
import { workLabel, activityLabel, protocolLabel } from "./member-work.js";
import { openMemberPrompt } from "./prompt-dialog.js";
import { StreamdownHost } from "./streamdown-host.js";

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

let boardHost = { terminals: true };
export function setBoardHost(h) { boardHost = h || boardHost; }

export function describe(member) {
  const a = member.agent;
  if (!a) return { live: false, log: false, reason: "Not started yet" };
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
    this.programmaticScroll = false;
    this.scrollRaf = null;
    this.scrollClearRaf = null;
    this.historyLimit = DEFAULT_HISTORY_LIMIT;
    this.runCursors = [0];
    this.nextBeforeId = 0;
    this.ws = null;
    this.retryTimer = null;
    this.pollTimer = null;
    this.activity = member.agent?.activity || "";
    this.action = member.agent?.action || "";
    this.threadId = "";
    this.itemNodes = new Map(); // itemId -> { el, bodyEl, mdId, content, kind, meta, stateEl, live }
    // Keys of rendered messages without an item id, to skip a replayed duplicate.
    this.seenMessages = new Set();
    // Stream events held while the transcript reloads after (re)connecting.
    this.buffered = null;
    this.transcriptSeq = 0;
    this.streamdown = new StreamdownHost(() => this.onContentGrowth());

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
        <select class="replay-run" aria-label="Conversation run"><option value="">Recent conversation</option></select>
        <button type="button" class="newer-history" hidden>Newer</button>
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
      <p class="term-error" role="status"></p>`;

    this.statusEl = this.element.querySelector(".term-status");
    this.error = this.element.querySelector(".term-error");
    this.promptButton = this.element.querySelector(".prompt");
    this.moreButton = this.element.querySelector(".more-history");
    this.newerButton = this.element.querySelector(".newer-history");
    this.runSelect = this.element.querySelector(".replay-run");
    this.viewport = this.element.querySelector(".conv-viewport");
    this.feed = this.element.querySelector(".conv-feed");
    this.historyLabel = this.element.querySelector(".conv-history-label");
    this.threadEl = this.element.querySelector(".conv-thread-id");
    this.jumpBtn = this.element.querySelector(".conv-jump-bottom");

    this.element.querySelector(".term-name").textContent = member.name;
    this.promptButton.addEventListener("click", () => openMemberPrompt(this.team, this.member.name, this.member.user, this.promptButton));
    this.element.querySelector(".reconnect").addEventListener("click", () => {
      if (this.state.live) this.connect();
      else this.loadTranscript();
    });
    this.moreButton.addEventListener("click", () => {
      if (this.runSelect.value) {
        if (!this.nextBeforeId) return;
        this.runCursors.push(this.nextBeforeId);
      } else {
        this.historyLimit = Math.min(MAX_HISTORY_LIMIT, this.historyLimit + DEFAULT_HISTORY_LIMIT);
      }
      this.loadTranscript();
    });
    this.newerButton.addEventListener("click", () => {
      if (this.runCursors.length < 2) return;
      this.runCursors.pop();
      this.loadTranscript();
    });
    this.runSelect.addEventListener("change", () => {
      this.runCursors = [0];
      this.autoScroll = !this.runSelect.value;
      this.jumpBtn.hidden = true;
      this.loadTranscript();
    });
    this.element.querySelector(".expand").addEventListener("click", async () => {
      try {
        if (document.fullscreenElement === this.element) await document.exitFullscreen();
        else await this.element.requestFullscreen();
      } catch (error) {
        this.error.textContent = error.message;
      }
    });
    this.jumpBtn.addEventListener("click", () => {
      this.autoScroll = true;
      this.jumpBtn.hidden = true;
      this.scrollToBottom();
    });

    const cancelProgrammaticScroll = () => {
      this.programmaticScroll = false;
      if (this.scrollRaf !== null) {
        cancelAnimationFrame(this.scrollRaf);
        this.scrollRaf = null;
      }
      if (this.scrollClearRaf !== null) {
        cancelAnimationFrame(this.scrollClearRaf);
        this.scrollClearRaf = null;
      }
    };
    this.viewport.addEventListener("wheel", (e) => {
      if (e.deltaY < 0) cancelProgrammaticScroll();
    }, { passive: true });
    this.viewport.addEventListener("touchstart", cancelProgrammaticScroll, { passive: true });
    this.viewport.addEventListener("pointerdown", cancelProgrammaticScroll, { passive: true });

    this.viewport.addEventListener("scroll", () => {
      if (this.programmaticScroll || this.runSelect.value) return;
      const gap = this.viewport.scrollHeight - this.viewport.scrollTop - this.viewport.clientHeight;
      this.autoScroll = gap < 40;
      this.jumpBtn.hidden = this.autoScroll;
    }, { passive: true });

    this.resizeObserver = typeof ResizeObserver === "function"
      ? new ResizeObserver(() => this.onContentGrowth())
      : null;
    if (this.resizeObserver) {
      this.resizeObserver.observe(this.feed);
      this.resizeObserver.observe(this.viewport);
    }

    this.update(member, tasks);
    // A live card loads its transcript once the stream is connected.
    if (this.state.live) this.connect();
    else {
      this.loadTranscript();
      if (this.state.log) this.startPoll();
    }
  }

  onContentGrowth() {
    if (!this.disposed && this.autoScroll) this.scrollToBottom();
  }

  refit() {
    if (this.autoScroll) this.scrollToBottom();
  }

  scrollToBottom() {
    if (this.disposed) return;
    this.programmaticScroll = true;
    this.viewport.scrollTop = this.viewport.scrollHeight;
    if (this.scrollRaf !== null) cancelAnimationFrame(this.scrollRaf);
    if (this.scrollClearRaf !== null) {
      cancelAnimationFrame(this.scrollClearRaf);
      this.scrollClearRaf = null;
    }
    this.scrollRaf = requestAnimationFrame(() => {
      this.scrollRaf = null;
      if (this.disposed) return;
      if (this.autoScroll) {
        this.viewport.scrollTop = this.viewport.scrollHeight;
        this.jumpBtn.hidden = true;
      }
      this.scrollClearRaf = requestAnimationFrame(() => {
        this.scrollClearRaf = null;
        this.programmaticScroll = false;
      });
    });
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
    const runId = this.runSelect.value;
    const limit = runId ? DEFAULT_HISTORY_LIMIT : this.historyLimit;
    const query = new URLSearchParams({ limit });
    if (runId) query.set("run_id", runId);
    const beforeId = this.runCursors.at(-1);
    if (beforeId) query.set("before_id", beforeId);
    this.moreButton.disabled = this.newerButton.disabled = true;
    try {
      const data = await request(
        `api/teams/${encodeURIComponent(this.team)}/agents/${encodeURIComponent(this.member.name)}/transcript?${query}`,
      );
      // Only the latest request renders; an older answer may arrive last.
      if (this.disposed || seq !== this.transcriptSeq) return;
      const messages = Array.isArray(data.messages) ? data.messages : [];
      const sessions = Array.isArray(data.sessions) ? data.sessions : [];
      this.runSelect.replaceChildren(new Option("Recent conversation", ""), ...sessions.map((session) =>
        new Option(`Run ${session.runId.slice(0, 8)} · ${new Date(session.startedAt).toLocaleString()}`, session.runId)));
      if (runId && !sessions.some((session) => session.runId === runId)) {
        this.runSelect.add(new Option(`Run ${runId.slice(0, 8)}`, runId));
      }
      this.runSelect.value = runId;
      const threadId = (runId ? sessions.find((session) => session.runId === runId)?.threadId : sessions[0]?.threadId) || "";
      if (!runId && threadId) this.threadId = threadId;
      this.threadEl.textContent = threadId ? `thread ${threadId.slice(0, 12)}` : "";
      // Items still streaming are not saved yet; keep them across the reload
      // only while the agent is still live.
      const streaming = this.state.live && !runId ? [...this.itemNodes].filter(([, node]) => node.live) : [];
      const keepMdIds = new Set(streaming.map(([, node]) => node.mdId).filter(Boolean));
      this.streamdown.clear(keepMdIds);
      this.feed.replaceChildren();
      this.itemNodes.clear();
      this.seenMessages.clear();

      if (messages.length === 0) {
        const empty = document.createElement("div");
        empty.className = "conv-empty";
        empty.textContent = runId ? "No saved items for this run." : this.state.live
          ? "Connected. Waiting for conversation activity..."
          : (this.state.reason || "No conversation history recorded yet.");
        this.feed.append(empty);
      } else if (runId) {
        this.renderReplay(messages, data.turns || {});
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
      this.historyLabel.textContent = runId
        ? `Run ${runId.slice(0, 8)} · page ${this.runCursors.length}`
        : messages.length > 0
        ? `Showing latest ${messages.length} items (cap ${limit})`
        : "No saved history yet";
      this.nextBeforeId = data.nextBeforeId || 0;
      this.moreButton.textContent = runId ? "Older" : "Load more";
      this.moreButton.disabled = runId ? !this.nextBeforeId : messages.length < limit || limit >= MAX_HISTORY_LIMIT;
      this.newerButton.hidden = !runId;
      this.newerButton.disabled = this.runCursors.length < 2;
      if (runId) this.viewport.scrollTop = 0;
      else if (this.autoScroll) this.scrollToBottom();
      this.error.textContent = "";
    } catch (err) {
      if (this.disposed || seq !== this.transcriptSeq) return;
      this.historyLabel.textContent = "History unavailable";
      this.newerButton.disabled = this.runCursors.length < 2;
      this.error.textContent = err.message;
    }
  }

  renderReplay(messages, timings) {
    const groups = new Map();
    for (const msg of messages) {
      if (!msg.turnId) {
        this.appendTranscriptMessage(msg);
        continue;
      }
      let group = groups.get(msg.turnId);
      if (!group) {
        group = document.createElement("section");
        group.className = "conv-replay-turn";
        const heading = document.createElement("h4");
        const timing = timings[msg.turnId] || {};
        const start = formatTime(timing.startedAt);
        const end = formatTime(timing.endedAt);
        const seconds = (Date.parse(timing.endedAt) - Date.parse(timing.startedAt)) / 1000;
        const label = [`Turn ${msg.turnId.slice(0, 8)}`];
        if (start && end && seconds >= 0) label.push(`${start} to ${end} (${seconds.toFixed(1)} s)`);
        else if (start) label.push(`Started ${start}`);
        else if (end) label.push(`Ended ${end}`);
        else label.push(`Recorded at ${formatTime(msg.createdAt)}`);
        if (timing.status) label.push(timing.status);
        heading.textContent = label.join(" · ");
        group.append(heading);
        this.feed.append(group);
        groups.set(msg.turnId, group);
      }
      if (msg.kind !== "turnStarted" && msg.kind !== "turnCompleted") {
        this.appendTranscriptMessage(msg, group);
      }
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
      if (first.dataset.mdId) this.streamdown.unmount(first.dataset.mdId);
      first.remove();
    }
  }

  appendTranscriptMessage(msg, container = this.feed) {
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
      container.append(el);
    } else if (msg.role === "assistant") {
      const node = msg.kind === "reasoning"
        ? this.buildThinkingBlock(msg.content ?? msg.data ?? "", ts, false)
        : this.buildAssistantBlock(msg.content ?? msg.data ?? "", ts, false, msg.kind);
      if (msg.itemId) {
        node.el.dataset.itemId = msg.itemId;
        this.itemNodes.set(msg.itemId, node);
      }
      container.append(node.el);
    } else if (msg.role === "tool") {
      const node = this.buildToolCard(msg.kind, meta, msg.content ?? msg.data ?? "", false);
      if (msg.itemId) {
        node.el.dataset.itemId = msg.itemId;
        this.itemNodes.set(msg.itemId, node);
      }
      container.append(node.el);
    } else if (msg.role === "system") {
      const label = msg.kind === "instructionsSync" ? "Session instructions updated"
        : msg.kind === "contextCompaction" ? "Context compacted"
        : (msg.content ?? msg.data ?? msg.kind ?? "System event");
      const el = this.buildSystemDivider(label, ts);
      if (msg.itemId) {
        el.dataset.itemId = msg.itemId;
        this.itemNodes.set(msg.itemId, { el, live: false });
      }
      container.append(el);
    } else if (msg.role === "error") {
      const el = this.buildErrorBanner(msg.content ?? msg.data ?? "", ts);
      if (msg.itemId) {
        el.dataset.itemId = msg.itemId;
        this.itemNodes.set(msg.itemId, { el, live: false });
      }
      container.append(el);
    } else {
      const node = this.buildToolCard(msg.kind || msg.role || "event", meta, msg.content ?? msg.data ?? "", false);
      if (msg.itemId) {
        node.el.dataset.itemId = msg.itemId;
        this.itemNodes.set(msg.itemId, node);
      }
      container.append(node.el);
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
    const mdId = this.streamdown.mount(body, text, false);
    if (mdId) row.dataset.mdId = mdId;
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
    const mdId = this.streamdown.mount(body, text, Boolean(streaming));
    if (mdId) row.dataset.mdId = mdId;
    row.append(body);
    if (ts) {
      const meta = document.createElement("div");
      meta.className = "conv-msg-meta";
      meta.textContent = ts;
      row.append(meta);
    }
    return { el: row, bodyEl: body, mdId, content: text, role: "assistant", kind, live: Boolean(streaming) };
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
    const mdId = this.streamdown.mount(body, text, Boolean(streaming));
    if (mdId) details.dataset.mdId = mdId;

    details.append(summary, body);
    return { el: details, bodyEl: body, mdId, labelEl: label, content: text, role: "assistant", kind: "reasoning", live: Boolean(streaming) };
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
      node.bodyEl?.classList.remove("streaming");
      node.el?.classList.remove("streaming");
      if (node.mdId) {
        this.streamdown.update(node.mdId, node.content, false);
      }
      if (node.stateEl && node.stateEl.textContent === "running...") {
        node.stateEl.textContent = "interrupted";
      }
    }
  }

  handleStreamEvent(msg) {
    if (this.runSelect.value && msg.type !== "status") return;
    if (msg.type === "status") {
      const prevThread = this.threadId;
      this.activity = msg.activity || "";
      this.action = msg.action || "";
      if (msg.threadId) {
        this.threadId = msg.threadId;
        if (!this.runSelect.value) this.threadEl.textContent = `thread ${this.threadId.slice(0, 12)}`;
      }
      if (msg.alive === false || this.activity !== "working" || (msg.threadId && prevThread && msg.threadId !== prevThread)) {
        this.settleLiveNodes();
      }
      this.syncIndicator(this.member.agent, msg.alive !== false);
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
        this.streamdown.update(node.mdId, node.content, true);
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
        if (node.kind === "reasoning" && !node.content.trim()) {
          this.streamdown.unmount(node.mdId);
          node.el.remove();
          if (id) this.itemNodes.delete(id);
        } else {
          this.streamdown.update(node.mdId, node.content, false);
          if (node.kind === "reasoning") {
            if (node.labelEl) node.labelEl.textContent = this.thinkingTitle(node.content, false);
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
      if (!this.disposed && !this.runSelect.value) this.loadTranscript();
    }, 5000);
  }

  stopPoll() {
    clearInterval(this.pollTimer);
    this.pollTimer = null;
  }

  dispose() {
    this.disposed = true;
    this.generation++;
    if (this.scrollRaf !== null) {
      cancelAnimationFrame(this.scrollRaf);
      this.scrollRaf = null;
    }
    if (this.scrollClearRaf !== null) {
      cancelAnimationFrame(this.scrollClearRaf);
      this.scrollClearRaf = null;
    }
    if (this.resizeObserver) {
      this.resizeObserver.disconnect();
      this.resizeObserver = null;
    }
    this.closeWS();
    this.stopPoll();
    this.streamdown.dispose();
    this.element.remove();
  }
}
