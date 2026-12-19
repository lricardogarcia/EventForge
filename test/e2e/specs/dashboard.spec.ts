import { expect, expectAccessible, expectNoSidewaysScroll, owner, signIn, takeSecret, test, viewer } from "./fixtures";

test.describe.configure({ mode: "serial" });

const shot = async (page: import("@playwright/test").Page, name: string) => {
  if (process.env.SCREENSHOTS) await page.screenshot({ path: `test-results/screenshots/${name}.png`, animations: "disabled" });
};

let projectPath = "";
let failedPath = "";
let token = "";

test("rejects a wrong password and unsafe return addresses", async ({ page }) => {
  await page.goto("/login?next=//evil.example/");
  await page.getByLabel("Email").fill(owner.email);
  await page.getByLabel("Password").fill("not-the-password");
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(page.getByRole("alert").filter({ hasText: "incorrect" })).toBeVisible();
  await expectAccessible(page);
  await page.getByLabel("Password").fill(owner.password);
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(page.getByRole("heading", { name: "Projects", level: 1 })).toBeVisible();
  expect(new URL(page.url()).hostname).toBe("localhost");
});

test("from an empty organization to a delivered, failed and replayed event", async ({ page, request }) => {
  test.setTimeout(180_000);
  await signIn(page, owner);

  await test.step("create a project", async () => {
    await page.getByRole("button", { name: "New project" }).click();
    await page.getByLabel("Name", { exact: true }).fill("Orders");
    await page.getByRole("button", { name: "Create project" }).click();
    await expect(page.getByRole("heading", { name: "Orders overview" })).toBeVisible();
    await expect(page.getByRole("heading", { name: "No events in the last 24 hours" })).toBeVisible();
    projectPath = new URL(page.url()).pathname.replace("/overview", "");
  });
  const nav = page.getByRole("navigation", { name: "Project" });

  await test.step("refuse an internal address, then add two endpoints", async () => {
    await nav.getByRole("link", { name: "Endpoints" }).click();
    await page.getByRole("button", { name: "Add endpoint" }).click();
    const dialog = page.getByRole("dialog");
    await dialog.getByLabel("Name").fill("Warehouse");
    await dialog.getByLabel("URL").fill("http://169.254.169.254/latest/meta-data/");
    await dialog.getByRole("button", { name: "Add endpoint" }).click();
    await expect(dialog.getByLabel("URL")).toHaveAttribute("aria-invalid", "true");
    await dialog.getByLabel("URL").fill("http://receiver:8090/fail/2");
    await dialog.getByRole("button", { name: "Add endpoint" }).click();
    expect(await takeSecret(page)).toMatch(/^whsec_/);

    await page.getByRole("button", { name: "Add endpoint" }).click();
    await dialog.getByLabel("Name").fill("Billing");
    await dialog.getByLabel("URL").fill("http://receiver:8090/status/422");
    await dialog.getByRole("button", { name: "Add endpoint" }).click();
    await takeSecret(page);
    await expect(page.getByRole("row")).toHaveCount(3);
  });

  await test.step("create an API key", async () => {
    await nav.getByRole("link", { name: "API keys" }).click();
    await page.getByRole("button", { name: "Create API key" }).click();
    await page.getByLabel("Name", { exact: true }).fill("Checkout service");
    await page.getByRole("dialog").getByRole("button", { name: "Create API key" }).click();
    token = await takeSecret(page);
    await page.reload();
    await expect(page.getByRole("cell", { name: /^Checkout service/ })).toBeVisible();
    expect(await page.content()).not.toContain(token);
  });

  await test.step("send an event twice and store it once", async () => {
    const send = () =>
      request.post(`/api/v1/projects/${projectPath.split("/")[2]}/events`, {
        headers: { Authorization: `Bearer ${token}`, "Idempotency-Key": "order-1001" },
        data: { type: "order.created", external_id: "ORD-1001", payload: { order_id: "1001", customer: "<b>Ada</b>", total: { amount: 129.9, currency: "EUR" }, items: [{ sku: "LAMP-02", quantity: 1 }] } },
      });
    const [first, second] = [await send(), await send()];
    expect(first.status()).toBe(202);
    expect((await second.json()).event_id).toBe((await first.json()).event_id);
  });

  await test.step("read the event and its deliveries", async () => {
    await nav.getByRole("link", { name: "Events" }).click();
    await expect(page.getByRole("link", { name: "order.created" })).toHaveCount(1);
    await page.getByRole("link", { name: "order.created" }).click();
    await expect(page.getByRole("region", { name: "Payload content" })).toContainText('"customer": "<b>Ada</b>"');
    await expect(page.getByRole("row", { name: /Warehouse/ })).toContainText("Succeeded");
    await expect(page.getByRole("row", { name: /Billing/ })).toContainText("Failed");
    await shot(page, "event");
  });

  await test.step("follow the retries of one delivery", async () => {
    await page.getByRole("row", { name: /Warehouse/ }).getByRole("link").click();
    const timeline = page.getByRole("list", { name: "Attempt timeline" });
    await expect(timeline.getByRole("listitem")).toHaveCount(3);
    await expect(timeline.getByRole("listitem").first()).toContainText("HTTP 503");
    await expect(timeline.getByRole("listitem").last()).toContainText("Succeeded");
    await shot(page, "delivery");
  });

  await test.step("repair the failing endpoint and replay", async () => {
    await nav.getByRole("link", { name: "Deliveries" }).click();
    await page.getByLabel("Status").selectOption("Failed");
    await expect(page).toHaveURL(/status=failed_terminal/);
    await expect(page.getByRole("row")).toHaveCount(2);
    await page.getByRole("row", { name: /Billing/ }).getByRole("link").click();
    await expect(page.getByText("Attempt 1: Failed")).toBeVisible();
    failedPath = new URL(page.url()).pathname;

    await page.getByRole("link", { name: "Billing" }).click();
    await page.getByRole("button", { name: "Edit" }).click();
    await page.getByLabel("URL").fill("http://receiver:8090/billing");
    await page.getByRole("button", { name: "Save changes" }).click();
    await expect(page.getByRole("dialog")).toBeHidden();

    await page.goto(failedPath);
    await page.getByRole("button", { name: "Replay delivery" }).click();
    await page.getByRole("dialog").getByRole("button", { name: "Replay delivery" }).click();
    await expect(page.getByText("This is a replay of")).toBeVisible();
    await expect(page.getByText("Attempt 1: Succeeded")).toBeVisible();
    await page.getByRole("listitem").filter({ hasText: "This is a replay of" }).getByRole("link").click();
    await expect(page.getByText("Replayed as")).toBeVisible();
    await expect(page.getByText("Attempt 1: Failed")).toBeVisible();
  });

  await test.step("sign out ends the session", async () => {
    await page.getByRole("button", { name: "Sign out" }).click();
    await expect(page.getByRole("heading", { name: "Sign in" })).toBeVisible();
    await page.goto(failedPath);
    await expect(page).toHaveURL(/\/login\?next=/);
    expect((await page.request.get("/api/v1/auth/me")).status()).toBe(401);
  });
});

