import { defineConfig } from "vitest/config";
import path from "node:path";
import { appIndex } from "./indexer/plugin.ts";

// The wiki's number and date tests expect en-US formatting; the workers inherit this, so a
// machine set to another locale runs them the same as CI.
process.env.LC_ALL = "en_US.UTF-8";

export default defineConfig({
  // The settings and docs indexes (indexer/), which the search tests read.
  plugins: [appIndex()],
  resolve: { alias: { "@": path.resolve(import.meta.dirname, "./src") } },
  // The keyboard shortcuts guide is read by a test that keeps it in step with the app.
  server: { fs: { allow: [import.meta.dirname, path.resolve(import.meta.dirname, "../docs/src/content/docs/guides")] } },
  test: {
    environment: "jsdom",
    // Page tests render a whole screen in jsdom: one to two seconds alone, five or more when the
    // suite runs on all cores beside other work. Each test still waits for what it asserts, so
    // the limit only has to outlast a loaded machine, not hide a hang.
    testTimeout: 30_000,
    hookTimeout: 30_000,
    include: ["src/**/*.test.ts", "src/**/*.test.tsx", "widget/**/*.test.ts"],
  },
});
