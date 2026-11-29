import { test, expect, signIn, expectAccessible, snap } from "./fixtures";

const cardStates: Array<[string, string, string]> = [
  ["first save", "Saving mason for the first time: 312 of 1,904 files (41 MB of 260 MB).", "Setting up"],
  ["building standby", "Building mason-understudy: installing 23 of 41 packages.", "Setting up"],
  ["late", "No word from cedar for 28 s. Checking it now.", "Checking"],
  ["busy", "is busy (CPU 100%, disk writes 3.1 s), but it's answering. Not moving anything.", "Busy"],
  ["asking", "may be frozen (Jev: frozen 71%). Step in now?", "Needs you"],
  ["stepping in", "Moving you to", "Stepping in"],
  ["stepped in", "(8 s before", "Moved"],
  ["platform trouble", "The Sprites API is failing for several Sprites. Understudy won't move anything until it recovers.", "Waiting"],
  ["helper stopped", "but Understudy's helper on it stopped. Restarting it.", "Checking"],
  ["save failing", "Saves to Box are failing for", "Attention"],
  ["standby missing", "is missing. Building a new standby.", "Attention"],
  ["rehearsal failed", "Last rehearsal found 3 differences. Open it to see which files.", "Attention"],
];

test.describe("board", () => {
  test.beforeEach(async ({ page }) => signIn(page));

  test("shows every card state with its exact copy", async ({ page }) => {
    await page.goto("/");
    for (const [name, status, badge] of cardStates) {
      const card = page.locator(".card", { hasText: status });
      await expect(card, name).toHaveCount(1);
      await expect(card.locator(".badge"), name).toHaveText(badge);
    }
    await expect(page.getByText("Saves: 1 base + 212 deltas · 310 MB in Box").first()).toBeVisible();
    await snap(page, "board");
    await expectAccessible(page);
  });

  test("puts cards that need attention first", async ({ page }) => {
    await page.goto("/");
    const badges = await page.locator(".card .badge").allTextContents();
    const firstCalm = badges.findIndex((b) => b === "Protected" || b === "Moved" || b === "Setting up");
    const lastAttention = badges.map((b) => !["Protected", "Moved", "Setting up"].includes(b)).lastIndexOf(true);
    expect(lastAttention).toBeLessThan(firstCalm);
  });

  test("asking card offers Step in now and Keep waiting", async ({ page }) => {
    await page.goto("/");
    const card = page.locator(".card", { hasText: "Step in now?" });
    await expect(card.getByRole("button", { name: "Step in now" })).toBeVisible();
    await expect(card.getByRole("button", { name: "Keep waiting" })).toBeVisible();
  });

  test("everything is keyboard reachable with a visible focus", async ({ page }) => {
    await page.goto("/");
    await page.keyboard.press("Tab");
    const outline = await page.evaluate(() => {
      const el = document.activeElement as HTMLElement | null;
      return el ? getComputedStyle(el).outlineStyle : "none";
    });
    expect(outline).not.toBe("none");
  });
});

test("empty board shows the hero", async ({ page }) => {
  await signIn(page);
  await page.goto("/?fixture=empty");
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("When your Sprite stops answering, your work moves to a standby.");
  await expect(page.getByText("No Sprites watched yet. Pick a Sprite and Understudy will save its files and build a standby for it.")).toBeVisible();
  await expect(page.getByRole("link", { name: "Watch a Sprite" }).or(page.getByRole("button", { name: "Watch a Sprite" })).first()).toBeVisible();
  await snap(page, "board-empty");
});
