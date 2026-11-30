import { test, expect, expectAccessible } from "./fixtures";
import type { Page } from "@playwright/test";

// The landing page is what a signed-out visitor sees at "/".
test.use({ storageState: { cookies: [], origins: [] } });

// Scroll through once so the scroll-triggered sections settle before a
// full-page capture, then return to the top.
async function settle(page: Page) {
  const height = await page.evaluate(() => document.body.scrollHeight);
  for (let y = 0; y < height; y += 400) {
    await page.evaluate((top) => window.scrollTo(0, top), y);
    await page.waitForTimeout(60);
  }
  await page.waitForTimeout(6000);
  await page.evaluate(() => window.scrollTo(0, 0));
  await page.waitForTimeout(300);
}

test("signed-out visitors get the landing page", async ({ page, request }) => {
  // Scroll reveals fade text in; axe scrolls while it checks contrast, so
  // check the settled page that reduced motion shows.
  await page.emulateMedia({ reducedMotion: "reduce" });
  const resp = await page.goto("/");
  expect(resp?.status()).toBe(200);
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("When your Sprite freezes, your work moves to a standby.");
  await expect(page.getByText("A personal agent for Fly.io Sprites · Built for Hacksgiving 2026")).toBeVisible();
  await expect(page.getByRole("link", { name: "See it live" }).first()).toHaveAttribute("href", "/demo");
  await expect(page.getByRole("link", { name: "GitHub" }).first()).toHaveAttribute("href", "https://github.com/winsznx/understudy");
  await expect(page.getByText("Checkpoints live inside the Sprite, so they freeze with it.")).toBeVisible();

  const html = await (await request.get("/")).text();
  expect(html).not.toMatch(/<script(?![^>]*\bsrc="\/static\/)[^>]*>/);
  expect(html).not.toMatch(/\sstyle=/);
  expect(html).not.toContain("<style");
  expect(html).not.toMatch(/\son[a-z]+=/);
  expect(html).not.toContain("secret-sprite");

  await expectAccessible(page);
});

test("the landing page is also at /about", async ({ page }) => {
  const resp = await page.goto("/about");
  expect(resp?.status()).toBe(200);
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("When your Sprite freezes, your work moves to a standby.");
});

for (const [name, width] of [["desktop", 1440], ["mobile", 390]] as const) {
  test(`landing screenshot, ${name}`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 });
    await page.goto("/");
    await settle(page);
    const overflow = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);
    expect(overflow).toBeLessThanOrEqual(0);
    await page.screenshot({ path: `test-results/states/landing-${name}.png`, fullPage: true });
  });
}
