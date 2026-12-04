// Run after make build with Playwright available to Node (or set NODE_PATH);
// PLAYWRIGHT_CHROMIUM_EXECUTABLE may name a local Chrome. Uses an isolated
// daemon and database; never contacts a deployed service.
const assert = require("node:assert/strict");
const { spawn, execFileSync } = require("node:child_process");
const { mkdtempSync } = require("node:fs");
const { tmpdir } = require("node:os");
const path = require("node:path");
const { chromium } = require("@playwright/test");

const root = path.resolve(__dirname, "../../../..");
const data = mkdtempSync(path.join(tmpdir(), "tw-switch-"));
const env = { ...process.env, TEAM_WORKER_DATA_DIR: data, TEAM_WORKER_SOCKET: path.join(data, "d.sock"),
  TEAM_WORKER_API_KEY: "switch-test-key", TEAM_WORKER_WORKSPACE: "never", HOME: data, NO_PROXY: "*" };
for (const k of ["HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy", "ALL_PROXY", "all_proxy",
  "TEAM_WORKER_AGENT_NAME", "TEAM_WORKER_TEAM"]) delete env[k];
const cli = (...a) => execFileSync(path.join(root, "bin/team-worker"), a, { env }).toString();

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
    cli("team", "spawn-team", "--no-start", "alpha");
    cli("team", "spawn-team", "--no-start", "beta");
    browser = await chromium.launch({ headless: true, executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE, args: ["--no-proxy-server"] });
    const page = await (await browser.newContext()).newPage();
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    await page.goto(url + "/?team=alpha");
    if (await page.getByLabel("Access key").isVisible().catch(() => false)) {
      await page.getByLabel("Access key").fill(env.TEAM_WORKER_API_KEY);
      await page.getByRole("button", { name: "Sign in", exact: true }).click();
      await page.goto(url + "/?team=alpha");
    }
    await page.getByRole("heading", { name: "alpha" }).waitFor();

    // Switching teams must finish without throwing and load the new team's oversight.
    const oversight = page.waitForRequest((r) => r.url().includes("/api/teams/beta/oversight"), { timeout: 5000 });
    await page.getByRole("button", { name: /^beta/ }).first().click();
    await page.getByRole("heading", { name: "beta" }).waitFor();
    await oversight;
    assert.deepEqual(errors, [], "page errors while switching teams");
    console.log("PASS: switching teams loads the new team without page errors");
  } finally {
    if (browser) await browser.close();
    daemon.kill();
  }
})().catch((e) => { console.error("FAIL:", e.message); process.exitCode = 1; });
