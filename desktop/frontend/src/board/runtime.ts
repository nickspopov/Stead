// The board runtime: runs inside the sandboxed board iframe (no same origin, no
// network). It is serialized with Function.prototype.toString into the srcdoc,
// so it must not reference anything outside its own body.

/* eslint-disable @typescript-eslint/no-explicit-any */
export interface BoardBoot {
  state: Record<string, unknown>;
  template?: string;
  data?: unknown;
}

export function boardRuntime(boot: BoardBoot): void {
  const w = window as any;
  const up = parent; // board code may shadow window.parent
  const post = (message: Record<string, unknown>) => up.postMessage({ steadBoard: 1, ...message }, "*");
  let state: Record<string, any> = boot.state && typeof boot.state === "object" ? boot.state : {};
  let stateTimer: ReturnType<typeof setTimeout> | undefined;
  const flushState = () => {
    if (stateTimer !== undefined) {
      clearTimeout(stateTimer);
      stateTimer = undefined;
      post({ type: "state", state });
    }
  };
  let data: any = boot.data;
  let results: ((m: any) => void)[] = [];
  const watchers: ((data: any) => void)[] = [];
  let refresh = () => {};
  /** awaiting is true from a send until its result; settled runs after the result's listeners. */
  let awaiting = false;
  let settled = () => {};
  const filesPort: MessagePort | undefined = w.steadFilesPort; // this document's own, from board.html
  delete w.steadFilesPort;
  let fileSeq = 0;
  const fileCalls = new Map<number, { resolve: (v: any) => void; reject: (e: Error) => void; pieces: Blob[] }>();
  /** A file call resolves with the host's result or rejects with an Error whose code says why. */
  const file = (op: string, args: Record<string, unknown>) =>
    new Promise<any>((resolve, reject) => {
      const id = ++fileSeq;
      if (!filesPort) throw Object.assign(new Error("files are not available here"), { code: "unavailable" });
      filesPort.postMessage({ id, op, args }); // throws, so rejects, for a value that cannot be sent
      fileCalls.set(id, { resolve, reject, pieces: [] });
    });
  window.addEventListener("message", (e) => {
    if (e.source !== up || !e.data || e.data.steadBoard !== 1) return;
    if (e.data.type === "data") {
      data = e.data.data;
      refresh();
      watchers.forEach((l) => l(data));
    } else if (e.data.type === "sent" || e.data.type === "rejected") {
      results.forEach((l) => l(e.data));
      awaiting = false;
      settled();
    } else if (e.data.type === "drain") {
      flushState();
      post({ type: "drained" });
    }
  });
  if (filesPort) {
    filesPort.onmessage = ({ data: { id, result, error, piece } }) => {
      const call = fileCalls.get(id);
      if (piece) return void call?.pieces.push(new Blob([piece])); // out of this page's own memory at once
      fileCalls.delete(id);
      if (error) call?.reject(Object.assign(new Error(error.message), { code: error.code }));
      else call?.resolve(result?.type ? { path: result.path, blob: new Blob(call.pieces, { type: result.type }) } : result);
    };
  }

  function h(tag: string, attrs: Record<string, any> = {}, ...children: any[]): HTMLElement {
    const el = document.createElement(tag);
    for (const [k, v] of Object.entries(attrs)) {
      if (v === undefined || v === null || v === false) continue;
      if (k.startsWith("on")) el.addEventListener(k.slice(2), v);
      else if (k === "class") el.className = v;
      else el.setAttribute(k, v === true ? "" : String(v));
    }
    for (const c of children.flat()) {
      if (c !== undefined && c !== null && c !== false) el.append(c instanceof Node ? c : String(c));
    }
    return el;
  }
  const arr = (v: any): any[] => (Array.isArray(v) ? v : []);
  const str = (v: any): string => (v === undefined || v === null ? "" : String(v));

  const board = {
    h,
    state: {
      get: (): Record<string, any> => JSON.parse(JSON.stringify(state)),
      set(next: Record<string, any>) {
        state = JSON.parse(JSON.stringify(next ?? {}));
        clearTimeout(stateTimer);
        stateTimer = setTimeout(flushState, 50);
      },
    },
    /** send forwards a click-initiated action to Stead; the host drops sends without a recent owner click. */
    send(payload: unknown, options?: { label?: string }) {
      flushState();
      awaiting = true;
      post({ type: "send", payload: payload === undefined ? {} : payload, label: str(options?.label) || "Action" });
    },
    /** onResult receives {type: "sent"} or {type: "rejected", reason} for the last send. */
    onResult(listener: (m: any) => void) {
      results.push(listener);
    },
    /** onData calls listener with the current data now and again with every update. */
    onData(listener: (data: any) => void) {
      watchers.push(listener);
      listener(data);
    },
    /** files works with the folder the owner granted, by paths relative to it: with its text files, and with its media if the grant includes them. */
    files: {
      list: (path = "", options?: { recursive?: boolean }) => file("list", { path, recursive: !!options?.recursive }),
      read: (path: string) => file("read", { path }),
      search: (query: string) => file("search", { query }),
      write: (path: string, text: string, version: string) => file("write", { path, text, version }),
      create: (path: string, text = "") => file("create", { path, text }),
      rename: (path: string, to: string, version: string) => file("rename", { path, to, version }),
      remove: (path: string, version: string) => file("remove", { path, version }),
      /** readMedia resolves with {path, blob} for URL.createObjectURL; the board calls URL.revokeObjectURL when it is done. */
      readMedia: (path: string) => file("readMedia", { path }),
      createPicture: (path: string, blob: Blob) => file("createPicture", { path, blob }),
    },
    templates: {} as Record<string, (el: HTMLElement, data: any) => void>,
  };

  board.templates.table = (el, data) => {
    const columns = arr(data?.columns);
    el.append(
      h("table", { class: "stead-table" },
        h("thead", {}, h("tr", {}, columns.map((c) => h("th", {}, str(c))))),
        h("tbody", {}, arr(data?.rows).map((r) => h("tr", {}, arr(r).map((cell) => h("td", { class: typeof cell === "number" ? "num" : undefined }, str(cell))))))),
    );
  };

  board.templates.chart = (el, data) => {
    const ns = "http://www.w3.org/2000/svg";
    const s = (tag: string, attrs: Record<string, any>, text?: string) => {
      const n = document.createElementNS(ns, tag);
      Object.entries(attrs).forEach(([k, v]) => n.setAttribute(k, String(v)));
      if (text !== undefined) n.textContent = text;
      return n;
    };
    const labels = arr(data?.labels).map(str);
    const series = arr(data?.series);
    const values = series.flatMap((x) => arr(x.values).map(Number));
    const max = Math.max(1, ...values.filter((v) => isFinite(v)));
    const plot = h("div", { class: "stead-plot" });
    // Drawn at the plot's own CSS width (1 unit = 1 px), so axis text keeps its CSS size.
    const draw = () => {
      const W = Math.max(240, Math.round(plot.clientWidth) || 560), H = 240, L = 44, B = 28, T = 10;
      const pw = W - L - 10, ph = H - B - T;
      const svg = s("svg", { width: W, height: H, viewBox: `0 0 ${W} ${H}`, class: "stead-chart", role: "img", "aria-label": str(data?.title) || "Chart" });
      for (let i = 0; i <= 4; i++) {
        const y = T + ph - (ph * i) / 4;
        svg.append(s("line", { x1: L, x2: L + pw, y1: y, y2: y, class: "grid" }), s("text", { x: L - 6, y: y + 4, "text-anchor": "end", class: "axis" }, String(Math.round(((max * i) / 4) * 100) / 100)));
      }
      const step = pw / Math.max(1, labels.length);
      labels.forEach((l, i) => svg.append(s("text", { x: L + step * i + step / 2, y: H - 8, "text-anchor": "middle", class: "axis" }, l)));
      series.forEach((x, si) => {
        const vs = arr(x.values).map(Number);
        const color = `var(--hue-${(si % 6) + 1})`;
        if (data?.kind === "line") {
          const pts = vs.map((v, i) => `${L + step * i + step / 2},${T + ph - (ph * v) / max}`).join(" ");
          svg.append(s("polyline", { points: pts, fill: "none", stroke: color, "stroke-width": 2 }));
          vs.forEach((v, i) => svg.append(s("circle", { cx: L + step * i + step / 2, cy: T + ph - (ph * v) / max, r: 3, fill: color })));
        } else {
          const bw = (step * 0.7) / Math.max(1, series.length);
          vs.forEach((v, i) => svg.append(s("rect", { x: L + step * i + step * 0.15 + bw * si, y: T + ph - (ph * v) / max, width: bw, height: (ph * v) / max, fill: color, rx: 2 })));
        }
      });
      plot.replaceChildren(svg);
    };
    el.append(h("figure", { class: "stead-figure" }, data?.title ? h("figcaption", {}, str(data.title)) : null, plot,
      series.length > 1 ? h("div", { class: "stead-legend" }, series.map((x, si) => h("span", {}, h("i", { style: `background:var(--hue-${(si % 6) + 1})` }), str(x.name)))) : null));
    draw();
    let width = plot.clientWidth;
    const resize = new ResizeObserver(() => {
      if (!plot.isConnected) resize.disconnect(); // replaced by a data update
      else if (plot.clientWidth !== width) (width = plot.clientWidth), draw();
    });
    resize.observe(plot);
  };

  board.templates.todo = (el, data) => {
    const render = () => {
      const done: Record<string, boolean> = board.state.get().done ?? {};
      el.replaceChildren(
        ...arr(data?.groups).map((g) =>
          h("section", { class: "stead-group" }, g.title ? h("h3", {}, str(g.title)) : null,
            h("ul", { class: "stead-todo" }, arr(g.items).map((it) => {
              const id = str(it.id || it.text);
              const checked = id in done ? done[id] : !!it.done;
              return h("li", { class: checked ? "done" : undefined, "data-item": id },
                h("label", {}, h("input", { type: "checkbox", checked, onchange: (e: Event) => {
                  const next = board.state.get();
                  next.done = { ...(next.done ?? {}), [id]: (e.target as HTMLInputElement).checked };
                  board.state.set(next);
                  render();
                } }), h("span", {}, str(it.text)), it.note ? h("small", {}, str(it.note)) : null));
            })))),
      );
    };
    render();
  };

  board.templates.kanban = (el, data) => {
    const columns = arr(data?.columns);
    const render = () => {
      const moved: Record<string, string> = board.state.get().columns ?? {};
      const home: Record<string, string> = {};
      const cards: Record<string, any> = {};
      columns.forEach((c) => arr(c.cards).forEach((card) => ((home[str(card.id)] = str(c.id)), (cards[str(card.id)] = card))));
      const where = (id: string) => (moved[id] && columns.some((c) => str(c.id) === moved[id]) ? moved[id] : home[id]);
      const move = (id: string, column: string) => {
        const next = board.state.get();
        next.columns = { ...(next.columns ?? {}), [id]: column };
        board.state.set(next);
        render();
      };
      // Collapsing applies only where the columns stack (narrow strip, see .stead-kanban in document.ts).
      const collapsed: Record<string, boolean> = board.state.get().collapsed ?? {};
      const toggle = (column: string) => {
        const next = board.state.get();
        next.collapsed = { ...(next.collapsed ?? {}), [column]: !collapsed[column] };
        board.state.set(next);
        render();
      };
      el.replaceChildren(h("div", { class: "stead-kanban" }, columns.map((c, ci) => {
        const ids = Object.keys(cards).filter((id) => where(id) === str(c.id));
        return h("section", {
          class: collapsed[str(c.id)] ? "stead-col collapsed" : "stead-col", "data-column": str(c.id),
          ondragover: (e: DragEvent) => { e.preventDefault(); (e.currentTarget as HTMLElement).classList.add("over"); },
          ondragleave: (e: DragEvent) => (e.currentTarget as HTMLElement).classList.remove("over"),
          ondrop: (e: DragEvent) => { e.preventDefault(); const id = e.dataTransfer?.getData("text/plain"); if (id) move(id, str(c.id)); },
        }, h("h3", {}, h("button", { type: "button", class: "stead-col-toggle", "aria-expanded": String(!collapsed[str(c.id)]), onclick: () => toggle(str(c.id)) },
          str(c.title || c.id), h("span", { class: "count" }, String(ids.length)))),
        ids.map((id) => h("article", { class: "stead-card", draggable: "true", "data-card": id, ondragstart: (e: DragEvent) => e.dataTransfer?.setData("text/plain", id) },
          h("b", {}, str(cards[id].title)), cards[id].text ? h("p", {}, str(cards[id].text)) : null,
          h("div", { class: "stead-moves" },
            ci > 0 ? h("button", { type: "button", "aria-label": "Move left", onclick: () => move(id, str(columns[ci - 1].id)) }, "‹") : null,
            ci < columns.length - 1 ? h("button", { type: "button", "aria-label": "Move right", onclick: () => move(id, str(columns[ci + 1].id)) }, "›") : null))));
      })));
    };
    render();
  };

  board.templates.questionnaire = (el, data) => {
    const topics = arr(data?.topics);
    const questions = topics.flatMap((t) => arr(t.questions));
    const saved = () => board.state.get().answers ?? {};
    const answers: Record<string, { choice?: string; note?: string }> = {};
    questions.forEach((q) => {
      const s = saved()[str(q.id)];
      answers[str(q.id)] = s && typeof s === "object" ? { ...s } : { choice: q.recommended === undefined ? undefined : str(q.recommended) };
    });
    const save = () => board.state.set({ ...board.state.get(), answers });
    const status = h("span", { class: "stead-status", role: "status" });
    const value = (a: { choice?: string; note?: string }) => [a.choice, a.note?.trim()].filter(Boolean).join(" — ");
    const submit = h("button", { type: "button", class: "stead-primary", onclick: () => {
      const out: Record<string, string> = {};
      const skipped: string[] = [];
      questions.forEach((q) => (value(answers[str(q.id)]) ? (out[str(q.id)] = value(answers[str(q.id)])) : skipped.push(str(q.id))));
      status.textContent = "Sending…";
      board.send(skipped.length ? { answers: out, skipped } : { answers: out }, { label: str(data?.submit_label) || "Submit answers" });
    } }, str(data?.submit_label) || "Submit answers");
    board.onResult((m) => (status.textContent = m.type === "sent" ? "Sent to Stead" : `Not sent: ${str(m.reason)}`));
    el.replaceChildren(
      ...topics.map((t) => h("section", { class: "stead-topic" }, h("h2", {}, str(t.title)),
        arr(t.questions).map((q) => {
          const id = str(q.id);
          const a = answers[id];
          return h("fieldset", { class: "stead-q", "data-question": id },
            h("legend", {}, str(q.prompt)),
            q.context ? h("p", { class: "stead-context" }, str(q.context)) : null,
            arr(q.options).map((o) => h("label", { class: "stead-opt" },
              h("input", { type: "radio", name: `q-${id}`, value: str(o), checked: a.choice === str(o), onchange: () => ((a.choice = str(o)), save()) }),
              h("span", {}, str(o)), str(o) === str(q.recommended) ? h("em", {}, "Recommended") : null)),
            q.free_text === false ? null : h("textarea", { rows: 2, placeholder: arr(q.options).length ? "Comment (optional)" : "Your answer", oninput: (e: Event) => ((a.note = (e.target as HTMLTextAreaElement).value), save()) }, a.note ?? ""));
        }))),
      h("div", { class: "stead-submit" }, submit, status),
    );
  };

  /** sender sends one choice at a time from a template and calls done(true) when Stead took it, done(false) when not. */
  const sender = (status: HTMLElement, done: (sent: boolean) => void) => {
    let pending = false;
    board.onResult((m) => {
      if (!pending) return;
      pending = false;
      status.textContent = m.type === "sent" ? "" : `Not sent: ${str(m.reason)}`;
      done(m.type === "sent");
    });
    return {
      busy: () => pending,
      send(payload: unknown, label: string) {
        pending = true;
        status.textContent = "Sending…";
        board.send(payload, { label });
      },
    };
  };
  const head = (data: any) => [data?.prompt ? h("h2", { class: "stead-prompt" }, str(data.prompt)) : null, data?.context ? h("p", { class: "stead-context" }, str(data.context)) : null];

  board.templates.actions = (el, data) => {
    const buttons = arr(data?.buttons);
    const label = (b: any) => str(b.label || b.id);
    const status = h("span", { class: "stead-status", role: "status" });
    let picking = "";
    const out = sender(status, (sent) => {
      if (sent) board.state.set({ ...board.state.get(), choice: picking });
      render();
    });
    const render = () => {
      const chosen = buttons.find((b) => str(b.id) === str(board.state.get().choice));
      el.replaceChildren(h("section", { class: "stead-actions" }, head(data),
        h("div", { class: "stead-buttons" }, buttons.map((b) => {
          const id = str(b.id);
          const style = ["primary", "danger"].includes(b.style) ? `stead-${b.style}` : undefined;
          return h("button", { type: "button", class: style, "data-choice": id, "aria-pressed": chosen ? String(chosen === b) : undefined, disabled: !!chosen || out.busy(),
            onclick: () => ((picking = id), out.send({ choice: id }, label(b)), render()) }, label(b));
        })),
        chosen ? h("p", { class: "stead-chosen" }, `Chosen: ${label(chosen)}`) : status));
    };
    render();
  };

  board.templates.options = (el, data) => {
    const items = arr(data?.items);
    const ordered = [...items.filter((it) => it.recommended), ...items.filter((it) => !it.recommended)];
    const status = h("span", { class: "stead-status", role: "status" });
    let picking = "";
    const out = sender(status, (sent) => {
      if (sent) board.state.set({ ...board.state.get(), choice: picking });
      render();
    });
    const note = h("textarea", { rows: 2, placeholder: "Note (optional), sent with your pick", oninput: (e: Event) => board.state.set({ ...board.state.get(), note: (e.target as HTMLTextAreaElement).value }) }, str(board.state.get().note)) as HTMLTextAreaElement;
    const render = () => {
      const chosen = items.find((it) => str(it.id) === str(board.state.get().choice));
      note.disabled = !!chosen || out.busy();
      el.replaceChildren(h("section", { class: "stead-options" }, head(data),
        data?.free_text === false ? null : note,
        ordered.map((it) => {
          const id = str(it.id);
          return h("article", { class: chosen === it ? "stead-option chosen" : "stead-option", "data-option": id },
            h("div", { class: "stead-option-head" }, h("b", {}, str(it.title || it.id)), it.recommended ? h("em", {}, "Recommended") : null),
            it.text ? h("p", {}, str(it.text)) : null,
            h("button", { type: "button", class: it.recommended ? "stead-primary" : undefined, disabled: !!chosen || out.busy(),
              onclick: () => ((picking = id), out.send({ choice: id, note: data?.free_text === false ? "" : note.value.trim() }, str(it.title || it.id)), render()) }, chosen === it ? "Picked" : "Pick"));
        }),
        chosen ? h("p", { class: "stead-chosen" }, `Picked: ${str(chosen.title || chosen.id)}`) : status));
    };
    render();
  };

  // Defence in depth for nested frames; the sound guard is the patched native
  // handler (third_party/wails). Board code runs after this and can replace DOM
  // methods, so the removal uses methods captured here.
  const apply = Reflect.apply;
  const { remove, matches, attachShadow } = Element.prototype;
  const elementAll = Element.prototype.querySelectorAll;
  const fragmentAll = DocumentFragment.prototype.querySelectorAll;
  const shadowOf = Object.getOwnPropertyDescriptor(Element.prototype, "shadowRoot")!.get!;
  const observe = MutationObserver.prototype.observe;
  const framed = "iframe,frame,object,embed";
  const scrub = (node: Node) => {
    if (!(node instanceof Element || node instanceof DocumentFragment)) return;
    if (node instanceof Element && apply(matches, node, [framed])) {
      apply(remove, node, []);
      return;
    }
    const all: Element[] = [...apply(node instanceof Element ? elementAll : fragmentAll, node, ["*"])];
    if (node instanceof Element) all.push(node);
    for (const el of all) {
      if (apply(matches, el, [framed])) apply(remove, el, []);
      else {
        const root = apply(shadowOf, el, []);
        if (root) watch(root);
      }
    }
  };
  const watching = new WeakSet<Node>();
  const watch = (root: Node) => {
    if (watching.has(root)) return;
    watching.add(root);
    apply(observe, new MutationObserver((records) => records.forEach((r) => r.addedNodes.forEach(scrub))), [root, { childList: true, subtree: true }]);
    scrub(root);
  };
  Object.defineProperty(Element.prototype, "attachShadow", {
    value(this: Element, init: ShadowRootInit) {
      const root = apply(attachShadow, this, [init]);
      watch(root);
      return root;
    },
    writable: false,
    configurable: false,
  });
  watch(document);
  // An object URL keeps its file in memory, so the runtime ends those that the board
  // left; WebKit can keep the document itself until it next collects garbage.
  const { createObjectURL, revokeObjectURL } = URL;
  const objectURLs = new Set<string>();
  URL.createObjectURL = (object) => {
    const url = createObjectURL.call(URL, object);
    objectURLs.add(url);
    return url;
  };
  URL.revokeObjectURL = (url) => {
    objectURLs.delete(url);
    revokeObjectURL.call(URL, url);
  };
  // The parent replaces the frame when its document goes away (navigation away from the board).
  window.addEventListener("pagehide", () => {
    objectURLs.forEach((url) => revokeObjectURL.call(URL, url));
    post({ type: "left" });
  });
  w.SteadBoard = board;

  const lookup = (path: string) => path.split(".").reduce((v: any, k) => (v == null || !Object.hasOwn(v, k) ? undefined : v[k]), data);
  const fill = (text: string) =>
    text.replace(/\{\{\s*([\w$-]+(?:\.[\w$-]+)*)\s*\}\}/g, (match, path: string) => {
      if (data === undefined) return match;
      const v = lookup(path);
      return v !== null && typeof v === "object" ? JSON.stringify(v) : str(v);
    });
  /** bind fills {{ dotted.path }} in text and in progress value/max from data, as text only; nothing else binds. */
  const bind = () => {
    const filled: (() => void)[] = [];
    const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT, {
      acceptNode: (n) => (/^(SCRIPT|STYLE|TEXTAREA)$/.test(n.parentNode?.nodeName ?? "") ? NodeFilter.FILTER_REJECT : NodeFilter.FILTER_ACCEPT),
    });
    for (let n = walker.nextNode(); n; n = walker.nextNode()) {
      const node = n;
      const text = node.nodeValue ?? "";
      if (text.includes("{{")) filled.push(() => (node.nodeValue = fill(text)));
    }
    document.querySelectorAll("progress").forEach((p) =>
      ["value", "max"].forEach((a) => {
        const text = p.getAttribute(a);
        if (text?.includes("{{")) filled.push(() => p.setAttribute(a, fill(text)));
      }),
    );
    refresh = () => filled.forEach((f) => f());
    refresh();
  };
  /** Template controls are identified by these data attributes of the control and its ancestors, never by position. */
  const stableIDs = ["question", "option", "choice", "card", "column", "item"];
  const identity = (el: Element, root: Element) => {
    const parts: string[] = [];
    for (let n: Element | null = el; n && n !== root; n = n.parentElement) {
      for (const k of stableIDs) if (n.hasAttribute(`data-${k}`)) parts.push(`${k}=${n.getAttribute(`data-${k}`)}`);
    }
    parts.push(el.tagName, el.getAttribute("type") ?? "", el.getAttribute("value") ?? "", el.getAttribute("aria-label") ?? "");
    return JSON.stringify(parts);
  };
  /** mount renders the template and renders it again on each data update, keeping focus and selection on the same control.
   *  While a send awaits its result the update waits, so the template's pending choice still receives it. */
  const mount = () => {
    const root = document.getElementById("stead-board")!;
    const t = board.templates[boot.template!];
    if (!t) {
      root.textContent = `Unknown template ${boot.template}`;
      return;
    }
    let owned: ((m: any) => void)[] = [];
    let deferred = false;
    const render = () => {
      const was = document.activeElement as HTMLInputElement | null;
      const key = was && was !== root && root.contains(was) ? identity(was, root) : "";
      const selection = key && typeof was!.selectionStart === "number" ? ([was!.selectionStart, was!.selectionEnd, was!.selectionDirection] as const) : null;
      // The last send's outcome ("Not sent: …") belongs to the board, not to the data.
      const status = root.querySelector('[role="status"]')?.textContent;
      results = results.filter((l) => !owned.includes(l));
      const before = results.length;
      root.replaceChildren();
      t(root, data ?? {});
      owned = results.slice(before);
      const shown = root.querySelector('[role="status"]');
      if (shown && status) shown.textContent = status;
      if (!key) return;
      const next = [...root.querySelectorAll<HTMLInputElement>(was!.tagName)].find((el) => identity(el, root) === key);
      if (!next) return;
      next.focus({ preventScroll: true });
      if (selection) next.setSelectionRange(selection[0], selection[1], selection[2] ?? undefined);
    };
    refresh = () => {
      if (awaiting) deferred = true;
      else render();
    };
    settled = () => {
      if (deferred) (deferred = false), render();
    };
    render();
  };

  const run = boot.template ? mount : bind;
  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", run);
  else run();
}
