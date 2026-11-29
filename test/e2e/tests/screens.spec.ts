import { test, expect, signIn, expectAccessible, snap } from "./fixtures";

test.beforeEach(async ({ page }) => signIn(page));

test("sprite detail shows timeline, signals with text, saves and never copied", async ({ page }) => {
  await page.goto("/sprites/mason");
  await expect(page.getByRole("button", { name: "Step in now" })).toBeVisible();
  await expect(page.getByRole("button", { name: "Run a rehearsal" })).toBeVisible();
  await expect(page.getByRole("button", { name: "Stop watching" })).toBeVisible();
  await expect(page.getByText(/Disk writes: median \d+ ms, worst/)).toBeVisible();
  await expect(page.getByText("secret pattern: GitHub token")).toBeVisible();
  await snap(page, "detail");
  await expectAccessible(page);
});

test("step in now asks for confirmation", async ({ page }) => {
  await page.goto("/sprites/mason");
  await page.getByRole("button", { name: "Step in now" }).click();
  await expect(page.getByText("Move to mason-understudy now? mason will be left as it is.")).toBeVisible();
});

test("stepping in shows the step list", async ({ page }) => {
  await page.goto("/incidents/1");
  await expect(page.getByText("Confirmed mason is frozen (2 checks failed, Jev: frozen 93%)")).toBeVisible();
  await expect(page.getByText("Restored files: save #213 (14:02:11), 1,904 files, all checksums match")).toBeVisible();
  await expect(page.getByText("You're on mason-understudy.").first()).toBeVisible();
  await expect(page.getByText("sprite console -s mason-understudy").first()).toBeVisible();
  await snap(page, "stepping-in");
});

test("a failed step-in says where it stopped", async ({ page }) => {
  await page.goto("/incidents/2");
  await expect(page.getByText(/Step-in stopped at step \d+\. Your saves are safe in Box\./)).toBeVisible();
  await snap(page, "stepping-in-failed");
});

test("incident shows carried over, not carried over and the report", async ({ page }) => {
  await page.goto("/incidents/1");
  await expect(page.getByRole("heading", { name: "Carried over", exact: true })).toBeVisible();
  await expect(page.getByRole("heading", { name: "Not carried over" })).toBeVisible();
  await expect(page.getByText("Sprite checkpoints don't carry these either")).toBeVisible();
  await expect(page.getByRole("button", { name: "Copy report" })).toBeVisible();
  await expect(page.getByRole("button", { name: "Download INCIDENT.md" })).toBeVisible();
  await expect(page.getByText("sprite destroy -s mason")).toBeVisible();
  await page.getByRole("button", { name: /Post to the Fly forum/ }).click();
  await expect(page.getByText(/Post this to community.fly.io in Questions \/ Help as/)).toBeVisible();
  await page.getByRole("button", { name: "Cancel" }).click();
  await snap(page, "incident");
  await expectAccessible(page);
});

test("rehearsal results, with and without differences", async ({ page }) => {
  await page.goto("/rehearsals/1");
  await expect(page.getByText(/0 differences\. 2 repos match their last commit and working tree\. Drill Sprite deleted\./)).toBeVisible();
  await page.goto("/rehearsals/2");
  await expect(page.getByRole("table")).toBeVisible();
  await snap(page, "rehearsal-differences");
});

test("setup shows every connector state", async ({ page }) => {
  await page.goto("/setup?fixture=broken");
  await expect(page.getByText("Box isn't connected. Understudy saves your files there.").first()).toBeVisible();
  await expect(page.getByText(/its access policy doesn't include this keeper/).first()).toBeVisible();
  await expect(page.getByText("TypeSafe answered 401 Unauthorized. Check the API key in the connector.")).toBeVisible();
  await expect(page.getByLabel("Your Pushover user key (from pushover.net, not the app token)")).toBeVisible();
  await expect(page.getByRole("button", { name: "Send test notification" })).toBeVisible();
  await expect(page.getByRole("link", { name: "Check connectors again" }).or(page.getByRole("button", { name: "Check connectors again" }))).toBeVisible();
  await snap(page, "setup");
  await expectAccessible(page);
});

test("watch picker uses the exact labels", async ({ page }) => {
  await page.goto("/");
  await page.getByRole("button", { name: "Watch a Sprite" }).first().click();
  await expect(page.getByText("Save every")).toBeVisible();
  await expect(page.getByText("Step in on its own")).toBeVisible();
  await expect(page.getByText("Ask me first")).toBeVisible();
  await expect(page.getByText("Also skip these folders (one per line)")).toBeVisible();
  await snap(page, "picker");
});

test("settings show the never-copy defaults", async ({ page }) => {
  await page.goto("/settings");
  await expect(page.getByText("~/.claude/.credentials.json")).toBeVisible();
  await snap(page, "settings");
});

test("unknown pages say so", async ({ page }) => {
  const resp = await page.goto("/nope");
  expect(resp?.status()).toBe(404);
  await expect(page.getByText("Nothing here. Go to your Sprites.")).toBeVisible();
});
