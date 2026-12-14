// Named probes for scripts/preview.mjs.
//   node scripts/preview.mjs probe --name follow [--sizes 1440x900,1000x800] [--themes dark,light]
// Each probe drives one preview page and returns { pass, ...measured values }.
// Selector contract (current UI first, data-probe hooks second):
//   scroller  [data-scroll=transcript]           rows   [data-key] inside the scroller
//   dock      [data-probe=dock], .composer-slot  card   [data-probe=composer], .composer
//   live line [data-probe=live-line]             pill   [data-probe=latest-pill], .new-pill

/** Page-side helpers, installed once per page as window.__probe (one expression: WebKit evaluates expressions only). */
export const pageLib = String.raw`(
window.__probe = (() => {
  const q = (s) => document.querySelector(s);
  const scroller = () => q("[data-scroll=transcript]");
  const visible = (el) => !!el && el.getClientRects().length > 0;
  const rows = () => [...(scroller()?.querySelectorAll("[data-key]") ?? [])].filter((r) => !r.parentElement.closest("[data-key]"));
  const dock = () => q("[data-probe=dock]") ?? q(".composer-slot");
  const card = () => q("[data-probe=composer]") ?? q(".composer");
  const live = () => { const el = q("[data-probe=live-line]"); return visible(el) ? el : null; };
  const pill = () => { const el = q("[data-probe=latest-pill]") ?? q(".new-pill"); return visible(el) ? el.textContent.trim() : null; };
  const distance = () => { const s = scroller(); return s ? Math.round(s.scrollHeight - s.clientHeight - s.scrollTop) : null; };
  const rect = (el) => { if (!el) return null; const r = el.getBoundingClientRect(); return { x: Math.round(r.x * 2) / 2, y: Math.round(r.y * 2) / 2, w: Math.round(r.width * 2) / 2, h: Math.round(r.height * 2) / 2 }; };
  /** anchor = first row whose bottom is below the scroller top, with its offset from that top. */
  const anchor = () => {
    const s = scroller();
    if (!s) return null;
    const top = s.getBoundingClientRect().top;
    const row = rows().find((r) => r.getBoundingClientRect().bottom > top + 1);
    return row ? { key: row.dataset.key, offset: Math.round((row.getBoundingClientRect().top - top) * 2) / 2 } : null;
  };
  const offsetOf = (key) => {
    const s = scroller();
    const row = s && [...s.querySelectorAll("[data-key]")].find((r) => r.dataset.key === key);
    return row ? Math.round((row.getBoundingClientRect().top - s.getBoundingClientRect().top) * 2) / 2 : null;
  };
  const center = () => { const r = scroller()?.getBoundingClientRect(); return r ? { x: Math.round(r.x + r.width / 2), y: Math.round(r.y + r.height / 2) } : null; };
  return { scroller, rows, dock, card, live, pill, distance, rect, anchor, offsetOf, center, visible };
})(), true)`;

const P = (expr) => `(async () => { const P = window.__preview, Q = window.__probe; ${expr} })()`;