test("the overview shows persisted figures", async ({ page, request }) => {
  for (let i = 0; i < 40; i++) {
    const type = ["order.created", "order.paid", "order.shipped", "refund.requested"][i % 4]!;
    const r = await request.post(`/api/v1/projects/${projectPath.split("/")[2]}/events`, {
      headers: { Authorization: `Bearer ${token}`, "Idempotency-Key": `batch-${i}` },
      data: { type, external_id: `ORD-${2000 + i}`, payload: { order_id: String(2000 + i) } },
    });
    expect(r.status()).toBe(202);
  }
  await signIn(page, owner);
  await page.getByRole("link", { name: "Orders" }).click();
  await expect(page.getByText("41", { exact: true }).first()).toBeVisible();
  // 41 events for two endpoints, plus the replay; one of them failed for good.
  await expect(page.getByText("82 of 83 finished deliveries")).toBeVisible({ timeout: 60_000 });
  await expect(page.getByText("98.8%")).toBeVisible();

  const chart = page.getByRole("group", { name: /Deliveries finished per hour/ });
  await chart.focus();
  await page.keyboard.press("ArrowLeft");
  await expect(chart.getByText(/UTC/)).toBeVisible();
  await page.getByText("Show as table").last().click();
  const total = await page.getByRole("table", { name: "Deliveries finished per hour" }).locator("tbody td:nth-child(2)").allTextContents();
  expect(total.reduce((sum, t) => sum + Number(t), 0)).toBe(82);
  await page.getByText("Show as table").last().click();
  await chart.blur();
  await shot(page, "overview");

  await page.goto(`${projectPath}/events`);
  await expect(page.getByRole("row")).toHaveCount(26);
  await page.getByRole("button", { name: "Load older" }).click();
  await expect(page.getByRole("row")).toHaveCount(42);
  await page.getByLabel("Event type").fill("order.paid");
  await page.getByRole("button", { name: "Apply filters" }).click();
  await expect(page.getByRole("row")).toHaveCount(11);
  await page.getByLabel("Received before (UTC)").fill("2020-01-01T00:00");
  await page.getByRole("button", { name: "Apply filters" }).click();
  await expect(page.getByRole("heading", { name: "No events match these filters" })).toBeVisible();
});

