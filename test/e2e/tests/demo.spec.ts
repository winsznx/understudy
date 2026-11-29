import { test, expect } from "./fixtures";

// These run signed out.
test.use({ storageState: { cookies: [], origins: [] } });

test("demo board is read-only and shows demo Sprites only", async ({ page, request }) => {
  await page.goto("/demo");
  await expect(page.getByText("Live demo board. These are test Sprites the Understudy team freezes on purpose to show what happens.")).toBeVisible();
  await expect(page.getByRole("button")).toHaveCount(0);
  await expect(page.locator("form")).toHaveCount(0);
  const html = await (await request.get("/demo")).text();
  expect(html).not.toContain("secret-sprite");
});

test("owner API refuses unauthenticated requests", async ({ request }) => {
  for (const path of ["/api/v1/sprites", "/api/v1/org-sprites", "/api/v1/setup", "/api/v1/events"]) {
    const resp = await request.get(path);
    expect(resp.status(), path).toBe(401);
  }
});

test("security headers are present", async ({ request }) => {
  const resp = await request.get("/demo");
  const h = resp.headers();
  expect(h["content-security-policy"]).toContain("default-src 'self'");
  expect(h["content-security-policy"]).toContain("frame-ancestors 'none'");
  expect(h["x-content-type-options"]).toBe("nosniff");
  expect(h["referrer-policy"]).toBe("no-referrer");
});