/** overflow applies the design overflow rules to the live DOM. */
const overflowExpr = (scope) =>
  P(`
  const prose = ".md,.bubble,.task,.note,.pnote,.notice p,.errc p,pre,.code,.mini,.lede";
  const root = ${JSON.stringify(scope ?? "")} ? document.querySelector(${JSON.stringify(scope ?? "")}) : document.body;
  if (!root) return { pass: false, checked: 0, error: "scope matches nothing: " + ${JSON.stringify(scope ?? "")} };
  const bad = [], zone = [];
  let checked = 0;
  const label = (el) => (el.tagName.toLowerCase() + (el.className && typeof el.className === "string" ? "." + el.className.trim().split(/\\s+/).join(".") : "")) + " '" + (el.textContent || "").trim().slice(0, 40) + "'";
  for (const el of root.querySelectorAll("*")) {
    if (el.closest(prose) || el.closest("svg")) continue;
    const cs = getComputedStyle(el);
    const r = el.getBoundingClientRect();
    if (!r.width || cs.visibility === "hidden") continue;
    checked++;
    if (el.scrollWidth > el.clientWidth + 1 && cs.textOverflow !== "ellipsis" && !["hidden", "auto", "scroll"].includes(cs.overflowX) && el.clientWidth > 0) bad.push("X " + label(el));
    if (el.children.length === 0 && el.textContent.trim()) {
      // A leaf is judged by its text, not its box. Line boxes are counted from the text's client rects
      // (one line may hold several rects when fonts fall back). W = a nowrap leaf on two lines;
      // H = any other leaf wrapped to a second line; C = the text is cut by its box without an ellipsis or a line clamp.
      const range = document.createRange();
      range.selectNodeContents(el);
      const mids = [...range.getClientRects()].filter((x) => x.width > 0).map((x) => x.top + x.height / 2).sort((a, b) => a - b);
      const lines = mids.filter((y, i) => i === 0 || y - mids[i - 1] > 3).length;
      if (lines > 1 && cs.whiteSpace === "nowrap") bad.push("W " + label(el) + " " + lines + " lines");
      else if (lines > 1 && !el.closest(".notice,.errc,h1,textarea")) bad.push("H " + label(el) + " " + lines + " lines");
      const t = range.getBoundingClientRect();
      const clipX = cs.overflowX !== "visible" && cs.textOverflow !== "ellipsis" && (t.right > r.right + 1 || t.left < r.left - 1);
      const clipY = cs.overflowY !== "visible" && cs.webkitLineClamp === "none" && (t.top < r.top - 2 || t.bottom > r.bottom + 2);
      if (clipX || clipY) bad.push("C " + label(el) + " text " + Math.round(t.width) + "×" + Math.round(t.height) + " box " + Math.round(r.width) + "×" + Math.round(r.height));
    }
    const leafish = el.children.length === 0 && el.textContent.trim() || ["BUTTON", "INPUT", "A", "TEXTAREA"].includes(el.tagName);
    if (leafish && r.left < 80 && r.top < 48 && r.right > 0 && r.bottom > 0) zone.push(label(el));
  }
  const pageOverflowX = document.documentElement.scrollWidth > document.documentElement.clientWidth;
  const transcript = Q.scroller();
  const transcriptOverflowX = transcript ? transcript.scrollWidth > transcript.clientWidth : null;
  return { pass: checked > 0 && !bad.length && !zone.length && !pageOverflowX && !transcriptOverflowX, checked, pageOverflowX, transcriptOverflowX, overflow: bad.length, trafficZone: zone.length, bad: bad.slice(0, 40), zone: zone.slice(0, 20) };`);

/** rowLine measures the composer control row: one line when no child wraps or spills and all children share one band. */
const rowLineExpr = P(`
  const row = document.querySelector("[data-probe=composer] .composer-row");
  if (!row) return null;
  const rr = row.getBoundingClientRect();
  const kids = [...row.querySelectorAll("*")].filter((el) => Q.visible(el) && el.getBoundingClientRect().width > 0);
  const bad = [];
  for (const el of kids) {
    const r = el.getBoundingClientRect();
    const name = el.tagName.toLowerCase() + (typeof el.className === "string" && el.className ? "." + el.className.trim().split(/\\s+/).join(".") : "");
    if (r.left < rr.left - 1 || r.right > rr.right + 1 || r.top < rr.top - 1 || r.bottom > rr.bottom + 1) bad.push("outside " + name);
    if (el.children.length === 0 && el.textContent.trim()) {
      const range = document.createRange();
      range.selectNodeContents(el);
      const ys = [...range.getClientRects()].filter((x) => x.width > 0).map((x) => Math.round(x.top + x.height / 2)).sort((a, b) => a - b);
      if (ys.length && ys[ys.length - 1] - ys[0] > 3) bad.push("wraps " + name + " '" + el.textContent.trim().slice(0, 30) + "'");
    }
  }
  const direct = [...row.children].filter((el) => Q.visible(el)).map((el) => el.getBoundingClientRect());
  if (!direct.every((r) => r.top < direct[0].bottom && r.bottom > direct[0].top)) bad.push("children on two bands");
  if (row.scrollWidth > row.clientWidth + 1) bad.push("row scrollWidth " + row.scrollWidth + " > " + row.clientWidth);
  return { height: Math.round(rr.height), bad };`);

