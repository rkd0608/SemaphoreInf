// The R5 journey against mocked APIs: sign in, open a catalog model, talk in the playground
// (WebRTC refused, so the WebSocket fallback carries it), watch credit drop, get code, deploy a
// dedicated copy and call it by app name from the app's Test tab.
import { expect, test } from "@playwright/test";
import { mockApi } from "./mockApi";

const ORG = "org_7f3k2m9x4q1b";
const SHOTS = "e2e/screenshots";

test("sign in, talk, get code, deploy dedicated and call it by name", async ({ page }) => {
  const api = await mockApi(page);
  const funnel: string[] = [];
  await page.exposeFunction("__funnel", (name: string) => funnel.push(name));
  await page.addInitScript(() => {
    window.addEventListener("semafore:funnel", (e) => {
      const detail = (e as CustomEvent<{ event?: string }>).detail;
      (window as unknown as { __funnel: (n: string) => void }).__funnel(String(detail?.event ?? ""));
    });
  });

  // Sign in with an emailed code (the mock accepts any six digits).
  await page.goto(`/login?return=${encodeURIComponent(`/${ORG}/catalog`)}`);
  await page.getByLabel("Work email").fill("maya@northwind.example");
  await page.getByRole("button", { name: /Email me a sign-in code/ }).click();
  await page.getByLabel("Sign-in code").fill("123456");
  await expect(page).toHaveURL(new RegExp(`/${ORG}/catalog$`));
  await expect(page.getByRole("heading", { name: "Realtime models" })).toBeVisible();
  await page.screenshot({ path: `${SHOTS}/01-catalog.png` });

  // Open the model.
  await page.getByTestId("model-qwen/qwen3-omni").click();
  await expect(page.getByRole("heading", { name: "Qwen3-Omni" })).toBeVisible();
  await expect(page.getByText("What works (conformance)")).toBeVisible();
  await page.screenshot({ path: `${SHOTS}/02-model.png`, fullPage: true });

  // Talk.
  await page.getByRole("link", { name: "Playground", exact: true }).click();
  const credit = page.getByTestId("meter-credit");
  await expect(credit).toContainText("$");
  const before = (await credit.textContent()) ?? "";
  await page.getByTestId("talk").click();
  await expect(page.getByTestId("meter")).toContainText("Live");
  await expect(page.getByTestId("meter")).toContainText("WebSocket");
  await expect(page.getByTestId("transcript")).toContainText("Lisbon");
  await expect(page.getByTestId("meter-latency")).toContainText("ms");
  await expect(page.getByTestId("events")).toContainText("semafore.latency");
  // $0.06 a minute: a cent is gone after ten connected seconds.
  await expect(credit).not.toHaveText(before, { timeout: 20_000 });
  await expect(page.getByTestId("meter-cost")).not.toContainText("$0.00");
  await page.screenshot({ path: `${SHOTS}/03-playground-live.png`, fullPage: true });
  expect(api.calls.some((c) => c.startsWith("POST /v1/realtime/calls"))).toBe(true);
  expect(api.sockets.some((u) => u.includes("/v1/realtime?model=qwen%2Fqwen3-omni%402026-12-17") || u.includes("/v1/realtime?model=qwen/qwen3-omni@2026-12-17"))).toBe(true);

  // Get code, pinned to the dated revision.
  await page.getByTestId("get-code").click();
  await expect(page.getByTestId("code")).toContainText("qwen/qwen3-omni@2026-12-17");
  await page.getByTestId("copy-code").click();
  await page.screenshot({ path: `${SHOTS}/04-get-code.png` });
  await page.keyboard.press("Escape");

  // End the session.
  await page.getByTestId("meter").getByRole("button", { name: /End/ }).click();
  await expect(page.getByTestId("ended")).toBeVisible();

  // Deploy a dedicated copy and call it by app name.
  await page.goto(`/${ORG}/catalog/qwen/qwen3-omni/deploy`);
  await page.getByTestId("app-name").fill("lisbon-voice");
  await page.getByTestId("deploy-submit").click();
  await expect(page.getByTestId("dedicated-code")).toContainText('"model": "lisbon-voice"');
  await page.screenshot({ path: `${SHOTS}/05-dedicated-deployed.png` });
  await page.getByTestId("open-app-test").click();
  await expect(page.getByRole("button", { name: "Realtime playground" })).toBeVisible();
  await page.getByTestId("talk").click();
  await expect(page.getByTestId("meter")).toContainText("Live");
  await expect(page.getByTestId("transcript")).toContainText("Lisbon");
  expect(api.sockets.some((u) => u.includes("model=lisbon-voice"))).toBe(true);
  await page.screenshot({ path: `${SHOTS}/06-app-test-by-name.png`, fullPage: true });

  for (const event of ["model_page_view", "first_playground_session", "get_code_copy", "dedicated_deployed"]) expect(funnel).toContain(event);
});

test("non-commercial models are playground-only, with the reason", async ({ page }) => {
  await mockApi(page);
  await page.goto("/explore/nvidia/personaplex-7b");
  await expect(page.getByText("Non-commercial: playground only").first()).toBeVisible();
  await expect(page.getByRole("link", { name: /Sign up to talk/ }).first()).toBeVisible();
  await page.screenshot({ path: `${SHOTS}/07-explore-noncommercial.png` });
});
