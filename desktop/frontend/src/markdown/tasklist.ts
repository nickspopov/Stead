// GFM task lists: "[ ] " / "[x] " at the start of a list item become disabled
// checkboxes. A core rule rewrites the tokens; raw HTML stays off.

import type { MarkdownIt } from "markdown-it";

const marker = /^\[([ xX])\](?: |$)/;

export function taskLists(md: MarkdownIt): void {
  md.core.ruler.after("inline", "task_lists", (state) => {
    const tokens = state.tokens;
    for (let i = 2; i < tokens.length; i++) {
      const inline = tokens[i];
      if (inline.type !== "inline" || tokens[i - 1].type !== "paragraph_open" || tokens[i - 2].type !== "list_item_open") {
        continue;
      }
      const first = inline.children?.[0];
      const m = first?.type === "text" ? marker.exec(first.content) : null;
      if (!first || !m) {
        continue;
      }
      first.content = first.content.slice(m[0].length);
      const box = new state.Token("task_checkbox", "input", 0);
      box.meta = { checked: m[1] !== " " };
      inline.children!.unshift(box);
      tokens[i - 2].attrJoin("class", "task-item");
    }
  });
  md.renderer.rules.task_checkbox = (tokens, idx) =>
    `<input type="checkbox" disabled${(tokens[idx].meta as { checked: boolean }).checked ? " checked" : ""}> `;
}
