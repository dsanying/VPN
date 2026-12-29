import { defineConfig, type UserConfig } from "vite";
import react, { reactCompilerPreset } from "@vitejs/plugin-react";
import babel from "@rolldown/plugin-babel";
import path from "node:path";

const isUITestBuild = process.env.FRONTEND_UI_TEST === "1";
export default defineConfig((): UserConfig => ({
  root: import.meta.dirname,
  base: "./",
  plugins: [react(), babel({ presets: [reactCompilerPreset()] })],
  resolve: { dedupe: ["react", "react-dom", "zustand", "i18next"], alias: { "@": path.resolve(import.meta.dirname, "./src"), "@shared": path.resolve(import.meta.dirname, "../src/shared") } },
  server: { port: 5173, strictPort: true, watch: { ignored: ["**/.playwright/**", "**/dist/**"] } },
  build: {
    emptyOutDir: true,
    outDir: path.resolve(import.meta.dirname, isUITestBuild ? "dist" : "../dist/renderer"), sourcemap: false,
    rolldownOptions: {
      input: isUITestBuild ? {
        app: path.resolve(import.meta.dirname, "index.html"),
        "tests/ui/client-contract-fixture": path.resolve(import.meta.dirname, "tests/ui/client-contract-fixture.html"),
      } : {app:path.resolve(import.meta.dirname,"index.html")},
      output: {
        // Renderer error reporting goes through console.error -> Electron console-message -> app.log.
        // Dropping console.* in production made renderer crashes (e.g. a bad selected node) a silent
        // black screen with only RENDERER_READY in the log, so keep console calls in release builds.
        minify: { compress: { dropConsole: false, dropDebugger: true } },
      },
    },
    chunkSizeWarningLimit: 3000,
  },
}));
