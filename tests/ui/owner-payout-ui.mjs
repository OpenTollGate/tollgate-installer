// Run with: node tests/ui/owner-payout-ui.mjs [artifact directory]
// Uses the real embedded page; only router discovery/identification is stubbed.
import { chromium } from 'playwright';
import { spawn, execFileSync } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import assert from 'node:assert/strict';

const repo = path.resolve(new URL('../..', import.meta.url).pathname);
const out = path.resolve(process.argv[2] || path.join(repo, 'dist', 'ui-owner-payout'));
fs.mkdirSync(out, { recursive: true });
const temp = fs.mkdtempSync(path.join(out, 'owner-payout-ui-'));
const bin = path.join(temp, 'installer');
execFileSync(process.env.GO_BIN || 'go', ['build', '-o', bin, '.'], { cwd: repo });
const port = String(20000 + Math.floor(Math.random() * 20000));
const server = spawn(bin, ['-port', port], { stdio: 'ignore' });
let browser;
try {
  const base = `http://127.0.0.1:${port}`;
  await new Promise((resolve, reject) => {
    const deadline = Date.now() + 30000;
    const check = async () => {
      try { if ((await fetch(base + '/api/config')).ok) return resolve(); } catch {}
      if (Date.now() > deadline) return reject(new Error('installer did not start'));
      setTimeout(check, 100);
    };
    check();
  });
  browser = await chromium.launch({ headless: true });
  for (const [locale, width] of [['en', 1100], ['de', 390], ['ar', 390]]) {
    const context = await browser.newContext({ locale, viewport: { width, height: 1000 } });
    const page = await context.newPage();
    const errors = [];
    page.on('pageerror', e => errors.push(e.message));
    await page.route('**/api/scan', r => r.fulfill({ json: { routers: [{ ip: '192.168.1.1', name: 'Fixture Router', identified: true }] } }));
    await page.route('**/api/identify', r => r.fulfill({ json: { ip: '192.168.1.1', name: 'Fixture Router', needs_password: false } }));
    await page.route('**/api/prestage', r => r.fulfill({ json: { status: 'ok' } }));
    await page.goto(base, { waitUntil: 'domcontentloaded' });
    await page.waitForSelector('#select-view:not(.hidden)');
    await page.selectOption('#router-select', '192.168.1.1');
    const warning = page.locator('#owner-payout-warning');
    await warning.waitFor({ state: 'visible' });
    assert.equal(await warning.getAttribute('role'), 'alert');
    assert.equal(await page.locator('#lnurl').getAttribute('aria-required'), 'true');
    assert.equal(await warning.evaluate(el => getComputedStyle(el).borderInlineStartWidth), '3px');
    const catalogue = JSON.parse(fs.readFileSync(path.join(repo, 'internal/i18n/locales', locale + '.json')));
    assert.equal(await warning.textContent(), catalogue['lnurl.ownerWarning']);
    assert.equal(await page.locator('#deploy-btn').isDisabled(), true);
    await page.locator('#lnurl').fill('not-an-address');
    assert.equal(await warning.isVisible(), true);
    assert.equal(await page.locator('#deploy-btn').isDisabled(), true);
    await page.locator('#lnurl').fill('lnurl1dp68gurn8ghj7um5wfnz7rrfh');
    assert.equal(await warning.isVisible(), true);
    assert.equal(await page.locator('#deploy-btn').isDisabled(), true);
    for (const address of ['owner@wallet.app']) {
      await page.locator('#lnurl').fill(address);
      assert.equal(await warning.isVisible(), false);
      assert.equal(await page.locator('#deploy-btn').isDisabled(), false);
    }
    await page.locator('#lnurl').fill('');
    assert.equal(await warning.isVisible(), true);
    assert.equal(await page.locator('#deploy-btn').isDisabled(), true);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > innerWidth), false);
    if (locale === 'ar') assert.equal(await page.locator('html').getAttribute('dir'), 'rtl');
    await page.screenshot({ path: path.join(out, `${locale}-${width}.png`), fullPage: true });
    assert.deepEqual(errors, []);
    console.log(`PASS ${locale} ${width}px: localized warning, required gate, Lightning accepted/raw LNURL rejected, no overflow or JS errors`);
    await context.close();
  }
} finally {
  if (browser) await browser.close();
  server.kill();
  fs.rmSync(temp, { recursive: true, force: true });
}
