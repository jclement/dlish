// Builds the interface into dist/, which embed.go puts in the Go binary.
//
// With DLISH_MOCK=1, `vite` and `vite preview` answer /api from mock/ instead of a real server. The
// mock is a server plugin loaded only then, so nothing in mock/ can reach the bundle.
import tailwindcss from "@tailwindcss/vite";
import react from "@vitejs/plugin-react";
import { defineConfig } from "vitest/config";

const useMock = process.env.DLISH_MOCK === "1";
const realServer = `http://${process.env.DLISH_ADDR ?? "127.0.0.1:8425"}`;

export default defineConfig(async () => ({
  plugins: [react(), tailwindcss(), useMock && (await import("./mock/plugin.ts")).mockApi()],
  build: {
    // Data URLs would need an exception in the content security policy.
    assetsInlineLimit: 0,
    // The browsers that have everything the styles use, light-dark() being the newest.
    target: ["chrome123", "firefox120", "safari17.5"],
  },
  server: {
    host: "127.0.0.1",
    port: 8426,
    strictPort: true,
    proxy: useMock ? undefined : { "/api": realServer },
  },
  preview: { host: "127.0.0.1", port: 8427, strictPort: true },
  test: {
    environment: "jsdom",
    include: ["src/**/*.test.{ts,tsx}", "mock/**/*.test.ts"],
    setupFiles: ["src/test-setup.ts"],
    testTimeout: 20_000, // longer than one wait, see test-setup.ts
  },
}));
