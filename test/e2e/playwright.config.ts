import { defineConfig } from "@playwright/test";

// E2E_BASE_URL points at a keeper on a Sprite with live connectors. Without
// it, the suite starts a local keeper in fixtures mode, which serves every
// screen state from canned values so each state can be produced on demand.
const external = process.env.E2E_BASE_URL;
const port = 18080;

export default defineConfig({
  testDir: "tests",
  globalSetup: "./global-setup.ts",
  timeout: 30_000,
  retries: 0,
  reporter: [["list"], ["html", { open: "never" }]],
  use: {
    baseURL: external ?? `http://127.0.0.1:${port}`,
    screenshot: "only-on-failure",
    trace: "retain-on-failure",
    storageState: "test-results/.auth.json",
  },
  webServer: external
    ? undefined
    : {
        command: `go run ../../cmd/keeper --fixtures --listen 127.0.0.1:${port}`,
        url: `http://127.0.0.1:${port}/healthz`,
        reuseExistingServer: true,
        timeout: 120_000,
      },
});
