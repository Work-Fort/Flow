// SPDX-License-Identifier: Apache-2.0
// A reply that arrives while the quick view is open: in view for who reads the
// newest messages, and without moving the text for who reads older ones.
import { expect, test, type Page } from '@playwright/test';
import { stubAPI } from './api';

const SCROLL = '.flow-qv-scroll';
const COMMENT = 'void-compose-input[name="comment"] textarea';

const comment = (n: number) => ({
  id: `cmt_${n}`, work_item_id: 'wi_1', author_principal: 'agt_dev', body: `message ${n}\n\nwith a second paragraph`,
  attachment_ids: [], kind: 'comment', created_at: new Date(Date.UTC(2026, 11, 18, 10, n)).toISOString(), deleted: false,
});

/** Opens the quick view on 20 comments. Every connection to the events ends at once, so the page soon reads again. */
async function open(page: Page) {
  const comments = Array.from({ length: 20 }, (_, i) => comment(i));
  await stubAPI(page);
  await page.route(/\/v1\/items\/wi_1\/comments$/, (route) => route.fulfill({ json: comments }));
  await page.route(/\/v1\/instances\/ins_1\/events$/, (route) => route.fulfill({ contentType: 'text/event-stream', body: ': connected\n\n' }));
  await page.goto(`/test/browser/host.html?route=${encodeURIComponent('/flow/inbox?item=wi_1')}`);
  await expect(page.locator('[data-comment="cmt_19"]')).toBeInViewport();
  return comments;
}

const top = (page: Page, id: string) => page.locator(`[data-comment="${id}"]`).evaluate((e) => Math.round(e.getBoundingClientRect().top));

test('a reply comes into view, and the message being written keeps the focus', async ({ page }) => {
  const comments = await open(page);
  await page.locator(COMMENT).click();
  await page.keyboard.insertText('half a thought');
  await page.locator(SCROLL).evaluate((e) => (e.scrollTop = -40));
  comments.push(comment(20));
  await expect(page.locator('[data-comment="cmt_20"]')).toBeInViewport({ ratio: 1 });
  await expect(page.locator(COMMENT)).toBeFocused();
  await expect(page.locator(COMMENT)).toHaveValue('half a thought');
});

test('an edit does not scroll', async ({ page }) => {
  const comments = await open(page);
  await page.locator(SCROLL).evaluate((e) => (e.scrollTop = -40));
  await page.waitForTimeout(100);
  const before = await top(page, 'cmt_18');
  comments[18] = { ...comments[18], body: comments[18].body.replace('second', 'better') };
  await expect(page.locator('[data-comment="cmt_18"]')).toContainText('better');
  await page.waitForTimeout(100);
  expect(Math.abs((await top(page, 'cmt_18')) - before)).toBeLessThanOrEqual(1);
});

test('a reply does not move older messages that are being read', async ({ page }) => {
  const comments = await open(page);
  await page.locator(SCROLL).evaluate((e) => (e.scrollTop = -600));
  await page.waitForTimeout(100);
  const before = await top(page, 'cmt_10');
  comments.push(comment(20), comment(21));
  await expect(page.locator('[data-comment="cmt_21"]')).toBeAttached();
  await expect(page.locator('[data-comment="cmt_21"]')).not.toBeInViewport();
  await page.waitForTimeout(100);
  expect(Math.abs((await top(page, 'cmt_10')) - before)).toBeLessThanOrEqual(1);
});