test("manages endpoints, keys, members and organizations", async ({ page, request }) => {
  await signIn(page, owner);
  await page.goto(`${projectPath}/endpoints`);
  await page.getByRole("link", { name: "Warehouse" }).click();
  await page.getByRole("button", { name: "Rotate secret" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "Rotate secret" }).click();
  await takeSecret(page);
  await expect(page.getByText(/Version 2.*previous secret until/)).toBeVisible();
  await page.getByRole("button", { name: "Disable" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "Disable endpoint" }).click();
  await expect(page.getByText("This endpoint is disabled.")).toBeVisible();
  await page.getByRole("button", { name: "Enable" }).click();
  await expect(page.getByText("This endpoint is disabled.")).toBeHidden();
  await page.getByRole("button", { name: "Delete endpoint" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "Delete endpoint" }).click();
  await expect(page.getByRole("heading", { name: "Endpoints", level: 1 })).toBeVisible();
  await expect(page.getByRole("link", { name: "Warehouse" })).toBeHidden();

  await page.goto(`${projectPath}/api-keys`);
  await page.getByRole("button", { name: "Revoke Checkout service" }).click();
  await page.getByRole("button", { name: "Revoke key" }).click();
  await expect(page.getByRole("cell", { name: "Revoked" })).toBeVisible();
  const rejected = await request.post(`/api/v1/projects/${projectPath.split("/")[2]}/events`, {
    headers: { Authorization: `Bearer ${token}`, "Idempotency-Key": "after-revocation" },
    data: { type: "order.created", payload: {} },
  });
  expect(rejected.status()).toBe(401);

  await page.getByRole("link", { name: "Audit log" }).click();
  for (const action of [/replay/, /api_key.*revoke/, /rotate/]) await expect(page.getByRole("cell", { name: action }).first()).toBeVisible();

  await page.getByRole("link", { name: "Members and settings" }).click();
  // The last owner cannot step down.
  await page.getByLabel(`Role of ${owner.email}`).selectOption("viewer");
  await expect(page.getByRole("alert").filter({ hasText: /owner/i })).toBeVisible();
  await expect(page.getByLabel(`Role of ${owner.email}`)).toHaveValue("owner");
  await page.getByRole("button", { name: "New organization" }).click();
  await page.getByRole("dialog").getByLabel("Name").fill("Second organization");
  await page.getByRole("button", { name: "Create organization" }).click();
  await expect(page.getByRole("heading", { name: "No projects yet" })).toBeVisible();
  await expect(page.getByRole("combobox", { name: "Organization" }).locator("option:checked")).toHaveText("Second organization");
});

