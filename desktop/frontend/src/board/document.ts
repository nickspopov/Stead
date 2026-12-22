// Builds the document a board iframe (board.html) writes into itself: CSP, base
// styles, the inlined runtime (window.SteadBoard) and the board's HTML or a template mount.
// Not a srcdoc: a srcdoc inherits the app CSP (script-src 'self'), which blocks inline scripts.
import type { Board } from "./api";
import { boardRuntime, type BoardBoot } from "./runtime";

/** form-action and base-uri do not fall back to default-src; navigation of the frame is bounded by the app's frame-src 'self' and reset by the parent (frame.tsx). */
export const boardCSP = "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data: blob:; media-src blob:; form-action 'none'; base-uri 'none'";
/** No allow-forms: templates use buttons and script, never native form submission. */
export const boardSandbox = "allow-scripts";
export const boardPageURL = "./board.html";

const css = `
:root{color-scheme:light dark;
--bg:light-dark(#fbfaf7,#1b1b1e);--raised:light-dark(#fff,#232327);--sunken:light-dark(#f2f0eb,#141416);
--text:light-dark(#1c1b19,#ededf0);--text-2:light-dark(#5e5b55,#a3a3ad);--text-3:light-dark(#837f77,#777781);
--line:light-dark(rgba(40,30,20,.10),rgba(255,255,255,.075));--line-strong:light-dark(rgba(40,30,20,.17),rgba(255,255,255,.14));
--accent:light-dark(#4d51d9,#8b8fff);--accent-solid:light-dark(#4d51d9,#5b5fe3);--fill-accent:light-dark(rgba(77,81,217,.10),rgba(139,143,255,.16));
--ok:light-dark(#1f7a3d,#5fc48c);--warn:light-dark(#96600a,#e2ab55);--err:light-dark(#c4302b,#ff7d70);
--hue-1:#8a6fd1;--hue-2:#3f8f8a;--hue-3:#c07a3a;--hue-4:#4f7fd0;--hue-5:#b85a86;--hue-6:#6f8f3a;
--font:-apple-system,BlinkMacSystemFont,"SF Pro Text","Helvetica Neue",sans-serif;--mono:ui-monospace,"SF Mono",Menlo,monospace}
*{box-sizing:border-box}
body{margin:0;padding:16px 20px 28px;background:var(--bg);color:var(--text);font:400 14px/22px var(--font);-webkit-font-smoothing:antialiased}
h1{font:600 20px/26px var(--font);margin:0 0 12px}h2{font:600 15px/22px var(--font);margin:20px 0 8px}h3{font:600 13px/18px var(--font);margin:0 0 8px}
a{color:var(--accent)}code,pre{font-family:var(--mono);font-size:12px}
button{font:inherit;color:inherit;background:var(--raised);border:1px solid var(--line-strong);border-radius:6px;padding:3px 10px;cursor:pointer}
button:hover{border-color:var(--accent)}
.stead-primary{background:var(--accent-solid);border-color:transparent;color:#fff;padding:6px 16px;font-weight:600}
textarea,input[type=text]{font:inherit;color:inherit;background:var(--raised);border:1px solid var(--line-strong);border-radius:6px;padding:6px 8px;width:100%}
.stead-table{border-collapse:collapse;width:100%;font-size:13px}.stead-table th,.stead-table td{border-bottom:1px solid var(--line);padding:6px 8px;text-align:left;vertical-align:top}
.stead-table th{color:var(--text-2);font-weight:600}.stead-table td.num{text-align:right;font-variant-numeric:tabular-nums}
.stead-figure{margin:8px 0}.stead-figure figcaption{font-weight:600;margin-bottom:4px}.stead-plot{width:100%}.stead-chart{display:block;max-width:100%}
.stead-chart .grid{stroke:var(--line)}.stead-chart .axis{fill:var(--text-3);font-size:12px}
.stead-legend{display:flex;gap:14px;color:var(--text-2);font-size:12px}.stead-legend i{display:inline-block;width:10px;height:10px;border-radius:2px;margin-right:5px}
.stead-group{margin-bottom:16px}.stead-todo{list-style:none;margin:0;padding:0}.stead-todo li{padding:4px 0;border-bottom:1px solid var(--line)}
.stead-todo label{display:flex;gap:8px;align-items:baseline}.stead-todo li.done span{color:var(--text-3);text-decoration:line-through}.stead-todo small{color:var(--text-3);margin-left:auto}
.stead-kanban{display:grid;grid-template-columns:repeat(auto-fit,minmax(180px,1fr));gap:12px;align-items:start}
.stead-col{background:var(--sunken);border-radius:8px;padding:10px;min-height:120px}
.stead-col.over{outline:2px dashed var(--accent)}.stead-col .count{color:var(--text-3);font-weight:400;margin-left:auto}
.stead-col-toggle{all:unset;display:flex;gap:6px;width:100%;pointer-events:none}
@media (max-width:599px){.stead-kanban{grid-template-columns:1fr;gap:8px}.stead-col{min-height:0}.stead-col h3{margin:0}.stead-col h3+*{margin-top:8px}
.stead-col-toggle{pointer-events:auto;cursor:pointer}.stead-col-toggle:focus-visible{outline:2px solid var(--accent);outline-offset:2px;border-radius:4px}
.stead-col-toggle{align-items:center}.stead-col-toggle::before{content:"";width:5px;height:5px;margin:0 3px;border:solid var(--text-3);border-width:0 1.5px 1.5px 0;transform:rotate(45deg)}.stead-col.collapsed .stead-col-toggle::before{transform:rotate(-45deg)}
.stead-col.collapsed .stead-card{display:none}.stead-moves button{transform:rotate(90deg)}}
.stead-card{background:var(--raised);border:1px solid var(--line);border-radius:6px;padding:8px 10px;margin-bottom:8px;cursor:grab}
.stead-card p{margin:4px 0 0;color:var(--text-2);font-size:13px;line-height:18px}.stead-moves{display:flex;justify-content:flex-end;gap:4px;margin-top:4px}.stead-moves button{padding:0 7px}
.stead-topic{margin-bottom:8px}.stead-q{border:1px solid var(--line);border-radius:8px;padding:10px 12px 12px;margin:0 0 10px;background:var(--raised)}
.stead-q legend{font-weight:600;padding:0 4px}.stead-context{margin:0 0 6px;color:var(--text-2);font-size:13px}
.stead-opt{display:flex;gap:8px;align-items:baseline;padding:2px 0}.stead-opt em{font-style:normal;font-size:11px;color:var(--accent);background:var(--fill-accent);border-radius:4px;padding:0 5px}
.stead-q textarea{margin-top:6px}.stead-submit{display:flex;gap:12px;align-items:center;position:sticky;bottom:0;padding:10px 0;background:var(--bg)}
.stead-status{color:var(--text-2);font-size:13px}
.stead-prompt{margin:0 0 6px;white-space:pre-line}.stead-actions .stead-context,.stead-options .stead-context{white-space:pre-line;margin-bottom:12px}
.stead-buttons{display:flex;flex-wrap:wrap;gap:8px;margin-bottom:8px}.stead-buttons button{padding:6px 16px}
.stead-danger{background:light-dark(#c4302b,#b3352f);border-color:transparent;color:#fff;font-weight:600}
button:disabled{opacity:.5;pointer-events:none}button[aria-pressed=true]{opacity:1;outline:2px solid var(--accent);outline-offset:1px}
.stead-chosen{margin:4px 0;font-weight:600;color:var(--ok)}
.stead-options textarea{margin-bottom:10px}.stead-option{border:1px solid var(--line);border-radius:8px;padding:10px 12px;margin-bottom:8px;background:var(--raised)}
.stead-option.chosen{border-color:var(--accent)}.stead-option-head{display:flex;gap:8px;align-items:baseline}
.stead-option-head em{font-style:normal;font-size:11px;color:var(--accent);background:var(--fill-accent);border-radius:4px;padding:0 5px}
.stead-option p{margin:4px 0 8px;color:var(--text-2);font-size:13px;line-height:18px;white-space:pre-line}
`;

/** json embeds a value in an inline script without closing it early. */
const json = (value: unknown) => JSON.stringify(value ?? null).replace(/</g, "\\u003c").replace(/\u2028/g, "\\u2028").replace(/\u2029/g, "\\u2029");

/** boardDocument renders a board; scheme forces the app's light or dark theme. */
export function boardDocument(board: Board, scheme: "light" | "dark" | ""): string {
  const boot: BoardBoot = { state: (board.state as Record<string, unknown>) ?? {}, template: board.template || undefined, data: board.data };
  const body = board.template ? `<div id="stead-board"></div>` : (board.html ?? "");
  return (
    `<!doctype html><html><head><meta charset="utf-8">` +
    `<meta http-equiv="Content-Security-Policy" content="${boardCSP}">` +
    `<style>${css}${scheme ? `:root{color-scheme:${scheme}}` : ""}</style>` +
    `<script>(${boardRuntime.toString()})(${json(boot)});</script>` +
    `</head><body>${body}</body></html>`
  );
}
