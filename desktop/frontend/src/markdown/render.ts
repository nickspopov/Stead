// Message Markdown: markdown-it with
// raw HTML off, then DOMPurify, then one innerHTML sink per message. Links keep
// only http/https/mailto; only scheme URLs are linkified, and a URL shown as its
// own text is middle-truncated at 60 chars; images are never fetched; fenced
// code gets a language label, Wrap, Copy, highlight.js for a fixed language set
// and "Show all N lines" above 60vh. Long path-like tokens are split into
// segments that break only after "/"; tables scroll in their own box.

import DOMPurify from "dompurify";
import hljs from "highlight.js/lib/core";
import bash from "highlight.js/lib/languages/bash";
import css from "highlight.js/lib/languages/css";
import diff from "highlight.js/lib/languages/diff";
import go from "highlight.js/lib/languages/go";
import javascript from "highlight.js/lib/languages/javascript";
import json from "highlight.js/lib/languages/json";
import markdown from "highlight.js/lib/languages/markdown";
import python from "highlight.js/lib/languages/python";
import sql from "highlight.js/lib/languages/sql";
import typescript from "highlight.js/lib/languages/typescript";
import xml from "highlight.js/lib/languages/xml";
import yaml from "highlight.js/lib/languages/yaml";
import MarkdownIt from "markdown-it";
import { taskLists } from "./tasklist";
import "../ui/content.css";

const languages = { bash, css, diff, go, javascript, json, markdown, python, sql, typescript, xml, yaml };
for (const [name, lang] of Object.entries(languages)) {
  hljs.registerLanguage(name, lang);
}

/** Blocks larger than this are shown as plain mono. */
export const maxHighlightBytes = 64 << 10;

const safeLink = /^(?:https?:|mailto:)/i;

const encoder = new TextEncoder();

/** highlight returns escaped HTML for code; unknown languages and big blocks stay plain. */
export function highlight(code: string, lang: string): string {
  if (lang && hljs.getLanguage(lang) && encoder.encode(code).length <= maxHighlightBytes) {
    return hljs.highlight(code, { language: lang, ignoreIllegals: true }).value;
  }
  return escapeHTML(code);
}

export function escapeHTML(s: string): string {
  return s.replace(/[&<>"']/g, (c) => `&#${c.charCodeAt(0)};`);
}

export interface Rendered {
  html: string;
  /** Original source of each fenced block, by data-code index; Copy uses these bytes. */
  codes: string[];
}

let codes: string[] = [];

/** Tokens at most this long never need a break opportunity. */
const segmentMin = 24;
/** Inline code at most this long stays on one line. */
export const inlineCodeMax = 32;
export const urlMax = 60;
/** A block taller than about 60vh (18 px lines) gets "Show all N lines". */
export const codeClampLines = 30;

/**
 * breakPaths escapes text and wraps each segment of a long token containing "/"
 * into an inline-block, so the line breaks only after a slash unless a segment
 * is wider than the line.
 */
export function breakPaths(text: string): string {
  return text
    .split(/(\S*\/\S*)/)
    .map((part, i) => {
      if (i % 2 === 0 || part.length <= segmentMin) {
        return escapeHTML(part);
      }
      return part
        .split(/(?<=\/)/)
        .map((seg) => `<span class="pseg">${escapeHTML(seg)}</span>`)
        .join("");
    })
    .join("");
}

/** middle keeps the head and tail of s within max characters. */
export function middle(s: string, max = urlMax): string {
  if (s.length <= max) {
    return s;
  }
  const tail = Math.floor((max - 1) / 2);
  return s.slice(0, max - 1 - tail) + "…" + s.slice(s.length - tail);
}

const md = new MarkdownIt({ html: false, linkify: true });
md.linkify.set({ fuzzyLink: false, fuzzyEmail: false, fuzzyIP: false });
md.validateLink = (url) => safeLink.test(url.trim());
md.use(taskLists);
md.core.ruler.push("long_urls", (state) => {
  for (const block of state.tokens) {
    const ts = block.children ?? [];
    for (let i = 0; i + 1 < ts.length; i++) {
      const href = ts[i].type === "link_open" ? (ts[i].attrGet("href") ?? "") : "";
      const text = ts[i + 1];
      if (href && text.type === "text" && text.content.length > urlMax && (href === text.content || href === "mailto:" + text.content)) {
        text.content = middle(text.content);
        ts[i].attrSet("title", href);
      }
    }
  }
});
md.renderer.rules.text = (tokens, idx) => breakPaths(tokens[idx].content);
md.renderer.rules.code_inline = (tokens, idx) => {
  const code = tokens[idx].content;
  return code.length > inlineCodeMax ? `<code class="mono long">${breakPaths(code)}</code>` : `<code class="mono">${escapeHTML(code)}</code>`;
};
md.renderer.rules.table_open = () => `<div class="table-wrap"><table>`;
md.renderer.rules.table_close = () => `</table></div>`;
md.renderer.rules.image = (tokens, idx) => {
  const alt = tokens[idx].content;
  return `<span class="img-blocked" title="Images in messages are never fetched">Remote image blocked${alt ? ": " + escapeHTML(alt) : ""}</span>`;
};
md.renderer.rules.fence = (tokens, idx) => {
  const token = tokens[idx];
  const lang = token.info.trim().split(/\s+/)[0].toLowerCase();
  const index = codes.push(token.content) - 1;
  const label = lang ? escapeHTML(lang) : "text";
  const lines = token.content.replace(/\n$/, "").split("\n").length;
  return (
    `<div class="code-block" data-lang="${label}" data-code="${index}">` +
    `<div class="code-head"><span class="code-lang">${label}</span>` +
    `<button type="button" class="code-btn" data-action="wrap">Wrap</button>` +
    `<button type="button" class="code-btn" data-action="copy" data-code="${index}">Copy</button></div>` +
    `<pre><code class="hljs">${highlight(token.content, lang)}</code></pre>` +
    (lines > codeClampLines ? `<button type="button" class="code-btn code-all" data-expand>Show all ${lines} lines</button>` : "") +
    `</div>`
  );
};

// DOMPurify tests every attribute value against ALLOWED_URI_REGEXP: allow the
// three schemes and scheme-less values (class names, type="checkbox").
const purify = {
  ALLOWED_URI_REGEXP: /^(?:(?:https?|mailto):|[^a-z]|[a-z+.-]+(?:[^a-z+.\-:]|$))/i,
  FORBID_TAGS: ["img", "style", "form", "iframe", "svg", "math"],
};

/** renderMarkdown turns message text into sanitized HTML plus the sources of its code blocks. */
export function renderMarkdown(text: string, breaks = false): Rendered {
  codes = [];
  const env = {};
  const rendered = md.renderer.render(md.parse(text, env), { ...md.options, breaks }, env);
  const html = DOMPurify.sanitize(rendered, purify) as string;
  return { html, codes };
}

/**
 * openTarget answers the URL a click on a rendered link may open through the
 * OpenURL binding: http and https only. mailto and anything else stay inert.
 */
export function openTarget(anchor: Element): string | null {
  const href = anchor.getAttribute("href") ?? "";
  return /^https?:\/\//i.test(href) ? href : null;
}
