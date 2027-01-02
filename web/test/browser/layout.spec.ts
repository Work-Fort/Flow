// SPDX-License-Identifier: Apache-2.0
// No screen is wider than its window, whatever the names in it: what is wider
// scrolls in a container of its own.
import { expect, test, type Page } from '@playwright/test';
import { stubAPI } from './api';
import { overflowing } from './overflow';

/** Each screen, and something that is there once it has loaded. */
const SCREENS = {
  'Action Queue': ['/flow/inbox', '[data-item="wi_1"]'],
  'All Issues': ['/flow/work-items', '[data-item="wi_1"]'],
  'All Issues, filtered': ['/flow/work-items?project_id=prj_1&instance_id=ins_2&priority=high&tag=web', '[data-chip="instance_id"]'],
  Board: ['/flow/work-items?view=board&instance_id=ins_1', 'void-card[data-item="wi_1"]'],
  Boards: ['/flow/boards', 'h1'],
  'Work item': ['/flow/work-items/wi_2', 'void-tag'],
  Milestones: ['/flow/milestones', 'h1'],
  'Quick view': ['/flow/inbox?item=wi_1', '.flow-qv-block'],
  'Quick view at a gate': ['/flow/inbox?item=wi_3', '.flow-qv-moves [data-action="approve"]'],
} as const;

/** `zoom` is the browser's: it leaves the page fewer, larger pixels. */
const WINDOWS = [
  { width: 1440 },
  { width: 1440, sidebar: true },
  { width: 1440, zoom: 1.5 },
  { width: 1440, zoom: 2 },
  { width: 1280 },
  { width: 1264 },
  { width: 1024 },
  { width: 900 },
  { width: 900, sidebar: true },
  { width: 390 },
  { width: 390, zoom: 1.2 },
];

function url(route: string, sidebar?: boolean): string {
  return `/test/browser/host.html?${sidebar ? 'sidebar&' : ''}route=${encodeURIComponent(route)}`;
}

async function settled(page: Page, ready: string) {
  await expect(page.locator(ready).first()).toBeVisible();
  await page.waitForLoadState('networkidle');
}

for (const { width, zoom = 1, sidebar } of WINDOWS) {
  test.describe(`${width}px${zoom > 1 ? ` at ${zoom * 100}%` : ''}${sidebar ? ' beside a sidebar' : ''}`, () => {
    test.use({ viewport: { width: Math.round(width / zoom), height: Math.round(900 / zoom) }, deviceScaleFactor: zoom });

    for (const [name, [route, ready]] of Object.entries(SCREENS)) {
      test(name, async ({ page }) => {
        await stubAPI(page);
        await page.goto(url(route, sidebar));
        await settled(page, ready);
        expect(await overflowing(page)).toEqual([]);
        await page.reload();
        await settled(page, ready);
        expect(await overflowing(page)).toEqual([]);
      });
    }
  });
}

test('a zoom while the quick view is open keeps it in the window', async ({ page }) => {
  await stubAPI(page);
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto(url(SCREENS['Quick view'][0]));
  await settled(page, SCREENS['Quick view'][1]);
  for (const width of [1152, 960, 720, 480, 1440]) {
    await page.setViewportSize({ width, height: Math.round((width * 900) / 1440) });
    await expect.poll(() => overflowing(page), { message: `${width}px` }).toEqual([]);
  }
});

test('the check finds what sticks out of the page and of the quick view', async ({ page }) => {
  await stubAPI(page);
  await page.goto(url(SCREENS['Quick view'][0]));
  await settled(page, SCREENS['Quick view'][1]);
  await page.evaluate(() => {
    for (const host of ['.flow-qv-head', 'void-page']) {
      const wide = document.createElement('div');
      wide.className = `wide-in-${host.slice(-4)}`;
      wide.style.cssText = 'inline-size: 3000px; block-size: 10px; flex: none';
      document.querySelector(host)!.append(wide);
    }
  });
  const found = (await overflowing(page)).join('\n');
  expect(found).toContain('page: ');
  expect(found).toContain('wide-in-head');
  expect(found).toContain('wide-in-page');
});
