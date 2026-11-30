// Mermaid cards (spec §3.1 "Mermaid"): a ```mermaid fence rendered by
// render.ts becomes a card with Diagram | Source tabs and Copy. The diagram is
// drawn by mermaid.html inside <iframe sandbox="allow-scripts"> (opaque
// origin, own CSP). The source goes in by postMessage with a nonce; replies
// count only when they come from that iframe's window with that nonce.

import { render } from "preact";
import { useEffect, useRef, useState } from "preact/hooks";

/** Sources larger than this are never posted to the sandbox. */
export const maxSourceBytes = 50 << 10;
export const minHeight = 40;
export const maxHeight = 2000;
export const pageURL = "./mermaid.html";

const selector = '.code-block[data-lang="mermaid"]';

export function clampHeight(h: number): number {
  return Math.min(maxHeight, Math.max(minHeight, Math.round(h)));
}

function newNonce(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(16));
  return Array.from(bytes, (b) => b.toString(16).padStart(2, "0")).join("");
}

function darkTheme(): boolean {
  const theme = document.documentElement.dataset.theme;
  return theme ? theme === "dark" : window.matchMedia?.("(prefers-color-scheme: dark)").matches === true;
}

function firstLine(s: string): string {
  return s.trim().split("\n")[0] || "The diagram could not be rendered.";
}

export function MermaidCard({ source }: { source: string }) {
  const oversize = new TextEncoder().encode(source).length > maxSourceBytes;
  const [tab, setTab] = useState<"diagram" | "source">(oversize ? "source" : "diagram");
  const [height, setHeight] = useState(150);
  const [error, setError] = useState(oversize ? "Diagram source is larger than 50 KB." : "");
  const frame = useRef<HTMLIFrameElement>(null);
  const nonce = useRef(newNonce());

  useEffect(() => {
    if (oversize) {
      return;
    }
    const onMessage = (e: MessageEvent) => {
      const data = e.data as { nonce?: unknown; height?: unknown; error?: unknown } | null;
      if (!frame.current || e.source !== frame.current.contentWindow || data?.nonce !== nonce.current) {
        return;
      }
      if (typeof data.height === "number" && Number.isFinite(data.height)) {
        setHeight(clampHeight(data.height));
      } else if (typeof data.error === "string") {
        setError(firstLine(data.error));
        setTab("source");
      }
    };
    window.addEventListener("message", onMessage);
    return () => window.removeEventListener("message", onMessage);
  }, [oversize]);

  const post = () => {
    // The sandboxed page has an opaque origin, so no narrower target origin exists.
    frame.current?.contentWindow?.postMessage({ nonce: nonce.current, source, dark: darkTheme() }, "*");
  };

  return (
    <div class="code-block mermaid-card">
      <div class="code-head">
        <span class="code-lang">mermaid</span>
        {!oversize && (
          <button type="button" class="code-btn" aria-pressed={tab === "diagram"} onClick={() => setTab("diagram")}>
            Diagram
          </button>
        )}
        <button type="button" class="code-btn" aria-pressed={tab === "source"} onClick={() => setTab("source")}>
          Source
        </button>
        <button type="button" class="code-btn" onClick={() => void navigator.clipboard?.writeText(source)}>
          Copy
        </button>
      </div>
      {error && (
        <p class="error" role="status">
          {error}
        </p>
      )}
      {!oversize && (
        <iframe
          ref={frame}
          src={pageURL}
          sandbox="allow-scripts"
          title="Mermaid diagram"
          onLoad={post}
          style={{ display: tab === "diagram" ? "block" : "none", width: "100%", height: `${height}px`, border: "0" }}
        />
      )}
      {tab === "source" && (
        <pre>
          <code>{source}</code>
        </pre>
      )}
    </div>
  );
}

const mounted = new Set<HTMLElement>();

function upgrade(block: Element): void {
  const source = block.querySelector("pre code")?.textContent ?? "";
  const host = document.createElement("div");
  block.replaceWith(host);
  mounted.add(host);
  render(<MermaidCard source={source} />, host);
}

/** showAll lifts the 60vh clamp of the code block whose "Show all N lines" was clicked. */
function showAll(e: MouseEvent): void {
  const button = (e.target as Element | null)?.closest?.("button[data-expand]");
  button?.closest(".code-block")?.classList.add("all");
}

/**
 * installMermaid upgrades every mermaid fence that render.ts puts into the
 * document (transcript and memory views), unmounts cards whose message HTML
 * was replaced, and handles "Show all N lines" of fenced code; returns the
 * disposer.
 */
export function installMermaid(root: HTMLElement = document.body): () => void {
  const scan = (el: Element) => {
    if (el.matches(selector)) {
      upgrade(el);
    } else {
      el.querySelectorAll(selector).forEach(upgrade);
    }
  };
  const observer = new MutationObserver((records) => {
    let removed = false;
    for (const r of records) {
      r.addedNodes.forEach((n) => n instanceof Element && n.isConnected && scan(n));
      removed ||= r.removedNodes.length > 0;
    }
    if (removed) {
      for (const host of mounted) {
        if (!host.isConnected) {
          render(null, host);
          mounted.delete(host);
        }
      }
    }
  });
  observer.observe(root, { childList: true, subtree: true });
  scan(root);
  root.addEventListener("click", showAll);
  return () => {
    root.removeEventListener("click", showAll);
    observer.disconnect();
    for (const host of mounted) {
      render(null, host);
    }
    mounted.clear();
  };
}
