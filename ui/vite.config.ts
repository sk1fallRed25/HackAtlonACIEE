import path from "node:path";
import tailwindcss from "@tailwindcss/vite";
import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

// The hub embeds ../web into its binary (//go:embed web), so the build goes
// there. `npm run dev` serves the dashboard with hot reload and passes /api to
// a running hub (HUB=http://pi.local:8080 npm run dev for another one).
// Nothing is inlined as a data: URL: the hub's Content-Security-Policy allows
// fonts only from the hub itself.
export default defineConfig({
  plugins: [react(), tailwindcss()],
  resolve: { alias: { "@": path.resolve(import.meta.dirname, "./src") } },
  build: { outDir: "../web", emptyOutDir: true, assetsInlineLimit: 0 },
  server: { proxy: { "/api": process.env.HUB ?? "http://127.0.0.1:8080" } },
});
