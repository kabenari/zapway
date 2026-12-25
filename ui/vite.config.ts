import path from "node:path";
import { fileURLToPath } from "node:url";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";
import { defineConfig } from "vitest/config";

const here = path.dirname(fileURLToPath(import.meta.url));

export default defineConfig({
  base: "/",
  plugins: [react(), tailwindcss()],
  resolve: { alias: { "@": path.resolve(here, "src") } },
  build: {
    // The Go binary embeds this directory. `make ui` empties it first and keeps
    // .gitkeep, so Vite must not empty it itself.
    outDir: path.resolve(here, "../internal/admin/dist"),
    emptyOutDir: false,
    sourcemap: false,
  },
  server: {
    port: 5173,
    proxy: {
      // changeOrigin stays false: the cookie CSRF check compares Origin with
      // Host, so the proxy must keep the browser's Host header.
      "/api": { target: "http://127.0.0.1:8081", changeOrigin: false },
    },
  },
  test: {
    environment: "jsdom",
    setupFiles: ["src/test/setup.ts"],
    include: ["src/**/*.test.{ts,tsx}"],
    css: false,
  },
});
