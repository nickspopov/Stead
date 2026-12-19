// Entry of mermaid.html, the sandboxed diagram page (opaque origin, own CSP).
// It accepts one message shape from its parent window, renders with Mermaid in
// strict mode without HTML labels, and replies {nonce, height} or
// {nonce, error}. The parent clamps the height and checks source and nonce.

import mermaid from "mermaid";

interface Request {
  nonce: string;
  source: string;
  dark: boolean;
}

let count = 0;

// Inside a hidden card the frame has no layout, so the height measured after
// drawing is 0; drawing waits until the frame is laid out.
function laidOut(): Promise<void> {
  return window.innerWidth > 0 ? Promise.resolve() : new Promise((done) => window.addEventListener("resize", () => done(), { once: true }));
}

async function draw(req: Request): Promise<void> {
  await laidOut();
  // The frame's scheme must equal the embedder's, else the browser paints an opaque canvas behind the diagram.
  document.documentElement.style.colorScheme = req.dark ? "dark" : "light";
  mermaid.initialize({
    startOnLoad: false,
    securityLevel: "strict",
    htmlLabels: false,
    theme: req.dark ? "dark" : "default",
    maxTextSize: 50 << 10,
  });
  const out = document.getElementById("diagram")!;
  try {
    const { svg } = await mermaid.render(`d${++count}`, req.source);
    out.innerHTML = svg;
    window.parent.postMessage({ nonce: req.nonce, height: Math.ceil(out.getBoundingClientRect().height) }, "*");
  } catch (err) {
    out.textContent = "";
    window.parent.postMessage({ nonce: req.nonce, error: err instanceof Error ? err.message : String(err) }, "*");
  }
}

window.addEventListener("message", (e: MessageEvent) => {
  const d = e.data as Partial<Request> | null;
  if (e.source !== window.parent || typeof d?.nonce !== "string" || typeof d.source !== "string") {
    return;
  }
  void draw({ nonce: d.nonce, source: d.source, dark: d.dark === true });
});
