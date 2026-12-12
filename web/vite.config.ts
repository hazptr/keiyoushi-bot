import tailwindcss from "@tailwindcss/vite";
import react from "@vitejs/plugin-react";
import type { Plugin } from "vite";
import { defineConfig } from "vitest/config";

// The bot's dashboard listener in development (DASHBOARD_LISTEN's default).
const bot = "http://127.0.0.1:8080";

// The CSP's script-src 'self' has no nonce or hash: a built page with an inline script would not run
// in the dashboard, so the build fails instead. Dev is exempt (the React refresh preamble is inline).
function noInlineScript(): Plugin {
  return {
    name: "no-inline-script",
    apply: "build",
    transformIndexHtml: {
      order: "post",
      handler(html, ctx) {
        for (const tag of html.match(/<script\b[^>]*>/gi) ?? []) {
          if (!/\ssrc=/i.test(tag)) {
            throw new Error(
              `${ctx.filename}: inline script ${tag}; the CSP allows only src scripts`,
            );
          }
        }
        return html;
      },
    },
  };
}

export default defineConfig({
  plugins: [react(), tailwindcss(), noInlineScript()],
  resolve: {
    // "@/…" imports (shadcn's layout) from tsconfig.json's paths.
    tsconfigPaths: true,
  },
  server: {
    host: "127.0.0.1",
    port: 5173,
    strictPort: true,
    // changeOrigin stays off: the bot's host check and cookies expect the Vite origin
    // (DASHBOARD_BASE_URL=http://localhost:5173), so the Host header passes through.
    proxy: {
      "/api": { target: bot, changeOrigin: false },
      "/auth": { target: bot, changeOrigin: false },
    },
  },
  build: {
    outDir: "dist",
    emptyOutDir: true,
  },
  test: {
    environment: "jsdom",
    restoreMocks: true,
    setupFiles: ["src/test/setup.ts"],
  },
});
