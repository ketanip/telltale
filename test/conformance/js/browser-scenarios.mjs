// Runs the browser capture page in headless Chromium against the capture server.
// Usage: node browser-scenarios.mjs <capture-port> [scenario ...]   (no scenario = all)
// Needs a local Chromium: set CHROMIUM_PATH, or it uses the playwright cache path below.
import http from 'node:http';
import { readFileSync, existsSync, readdirSync } from 'node:fs';
import { join, extname } from 'node:path';
import { homedir } from 'node:os';
import { chromium } from 'playwright-core';

const ALL = ['exception', 'exception_uncaught', 'message', 'custom_fingerprint', 'sessions', 'transaction',
  'attachment', 'feedback', 'log', 'metric', 'exception_minified', 'cors_preflight'];

function findChromium() {
  if (process.env.CHROMIUM_PATH) return process.env.CHROMIUM_PATH;
  const base = join(homedir(), 'Library/Caches/ms-playwright');
  for (const d of readdirSync(base).filter((d) => d.startsWith('chromium_headless_shell-')).sort().reverse()) {
    for (const sub of readdirSync(join(base, d))) {
      const p = join(base, d, sub, 'chrome-headless-shell');
      if (existsSync(p)) return p;
    }
  }
  throw new Error('no Chromium found; set CHROMIUM_PATH');
}

const [, , capturePort, ...wanted] = process.argv;
if (capturePort === '--list') { console.log(ALL.join('\n')); process.exit(0); }
const scenarios = wanted.length ? wanted : ALL;

const dist = join(process.cwd(), 'browser-dist');
const types = { '.js': 'text/javascript', '.html': 'text/html', '.map': 'application/json' };
const server = http.createServer((req, res) => {
  const path = new URL(req.url, 'http://x').pathname;
  const file = join(dist, path === '/' ? 'index.html' : path);
  if (!file.startsWith(dist) || !existsSync(file)) { res.writeHead(404).end(); return; }
  res.writeHead(200, { 'content-type': types[extname(file)] ?? 'application/octet-stream' }).end(readFileSync(file));
});
await new Promise((r) => server.listen(0, '127.0.0.1', r));
const webPort = server.address().port;

const browser = await chromium.launch({ executablePath: findChromium() });
for (const name of scenarios) {
  await fetch(`http://127.0.0.1:${capturePort}/__scenario?sdk=browser&name=${name}`, { method: 'POST' });
  const page = await browser.newPage();
  page.on('pageerror', () => {}); // the uncaught-error scenario throws on purpose
  const entry = name === 'exception_minified' ? 'index.min.html' : 'index.html';
  await page.goto(`http://127.0.0.1:${webPort}/${entry}?scenario=${name}&port=${capturePort}`);
  await page.waitForFunction(() => document.title === 'done', null, { timeout: 15000 }).catch(() => console.error('timeout', name));
  await page.close();
  console.log('captured', name);
}
await browser.close();
server.close();
