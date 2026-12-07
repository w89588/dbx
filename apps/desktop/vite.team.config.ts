import { defineConfig } from "vite";
import vue from "@vitejs/plugin-vue";
import { resolve } from "node:path";

// Intentionally separate from the standard entry: never boot the desktop stores.
export default defineConfig({
  plugins: [vue()],
  publicDir: false,
  define: { "process.env.NODE_ENV": JSON.stringify("production") },
  resolve: { alias: { "@": resolve(import.meta.dirname, "src") } },
  build: {
    outDir: resolve(import.meta.dirname, "../../team/workbench-dist"),
    emptyOutDir: true,
    lib: {
      entry: resolve(import.meta.dirname, "src/team/workbench.ts"),
      name: "DBXTeamWorkbench",
      formats: ["iife"],
      fileName: () => "workbench.js",
      cssFileName: "workbench",
    },
  },
});
