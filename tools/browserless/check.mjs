// check.mjs - the Browserless workflow: connect Playwright over CDP to a managed
// browser, open a public page and read its title.
//
//   npm run check
//
// The token comes only from BROWSERLESS_TOKEN (environment, or tools/browserless/.env).
// Setup notes: README.md in this folder.

import { existsSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { chromium } from "playwright-core";

const DEFAULT_ENDPOINT = "wss://production-sfo.browserless.io";
const PAGE_URL = "https://example.com/";

// Node >= 20.12 can read the .env file itself, so the example needs no dotenv.
const envFile = fileURLToPath(new URL(".env", import.meta.url));
if (!process.env.BROWSERLESS_TOKEN && typeof process.loadEnvFile === "function" && existsSync(envFile)) {
  process.loadEnvFile(envFile);
}

const token = (process.env.BROWSERLESS_TOKEN ?? "").trim();
if (!token) {
  console.error("BROWSERLESS_TOKEN is empty: copy .env.example to .env and paste the token from https://browserless.io/account/,");
  console.error("or set it for this shell: $env:BROWSERLESS_TOKEN = \"...\"");
  process.exit(1);
}

const cdpUrl = new URL((process.env.BROWSERLESS_ENDPOINT ?? "").trim() || DEFAULT_ENDPOINT);
cdpUrl.searchParams.set("token", token);

// The endpoint carries the token, so only its origin is ever printed.
console.log(`connecting to Browserless at ${cdpUrl.origin} ...`);

let browser;
try {
  browser = await chromium.connectOverCDP(cdpUrl.toString(), { timeout: 60000 });
  const context = await browser.newContext();
  const page = await context.newPage();
  await page.goto(PAGE_URL, { waitUntil: "domcontentloaded" });
  const title = await page.title();
  console.log(`Browserless answered: ${PAGE_URL} title is "${title}"`);
  if (!title) {
    console.error("page title is empty - the remote browser rendered nothing");
    process.exitCode = 1;
  }
} catch (err) {
  console.error(`Browserless check failed: ${err.message}`);
  process.exitCode = 1;
} finally {
  if (browser) {
    await browser.close().catch(() => {});
  }
}