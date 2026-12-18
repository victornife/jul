/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { defineConfig, type Plugin } from "vite";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";
import { existsSync, readFileSync, readdirSync, writeFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const __dirname = dirname(fileURLToPath(import.meta.url));

function normalizeGeneratedAssets(directory: string): void {
  if (!existsSync(directory)) return;
  for (const entry of readdirSync(directory, { withFileTypes: true })) {
    const path = join(directory, entry.name);
    if (entry.isDirectory()) {
      normalizeGeneratedAssets(path);
    } else if (path.endsWith(".map")) {
      const sourceMap = JSON.parse(readFileSync(path, "utf8")) as {
        sourcesContent?: Array<string | null>;
      };
      sourceMap.sourcesContent = sourceMap.sourcesContent?.map((content) =>
        content === null ? null : content.replace(/\r\n?/g, "\n"),
      );
      writeFileSync(path, JSON.stringify(sourceMap));
    } else if (/\.(?:css|html|js)$/.test(path)) {
      writeFileSync(path, readFileSync(path, "utf8").replace(/\r\n?/g, "\n"));
    }
  }
}

function normalizeOutputLineEndings(): Plugin {
  return {
    name: "normalize-output-line-endings",
    enforce: "post",
    transformIndexHtml: {
      order: "pre",
      handler(html) {
        return html.replace(/\r\n?/g, "\n");
      },
    },
    closeBundle() {
      normalizeGeneratedAssets(resolve(__dirname, "..", "assets", "dist"));
    },
  };
}

export default defineConfig({
  plugins: [react(), tailwindcss(), normalizeOutputLineEndings()],
  base: "/",
  root: resolve(__dirname),
  build: {
    outDir: resolve(__dirname, "..", "assets", "dist"),
    emptyOutDir: true,
    assetsDir: "assets",
    sourcemap: true,
    rollupOptions: {
      output: {
        manualChunks(id: string) {
          if (
            id.includes("node_modules/react") ||
            id.includes("node_modules/react-dom") ||
            id.includes("node_modules/react-router-dom")
          ) {
            return "vendor";
          }
          if (id.includes("node_modules/@tanstack/react-query")) {
            return "query";
          }
        },
      },
    },
  },
  resolve: {
    alias: {
      "@": resolve(__dirname, "src"),
    },
  },
});
