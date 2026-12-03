// React portal host that mounts Vercel Streamdown (https://streamdown.ai/)
// inside each AgentTerminal card using a single React root per card.
import { createElement, memo, useSyncExternalStore } from "react";
import { createPortal } from "react-dom";
import { createRoot } from "react-dom/client";
import { Streamdown } from "streamdown";
import { cjk } from "@streamdown/cjk";
import "streamdown/styles.css";

export const STREAMDOWN_PLUGINS = { cjk };
export const STREAMDOWN_CONTROLS = {
  code: { copy: true, download: false },
  table: { copy: true, download: false, fullscreen: false },
};
export const STREAMDOWN_LINK_SAFETY = { enabled: false };

const StreamdownItem = memo(function StreamdownItem({ container, content, streaming }) {
  const mode = streaming ? "streaming" : "static";
  return createPortal(
    createElement(
      Streamdown,
      {
        className: "tw-streamdown",
        mode,
        isAnimating: Boolean(streaming),
        animated: Boolean(streaming),
        parseIncompleteMarkdown: true,
        lineNumbers: false,
        plugins: STREAMDOWN_PLUGINS,
        controls: STREAMDOWN_CONTROLS,
        linkSafety: STREAMDOWN_LINK_SAFETY,
      },
      String(content ?? ""),
    ),
    container,
  );
});

function StreamdownRegistry({ host }) {
  const entries = useSyncExternalStore(host.subscribe, host.getSnapshot);
  return entries.map((entry) =>
    createElement(StreamdownItem, {
      key: entry.id,
      container: entry.container,
      content: entry.content,
      streaming: entry.streaming,
    }),
  );
}

export class StreamdownHost {
  constructor() {
    this.nextId = 1;
    this.entries = new Map();
    this.snapshot = [];
    this.listeners = new Set();
    this.disposed = false;
    this.rootEl = document.createElement("div");
    this.root = createRoot(this.rootEl);
    this.subscribe = (listener) => {
      this.listeners.add(listener);
      return () => this.listeners.delete(listener);
    };
    this.getSnapshot = () => this.snapshot;
    this.root.render(createElement(StreamdownRegistry, { host: this }));
  }

  emit() {
    this.snapshot = Array.from(this.entries.values());
    for (const listener of this.listeners) {
      listener();
    }
  }

  mount(container, content, streaming = false) {
    if (this.disposed || !container) return "";
    const id = String(this.nextId++);
    this.entries.set(id, { id, container, content: String(content ?? ""), streaming: Boolean(streaming) });
    this.emit();
    return id;
  }

  update(id, content, streaming = false) {
    if (this.disposed || !id) return;
    const prev = this.entries.get(id);
    if (!prev) return;
    const nextContent = String(content ?? "");
    const nextStreaming = Boolean(streaming);
    if (prev.content === nextContent && prev.streaming === nextStreaming) return;
    this.entries.set(id, { ...prev, content: nextContent, streaming: nextStreaming });
    this.emit();
  }

  unmount(id) {
    if (!id || !this.entries.delete(id)) return;
    this.emit();
  }

  clear(keepIds) {
    if (this.entries.size === 0) return;
    let changed = false;
    for (const id of Array.from(this.entries.keys())) {
      if (keepIds && keepIds.has(id)) continue;
      this.entries.delete(id);
      changed = true;
    }
    if (changed) this.emit();
  }

  dispose() {
    if (this.disposed) return;
    this.disposed = true;
    this.entries.clear();
    this.snapshot = [];
    this.listeners.clear();
    this.root.unmount();
  }
}
