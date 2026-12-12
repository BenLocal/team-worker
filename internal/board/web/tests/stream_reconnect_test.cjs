// Run after make build with Playwright available to Node (or set NODE_PATH);
// PLAYWRIGHT_CHROMIUM_EXECUTABLE may name a local Chrome. Uses an isolated
// daemon, a mock Codex app-server and database; never contacts a deployed service.
const assert = require("node:assert/strict");
const { spawn, execFileSync } = require("node:child_process");
const { mkdtempSync } = require("node:fs");
const { tmpdir } = require("node:os");
const path = require("node:path");
const { chromium } = require("@playwright/test");

const root = path.resolve(__dirname, "../../../..");
const mock = path.join(__dirname, "fixtures", "mock-codex");
const data = mkdtempSync(path.join(tmpdir(), "tw-stream-"));
const env = { ...process.env, TEAM_WORKER_DATA_DIR: data, TEAM_WORKER_SOCKET: path.join(data, "d.sock"),
  TEAM_WORKER_API_KEY: "stream-test-key", TEAM_WORKER_AGENT_NAME: "leader", TEAM_WORKER_WORKSPACE: "never",
  HOME: data, NO_PROXY: "*" };
for (const k of ["HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy", "ALL_PROXY", "all_proxy"]) delete env[k];
const cli = (...a) => execFileSync(path.join(root, "bin/team-worker"), a, { env }).toString();
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

async function waitText(locator, re, ms = 20000) {
  const end = Date.now() + ms;
  while (Date.now() < end) {
    const t = await locator.innerText().catch(() => "");
    if (re.test(t)) return t;
    await sleep(200);
  }
  throw new Error(`timed out waiting for ${re}; text: ${await locator.innerText().catch(() => "")}`);
}

(async () => {
  const daemon = spawn(path.join(root, "bin/team-workerd"), ["--data-dir", data, "--socket", env.TEAM_WORKER_SOCKET,
    "--listen", "127.0.0.1:0", "--board"], { env });
  let browser;
  try {
    let logs = "";
    const url = await new Promise((resolve, reject) => {
      const timer = setTimeout(() => reject(new Error("daemon: " + logs)), 10000);
      daemon.stderr.on("data", (c) => { logs += c; const m = logs.match(/127\.0\.0\.1:(\d+)/); if (m) { clearTimeout(timer); resolve("http://127.0.0.1:" + m[1]); } });
    });
    cli("team", "spawn-team", "--no-start", "demo");
    cli("spawn", "--team", "demo", "-n", "alice", "--task", "hello", "--", mock);
    browser = await chromium.launch({ headless: true, executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE, args: ["--no-proxy-server"] });
    const context = await browser.newContext();
    const page = await context.newPage();
    // Keep the page's sockets reachable so the test can drop the stream.
    await page.addInitScript(() => {
      const Native = window.WebSocket;
      window.__sockets = [];
      window.WebSocket = class extends Native {
        constructor(...a) { super(...a); window.__sockets.push(this); }
      };
    });
    await page.goto(url + "/?team=demo&view=sessions");
    if (await page.getByLabel("Access key").isVisible().catch(() => false)) {
      await page.getByLabel("Access key").fill(env.TEAM_WORKER_API_KEY);
      await page.getByRole("button", { name: "Sign in", exact: true }).click();
      await page.goto(url + "/?team=demo&view=sessions");
    }
    const card = page.locator(".term-card").filter({ hasText: "alice" }).first();
    const feed = card.locator(".conv-feed");
    const status = card.locator(".term-status");
    await waitText(status, /live/);
    await waitText(feed, /ECHO-1/);
    console.log("PASS: live card shows the first turn");

    // 1. Events while the stream is down must appear after reconnecting.
    await page.route("**/api/terminal/ticket", (route) => route.abort());
    await page.evaluate(() => window.__sockets.forEach((ws) => ws.close()));
    await waitText(status, /disconnected|offline|interrupted|connecting/i);
    cli("inbox", "send", "demo", "alice", "while-offline");
    await sleep(1500);
    await page.unroute("**/api/terminal/ticket");
    await waitText(feed, /ECHO-2/, 30000);
    await waitText(status, /live/, 30000);
    console.log("PASS: a turn that ran while the stream was down shows after reconnecting");

    // 2. Load more during a streaming reply keeps the streamed text.
    cli("inbox", "send", "demo", "alice", "slow-stream");
    await waitText(feed, /part2 /);
    await card.locator(".more-history").evaluate((b) => { b.disabled = false; b.click(); });
    await sleep(600);
    const mid = await feed.innerText();
    assert.match(mid, /part0 part1 part2 /, "streamed text was dropped by Load more");
    await waitText(feed, /part9/);
    const final = await feed.innerText();
    assert.equal((final.match(/part0 part1/g) || []).length, 1, "streamed reply shown twice:\n" + final);
    console.log("PASS: Load more during streaming keeps the reply, shown once");

    // 3. A saved run shows turn boundaries and stays independent of the live feed.
    await waitText(status, /waiting/);
    const recent = JSON.parse(cli("--json", "agent", "transcript", "demo", "alice"));
    const runSelect = card.getByRole("combobox", { name: "Conversation run" });
    await runSelect.selectOption(recent.sessions[0].runId);
    await waitText(feed.locator(".conv-replay-turn").last(), /\([0-9.]+ s\).*completed/);
    await waitText(feed, /part9/);
    cli("inbox", "send", "demo", "alice", "during-replay");
    const metricsURL = url + "/v1/metrics";
    const headers = { Authorization: "Bearer " + env.TEAM_WORKER_API_KEY };
    const until = Date.now() + 10000;
    let delivery;
    do {
      const response = await context.request.get(metricsURL, { headers });
      assert.equal(response.status(), 200);
      delivery = (await response.json()).delivery;
      if (delivery.turnStarts >= 3) break;
      await sleep(100);
    } while (Date.now() < until);
    assert.ok(delivery.turnStarts >= 3 && delivery.messages >= 3 && delivery.latencySamples >= 3,
      "delivery metrics did not record real inbox messages: " + JSON.stringify(delivery));
    assert.doesNotMatch(await feed.innerText(), /during-replay/);
    await runSelect.selectOption("");
    await waitText(feed, /during-replay/);
    console.log("PASS: run replay shows duration and live delivery records metrics");
  } finally {
    if (browser) await browser.close();
    try { cli("team", "cleanup", "demo", "--force"); } catch {}
    daemon.kill();
  }
})().catch((e) => { console.error("FAIL:", e.message); process.exit(1); });