test("a viewer reads everything and changes nothing", async ({ page }) => {
  await signIn(page, viewer);
  await expect(page.getByRole("button", { name: "New project" })).toBeHidden();
  await expect(page.getByRole("link", { name: "Audit log" })).toBeHidden();
  await page.goto(failedPath);
  await expect(page.getByText("Attempt 1: Failed")).toBeVisible();
  await expect(page.getByRole("button", { name: "Replay delivery" })).toBeHidden();
  await page.goto(`${projectPath}/endpoints`);
  await expect(page.getByRole("link", { name: "Billing" })).toBeVisible();
  await expect(page.getByRole("button", { name: "Add endpoint" })).toBeHidden();
  // Hidden controls are a courtesy; the API refuses the request itself.
  const status = await page.evaluate(
    async (path) => (await fetch(`/api/v1/projects/${path}`, { method: "PATCH", headers: { "content-type": "application/json" }, body: '{"name":"taken over"}' })).status,
    projectPath.split("/")[2],
  );
  expect(status).toBe(403);
});

test("explains failures and unknown pages", async ({ page }) => {
  await signIn(page, owner);
  await page.route("**/metrics", (route) => route.abort());
  await page.goto(`${projectPath}/overview`);
  await expect(page.getByText("Could not load this")).toBeVisible();
  await page.unroute("**/metrics");
  await page.getByRole("button", { name: "Try again" }).click();
  await expect(page.getByText("Events accepted", { exact: true })).toBeVisible();
  await page.goto(`${projectPath}/events/00000000-0000-7000-8000-000000000000`);
  await expect(page.getByText("Not found")).toBeVisible();
  await page.goto("/no/such/page");
  await expect(page.getByRole("heading", { name: "Page not found" })).toBeVisible();
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`every page is accessible and fits a phone (${colorScheme})`, async ({ page }) => {
    test.setTimeout(120_000);
    await page.emulateMedia({ colorScheme });
    await signIn(page, owner);
    await page.getByRole("combobox", { name: "Organization" }).selectOption("Acme Test");
    await expect(page.getByRole("link", { name: "Orders" })).toBeVisible();
    const org = new URL(page.url()).pathname.replace("/projects", "");
    const pages = [`${org}/projects`, `${org}/settings`, `${org}/audit`, ...["overview", "events", "deliveries", "endpoints", "api-keys"].map((p) => `${projectPath}/${p}`), failedPath];
    for (const path of pages) {
      await page.setViewportSize({ width: 1280, height: 800 });
      await page.goto(path);
      await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
      await page.waitForLoadState("networkidle");
      await expect(page.getByText("Loading", { exact: true })).toHaveCount(0);
      await expectAccessible(page);
      await shot(page, `${colorScheme}-desktop-${path.split("/").slice(3).join("-").slice(0, 12)}`);
      await page.setViewportSize({ width: 360, height: 740 });
      await expectNoSidewaysScroll(page);
      await shot(page, `${colorScheme}-phone-${path.split("/").slice(3).join("-").slice(0, 12)}`);
    }
    await page.getByRole("button", { name: "Menu" }).click();
    await page.getByRole("link", { name: "Endpoints" }).click();
    await expect(page.getByRole("heading", { name: "Endpoints", level: 1 })).toBeVisible();
    await expect(page.getByRole("navigation", { name: "Project" })).toBeHidden();
    await page.getByRole("button", { name: "Add endpoint" }).click();
    await expect(page.getByLabel("Name", { exact: true })).toBeFocused();
    await expectAccessible(page);
    await expectNoSidewaysScroll(page);
    await page.keyboard.press("Escape");
    await expect(page.getByRole("button", { name: "Add endpoint" })).toBeFocused();
  });
}