const within = (v, limit) => v !== null && Math.abs(v) <= limit;

export const probes = {
  "create-paged": {
    about: "Create an empty conversation after 64 chats, leave it and reopen it by title with Cmd+K.",
    defaults: { scenario: "many-convs", inspector: "0" },
    async run(s) {
      return s.eval(P(`
        const name = "Harbor forecast";
        const press = key => document.dispatchEvent(new KeyboardEvent("keydown", { key, code: "Key" + key.toUpperCase(), metaKey: true, bubbles: true }));
        const type = async (selector) => {
          await P.frames(3);
          const el = document.querySelector(selector);
          el.value = name;
          el.dispatchEvent(new Event("input", { bubbles: true }));
          await P.frames(2);
        };
        const opened = () => document.querySelector(".conversation-pane")?.getAttribute("aria-label") === name && !!Q.card();
        press("n");
        await type(".create input");
        document.querySelector(".create button[type=submit]").click();
        await P.quiet();
        await P.frames(3);
        const created = opened();
        await P.select("c-02");
        press("k");
        await type(".palette-input");
        const hit = [...document.querySelectorAll(".palette-row")].find(el => el.textContent.includes(name));
        hit?.click();
        await P.quiet();
        await P.frames(3);
        return { pass: created && !!hit && opened(), created, found: !!hit, reopened: opened() };
      `));
    },
  },

  "archive-search": {
    about: "Open a deep imported message via the palette, without a composer or a jump back to latest.",
    defaults: { scenario: "imported", inspector: "0", open: "palette" },
    async run(s) {
      return s.eval(P(`
        const input = document.querySelector(".palette-input");
        input.value = "ultramarine";
        input.dispatchEvent(new Event("input", { bubbles: true }));
        const until = async (find) => {
          const end = performance.now() + 4000;
          while (!find() && performance.now() < end) await P.frames(2);
          return find();
        };
        const hit = await until(() => [...document.querySelectorAll(".palette-row")].find(el => el.textContent.includes("ultramarine")));
        if (!hit) return { pass: false, error: "missing search result" };
        hit.click();
        const target = () => Q.rows().find(el => el.textContent.includes("ultramarine"));
        await until(target);
        await P.quiet();
        await P.frames(3);
        const row = Q.rect(target()), box = Q.rect(Q.scroller());
        const readOnly = !Q.card() && !!Q.dock()?.textContent.includes("Read-only");
        const visible = !!row && !!box && row.y >= box.y && row.y + row.h <= box.y + box.h;
        return { pass: visible && readOnly, visible, readOnly, row, box };
      `));
    },
  },

  follow: {
    about: "FOLLOWING holds the bottom (distance ≤ 1 px) on first load, 10 appends, composer growth, live line, panel toggle and resize.",
    defaults: { scenario: "running", stream: "0" },
    async run(s, opts) {
      const steps = [];
      const measure = async (step) => steps.push({ step, distance: await s.eval(P(`await P.frames(2); return Q.distance();`)) });
      await measure("load");
      for (let i = 1; i <= 10; i++) {
        await s.eval(P(`await P.append(1);`));
        await measure(`append ${i}`);
      }
      await s.eval(P(`await P.grow(10);`));
      await measure("grow 10");
      await s.eval(P(`await P.toggleLive();`));
      await measure("live line toggle 1");
      await s.eval(P(`await P.toggleLive();`));
      await measure("live line toggle 2");
      await s.eval(P(`await P.togglePanelKey();`));
      await measure("panel toggle (⌘I)");
      await s.eval(P(`await P.togglePanelKey();`));
      await measure("panel toggle back");
      await s.eval(P(`await P.setWidth(1000);`));
      await measure("resize 1000");
      await s.eval(P(`await P.setWidth(${Number(opts.width)}, ${Number(opts.height)});`));
      await measure(`resize ${opts.width}`);
      await s.goto({ ...opts, scenario: "long-run" });
      await measure("long-run first load");
      return { pass: steps.every((x) => within(x.distance, 1)), maxDistance: Math.max(...steps.map((x) => x.distance ?? Infinity)), steps };
    },
  },

  "composer-gap": {
    about: "At the bottom the last row ends ≥ 24 px above the dock, at rest and after the draft grows by 10 lines.",
    defaults: { scenario: "long-run", stream: "0" },
    async run(s) {
      const gap = P(`const sc = Q.scroller(); sc.scrollTop = sc.scrollHeight; await P.frames(2); sc.scrollTop = sc.scrollHeight; await P.frames(2);
        const rows = Q.rows(); const last = rows[rows.length - 1].getBoundingClientRect().bottom; const dock = Q.dock().getBoundingClientRect().top;
        return { lastRowBottom: Math.round(last), dockTop: Math.round(dock), gap: Math.round(dock - last), distance: Q.distance() };`);
      const rest = await s.eval(gap);
      const height = await s.eval(P(`return await P.grow(10);`));
      const grown = await s.eval(gap);
      return { pass: rest.gap >= 24 && grown.gap >= 24, rest, grown: { ...grown, textareaHeight: Math.round(height) } };
    },
  },

  "composer-row": {
    about: "The composer control row stays one line (no wrap, no spill, one band) for composer widths 420–820 px in 40 px steps, while running (Steer) and idle (Send).",
    defaults: { scenario: "running", stream: "0" },
    async run(s) {
      const widths = Array.from({ length: 11 }, (_, i) => 420 + i * 40);
      const results = [];
      for (const state of ["running", "idle"]) {
        if (state === "idle") await s.eval(P(`await P.stopActivity();`));
        for (const width of widths) {
          const m = await s.eval(P(`const card = Q.card(); card.style.width = "${width}px"; card.style.maxWidth = "none"; card.style.flex = "none"; await P.frames(2);
            const w = Math.round(card.getBoundingClientRect().width); const out = await (${rowLineExpr}); return out && { ...out, width: w };`));
          results.push({ state, target: width, ...(m ?? { width: null, bad: ["no [data-probe=composer] .composer-row"] }) });
        }
      }
      await s.eval(P(`const card = Q.card(); card.style.width = card.style.maxWidth = card.style.flex = ""; await P.frames(1);`));
      results.forEach((x) => x.width !== null && Math.abs(x.width - x.target) > 1 && x.bad.push(`card is ${x.width} px, not ${x.target} px`));
      const failed = results.filter((x) => x.bad.length);
      return { pass: failed.length === 0, checked: results.length, heights: [...new Set(results.map((x) => x.height))], failed };
    },
  },

  "chrome-overflow": {
    about: "No chrome element overflows; no leaf's text wraps to a second line (W nowrap, H other) or is cut by its box without an ellipsis (C), measured on the text, not the box height; nothing in the traffic-light zone 0–80×0–48; no horizontal page/transcript overflow. --scope limits to one subtree.",
    defaults: { scenario: "long-run", stream: "0" },
    async run(s, opts) {
      return s.eval(overflowExpr(opts.scope));
    },
  },

  restore: {
    about: "Wheel up 400 px in A, switch to B and back: the first visible row and its offset return (±2 px); also after a reload (localStorage).",
    defaults: { scenario: "long-run", stream: "0", other: "c-release" },
    async run(s, opts) {
      await s.wheelScroller(-400);
      const before = await s.eval(P(`await new Promise((r) => setTimeout(r, 300)); return { anchor: Q.anchor(), distance: Q.distance() };`));
      const selected = await s.eval("window.__preview.selected");
      const key = JSON.stringify(before.anchor?.key ?? "");
      const back = await s.eval(P(`await P.select(${JSON.stringify(opts.other)}); await P.select(${JSON.stringify(selected)}); await P.frames(2); return { offset: Q.offsetOf(${key}), anchor: Q.anchor(), distance: Q.distance() };`));
      await s.goto({ ...opts, keep: "1" });
      const reload = await s.eval(P(`await P.frames(2); return { offset: Q.offsetOf(${key}), anchor: Q.anchor(), distance: Q.distance() };`));
      const drift = (x) => (x.offset === null || !before.anchor ? null : Math.round(x.offset - before.anchor.offset));
      const switchDrift = drift(back);
      const reloadDrift = drift(reload);
      return { pass: !!before.anchor && within(switchDrift, 2) && within(reloadDrift, 2), before, afterSwitch: { ...back, drift: switchDrift }, afterReload: { ...reload, drift: reloadDrift } };
    },
  },

  "reading-anchor": {
    about: "READING keeps the first visible row within 2 px across 10 appends, a run start/finish (fold) and image loads above and below it (an <img> without size inserted into a mounted row; no attachment fixture), and shows the Latest pill with a count.",
    defaults: { scenario: "long-run", stream: "0" },
    async run(s) {
      await s.eval(P(`const sc = Q.scroller(); sc.scrollTop = sc.scrollHeight; await P.frames(2);`));
      await s.wheelScroller(-400);
      const before = await s.eval(P(`await new Promise((r) => setTimeout(r, 300)); return { anchor: Q.anchor(), distance: Q.distance() };`));
      const key = JSON.stringify(before.anchor?.key ?? "");
      const steps = [];
      const measure = async (step) => {
        const m = await s.eval(P(`await P.frames(2); return { offset: Q.offsetOf(${key}), pill: Q.pill() };`));
        steps.push({ step, ...m, drift: m.offset === null || !before.anchor ? null : Math.round(m.offset - before.anchor.offset) });
      };
      for (let i = 1; i <= 10; i++) {
        await s.eval(P(`await P.append(1);`));
        await measure(`append ${i}`);
      }
      await s.eval(P(`await P.toggleLive();`));
      await measure("run starts");
      await s.eval(P(`await P.toggleLive();`));
      await measure("run finishes (fold)");
      for (const where of ["above", "below"]) {
        await s.eval(P(`const rows = Q.rows(); const at = rows.findIndex((r) => r.dataset.key === ${key}); const row = rows[${where === "above" ? "at - 1" : "at + 1"}];
          const img = new Image(); img.src = "data:image/svg+xml," + encodeURIComponent('<svg xmlns="http://www.w3.org/2000/svg" width="640" height="200"/>');
          await new Promise((ok) => { img.onload = ok; row.appendChild(img); });`));
        await measure(`image load ${where}`);
      }
      const pill = steps[steps.length - 1].pill;
      return { pass: !!before.anchor && steps.every((x) => within(x.drift, 2)) && /\d+ new/.test(pill ?? ""), pill, before, maxDrift: Math.max(...steps.map((x) => Math.abs(x.drift ?? Infinity))), steps };
    },
  },

  "composer-type": {
    about: "Real key presses in the composer (Chrome: CDP; --engine webkit: native AppKit events) — 16 × (a, b, Shift+Return), then 6 × Backspace — never move the transcript, and the draft grows to min(40% of the window, 12 lines): FOLLOWING keeps distance ≤ 1 px, READING (near the bottom and 400 px up) keeps the anchor within 1 px, at the first frame after every key and in every scroll event in between; no ancestor or the page scrolls; the mode never changes; the typed text lands.",
    defaults: { scenario: "long-run", stream: "0" },
    async run(s) {
      const keys = [...Array.from({ length: 16 }, () => [["a"], ["b"], ["Enter", true]]).flat(), ...Array.from({ length: 6 }, () => ["Backspace"])];
      const expected = "ab\n".repeat(16).slice(0, -6);
      // R records, between two samples, every scroll event (scroller, ancestors, page) and the scroller's scrollTop at every frame.
      const install = P(`const area = document.querySelector("[data-probe=composer] textarea, .composer textarea"); area.focus();
        const sc = Q.scroller(); const a0 = Q.anchor(); let seen = []; let frames = [];
        const name = (t) => t === document || t === document.documentElement ? "page" : t === sc ? "scroller" : t === area ? "textarea" : (t.className || t.tagName);
        const onScroll = (e) => seen.push({ on: name(e.target), top: Math.round((e.target === document ? document.scrollingElement : e.target).scrollTop), distance: Q.distance(), drift: a0 ? Q.offsetOf(a0.key) - a0.offset : null });
        addEventListener("scroll", onScroll, true);
        // One entry per rendered frame, measured in a task after the frame (rAF callbacks run before layout and the ResizeObserver).
        let raf = requestAnimationFrame(function tick() { setTimeout(() => frames.push({ distance: Q.distance(), drift: a0 ? Q.offsetOf(a0.key) - a0.offset : null })); raf = requestAnimationFrame(tick); });
        const ancestors = () => { const out = {}; for (let el = area.parentElement; el; el = el.parentElement) if (el !== sc && el.scrollTop) out[el.className || el.tagName] = el.scrollTop; return out; };
        window.__typing = {
          area, a0,
          sample(k) {
            const s = { k, len: area.value.length, top: Math.round(sc.scrollTop), sh: sc.scrollHeight, ch: sc.clientHeight, distance: Q.distance(), drift: a0 ? Q.offsetOf(a0.key) - a0.offset : null,
              pill: Q.pill() !== null, h: Math.round(area.getBoundingClientRect().height), taTop: Math.round(area.scrollTop), dock: Math.round(Q.dock().getBoundingClientRect().height),
              page: document.scrollingElement.scrollTop, ancestors: ancestors(), caret: area.scrollHeight - area.clientHeight - area.scrollTop <= parseFloat(getComputedStyle(area).lineHeight) / 2, events: seen, frames };
            seen = []; frames = [];
            return s;
          },
          stop() { removeEventListener("scroll", onScroll, true); cancelAnimationFrame(raf); },
        };
        return a0;`);
      // Sampled after the first frame that follows the key has rendered (rAF, then a task): what the owner saw.
      const sample = (k) => P(`await new Promise((r) => requestAnimationFrame(() => setTimeout(r, 0))); return window.__typing.sample(${JSON.stringify(k)});`);
      const type = async () => {
        const anchor = await s.eval(install);
        const samples = [];
        for (const [key, shift] of keys) {
          await s.key(key, { shift });
          samples.push(await s.eval(sample(shift ? "⇧↩" : key)));
        }
        const end = await s.eval(P(`const t = window.__typing; t.stop(); const v = t.area.value; const cs = getComputedStyle(t.area);
          const cap = Math.min(innerHeight * 0.4, 12 * parseFloat(cs.lineHeight) + parseFloat(cs.paddingTop) + parseFloat(cs.paddingBottom));
          t.area.value = ""; t.area.dispatchEvent(new Event("input", { bubbles: true })); await P.frames(2); return { v, cap: Math.floor(cap), empty: Math.round(t.area.getBoundingClientRect().height) };`));
        return { anchor, textOk: end.v === expected, cap: end.cap, emptyHeight: end.empty, samples };
      };
      const following = (await s.eval(P(`const sc = Q.scroller(); sc.scrollTop = sc.scrollHeight; await P.frames(2); return Q.pill();`))) === null ? await type() : null;
      const phases = { following };
      // READING 30 px above the bottom: the wheel moves 100 px, then the view settles 70 px lower without a gesture.
      for (const [up, down] of [[100, 70], [400, 0]]) {
        await s.eval(P(`const sc = Q.scroller(); sc.scrollTop = sc.scrollHeight; await P.frames(2);`));
        await s.wheelScroller(-up);
        await s.eval(P(`await new Promise((r) => setTimeout(r, 300)); Q.scroller().scrollTop += ${down}; await new Promise((r) => setTimeout(r, 300));`));
        phases[`reading ${up - down}`] = await type();
      }
      // Every observation: the sample itself, each frame and each scroll event since the previous sample.
      const all = (p) => (p ? p.samples.flatMap((x) => [x, ...x.frames, ...x.events]) : []);
      const worst = (p, f) => (p ? Math.max(...all(p).map((x) => Math.abs(f(x) ?? Infinity))) : Infinity);
      const maxDistance = worst(phases.following, (x) => x.distance);
      const maxDrift = Math.max(worst(phases["reading 30"], (x) => x.drift), worst(phases["reading 400"], (x) => x.drift));
      const samples = Object.values(phases).flatMap((p) => p?.samples ?? []);
      const strayScroll = samples.some((x) => x.page || Object.keys(x.ancestors).length || x.events.some((e) => !["scroller", "textarea"].includes(e.on)));
      const modeStable = !!phases.following && phases.following.samples.every((x) => !x.pill) && ["reading 30", "reading 400"].every((k) => phases[k].samples.every((x) => x.pill));
      const grew = phases.following ? Math.max(...phases.following.samples.map((x) => x.h)) - phases.following.samples[0].h : 0;
      // The draft grows to min(40% of the window, 12 lines) and shrinks back to one line when cleared.
      const capOk = Object.values(phases).every((p) => p && Math.abs(Math.max(...p.samples.map((x) => x.h)) - p.cap) <= 1 && p.emptyHeight === p.samples[0].h);
      // Past the 12-line cap the textarea scrolls; the caret line at the end stays in view (the browser reveals the caret, not the whole line box).
      const caret = samples.every((x) => x.caret);
      const textOk = Object.values(phases).every((p) => p?.textOk);
      // The per-key detail is long; keep the frames and events only where something moved.
      for (const x of samples) {
        if (x.frames.every((f) => Math.abs(f.distance - x.distance) <= 1 && Math.abs((f.drift ?? 0) - (x.drift ?? 0)) <= 1)) x.frames = x.frames.length;
        x.events = x.events.filter((e) => e.on !== "textarea");
      }
      return { pass: maxDistance <= 1 && maxDrift <= 1 && modeStable && grew > 0 && capOk && caret && textOk && !strayScroll, engine: s.engine, maxDistance, maxDrift, modeStable, strayScroll, textareaGrowth: grew, capOk, caretInView: caret, textOk, phases };
    },
  },

  "report-toggle": {
    about: "Show more / Show less on a subagent report card keeps the view stable: READING keeps the anchor (a row above the card, then the card itself) within 2 px; in FOLLOWING the card's top stays within 2 px or the view stays at the bottom.",
    defaults: { scenario: "report-card", stream: "0" },
    async run(s, opts) {
      const card = `const card = [...document.querySelectorAll(".notice")].find((n) => n.textContent.includes("fix-checkout")).closest("[data-key]"); const more = () => card.querySelector(".excerpt-more");`;
      const toggle = (watch) => P(`${card} const key = ${watch}; const before = Q.offsetOf(key); const out = [];
        for (const step of ["Show more", "Show less"]) { more().click(); await P.frames(2); out.push({ step, label: more().textContent, drift: Q.offsetOf(key) - before, distance: Q.distance(), cardTop: Q.offsetOf(card.dataset.key), reading: Q.pill() !== null }); }
        return { key, before, out };`);
      const phases = {};
      await s.eval(P(`const sc = Q.scroller(); sc.scrollTop = sc.scrollHeight; await P.frames(2);`));
      await s.wheelScroller(-200);
      await s.eval(P(`await new Promise((r) => setTimeout(r, 300));`));
      phases.readingAbove = await s.eval(toggle(`Q.anchor().key`));
      await s.eval(P(`${card} Q.scroller().scrollTop += Q.offsetOf(card.dataset.key) + 10; await new Promise((r) => setTimeout(r, 300));`));
      phases.readingCard = await s.eval(toggle(`card.dataset.key`));
      await s.goto({ ...opts });
      phases.following = await s.eval(P(`await P.frames(2); ${card} const top0 = Q.offsetOf(card.dataset.key); const out = [];
        for (const step of ["Show more", "Show less"]) { more().click(); await P.frames(2); out.push({ step, distance: Q.distance(), cardDrift: Q.offsetOf(card.dataset.key) - top0 }); }
        return { top0, out };`));
      const reading = [phases.readingAbove, phases.readingCard].flatMap((p) => p.out);
      const maxDrift = Math.max(...reading.map((x) => Math.abs(x.drift ?? Infinity)));
      const followingOk = phases.following.out.every((x) => Math.abs(x.cardDrift) <= 2 || x.distance <= 1);
      const labels = reading.map((x) => x.label).join(",") === "Show less,Show more,Show less,Show more";
      return { pass: maxDrift <= 2 && followingOk && labels && reading.every((x) => x.reading), maxDrift, followingOk, labels, phases };
    },
  },

  "live-line": {
    about: "The live status line shows Working within one frame of run.started, shows the newest tool.started activity, its timer changes no geometry over 5 s, and it is hidden when the conversation has no run, subagent or shell (in running after __preview.stopActivity(), and in long-run before and after a run; spec §5.3).",
    defaults: { scenario: "running", stream: "0" },
    async run(s, opts) {
      const working = `return /Working/.test(Q.live()?.textContent ?? "");`;
      await s.eval(P(`await P.toggleLive(); await P.frames(2);`));
      const background = await s.eval(P(`return Q.live()?.textContent.trim() ?? null;`));
      const appeared = await s.eval(P(`window.__preview.toggleLive(); await P.frames(1); ${working}`));
      const activity = await s.eval(P(`await P.append(1); await P.frames(2); return Q.live()?.textContent.trim() ?? null;`));
      const samples = await s.eval(P(`const out = []; for (let i = 0; i < 11; i++) { out.push({ live: Q.rect(Q.live()), card: Q.rect(Q.card()), text: Q.live()?.textContent.trim().slice(0, 60) ?? null }); await new Promise((r) => setTimeout(r, 500)); } return out;`));
      const geometry = samples.map((x) => JSON.stringify([x.live, x.card]));
      const stable = !!samples[0].live && geometry.every((g) => g === geometry[0]);
      const ticks = new Set(samples.map((x) => x.text)).size;
      const hiddenAfterStop = await s.eval(P(`await P.stopActivity(); await P.frames(2); return !Q.live();`));
      await s.goto({ ...opts, scenario: "long-run" });
      const idle = await s.eval(P(`await P.frames(2); const before = !Q.live(); window.__preview.toggleLive(); await P.frames(1); const shown = !!Q.live(); await P.toggleLive(); await P.frames(2); return { before, shown, after: !Q.live() };`));
      const hidden = idle.before && idle.after;
      return { pass: hidden && hiddenAfterStop && idle.shown && appeared && /python|bash|Read|Edit|call|Spawn/.test(activity ?? "") && stable, hiddenWhenIdle: hidden, hiddenAfterStop, idleRun: idle, backgroundOnly: background, appearsWithinOneFrame: appeared, activity, geometryStable: stable, distinctTexts: ticks, first: samples[0], last: samples[samples.length - 1] };
    },
  },
};
