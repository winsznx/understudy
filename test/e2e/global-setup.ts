import { chromium, type FullConfig } from "@playwright/test";

// Sign in once and reuse the session: the keeper rate-limits /auth/* to 10
// requests a minute per IP, as it should.
export default async function globalSetup(config: FullConfig) {
  const baseURL = config.projects[0].use.baseURL as string;
  const browser = await chromium.launch();
  const page = await browser.newPage({ baseURL });
  await page.goto(process.env.E2E_LOGIN_URL ?? "/auth/login?t=e2e");
  await page.context().storageState({ path: "test-results/.auth.json" });
  await browser.close();
}
