import { existsSync } from "node:fs";
import { resolve } from "node:path";
import { defineConfig } from "vite";
import preact from "@preact/preset-vite";

// Fixture preview of the real app (no daemon, no Wails window).
// scripts/preview.mjs passes a per-run --outDir; never builds into the committed dist/.
// preview/gallery.html (W1) is an input once it exists.
const pages = ["index", "gallery", "board", "web"].filter((p) => existsSync(resolve(import.meta.dirname, "preview", `${p}.html`)));

export default defineConfig({
  root: "preview",
  base: "./",
  plugins: [preact()],
  build: {
    outDir: "../.preview-dist",
    emptyOutDir: true,
    sourcemap: false,
    rollupOptions: { input: Object.fromEntries(pages.map((p) => [p, resolve(import.meta.dirname, "preview", `${p}.html`)])) },
  },
});
