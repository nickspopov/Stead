import { defineConfig } from "vite";
import preact from "@preact/preset-vite";

// dist/ is committed and embedded by desktop/main.go, so the build must be
// reproducible: relative asset paths, hashed names, no source maps.
export default defineConfig({
  base: "./",
  plugins: [preact()],
  build: {
    outDir: "dist",
    emptyOutDir: true,
    sourcemap: false,
    license: { fileName: "THIRD-PARTY-LICENSES.md" },
    rollupOptions: {
      input: { index: "index.html", mermaid: "mermaid.html", board: "board.html", web: "web.html", boardWindow: "board-window.html" },
    },
  },
});
