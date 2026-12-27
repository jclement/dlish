// End-to-end tests run the built interface, behind the content security policy it must live with,
// against the mock server. `mise run test:e2e` builds first.
import { defineConfig, devices } from "@playwright/test";

const baseURL = "http://127.0.0.1:8427";

export default defineConfig({
  testDir: "e2e",
  fullyParallel: true,
  workers: 3,
  forbidOnly: Boolean(process.env.CI),
  use: { baseURL, trace: "retain-on-failure" },
  webServer: {
    command: "bun run --bun preview",
    env: { DLISH_MOCK: "1" },
    url: baseURL,
    reuseExistingServer: !process.env.CI,
  },
  projects: [
    { name: "desk", use: { ...devices["Desktop Chrome"], viewport: { width: 1280, height: 900 } } },
    {
      name: "phone",
      use: {
        ...devices["Desktop Chrome"],
        viewport: { width: 390, height: 844 },
        hasTouch: true,
        isMobile: true,
      },
    },
  ],
});
