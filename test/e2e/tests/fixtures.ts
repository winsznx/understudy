import { test as base, expect, type Page } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";

// The session comes from global-setup.ts (storageState), so tests don't
// spend the /auth rate limit. In fixtures mode the keeper accepts the token
// "e2e"; against a live keeper, E2E_LOGIN_URL is a link from `understudy login`.
export async function signIn(_page: Page) {}

export async function expectAccessible(page: Page) {
  const results = await new AxeBuilder({ page })
    .withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"])
    .analyze();
  expect(results.violations, JSON.stringify(results.violations, null, 2)).toEqual([]);
}

export async function snap(page: Page, name: string) {
  await page.screenshot({ path: `test-results/states/${name}.png`, fullPage: true });
}

export const test = base;
export { expect };
