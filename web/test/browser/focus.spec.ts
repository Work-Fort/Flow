// SPDX-License-Identifier: Apache-2.0
// WebKitGTK can crash when a text field is hidden or removed while it has the
// focus (https://bugs.webkit.org/show_bug.cgi?id=279313): the quick view and
// its discussion drawer let go of it first, with the real components too.
import { expect, test, type Page } from '@playwright/test';
import { stubAPI } from './api';

const COMMENT = 'void-compose-input[name="comment"] textarea';
const RESPONSE = 'void-textarea[name="response"] textarea';

async function open(page: Page) {
  await stubAPI(page);
  await page.goto(`/test/browser/host.html?route=${encodeURIComponent('/flow/inbox?item=wi_1')}`);
  await expect(page.locator('.flow-qv-block').first()).toBeVisible();
}

/**
 * Types in the field and records how things stood when the app let go of it. A
 * `blur` event would not do: Chromium sends one by itself on removal.
 */
async function type(page: Page, field: string, box: string) {
  await page.locator(field).click();
  await page.keyboard.insertText('★ unsent 🎉');
  await page.evaluate(
    ([f, b]) => {
      const el = document.querySelector<HTMLElement>(f)!;
      const w = window as unknown as { blurs: string[] };
      w.blurs = [];
      el.blur = () => {
        const dialog = el.closest(b)?.shadowRoot!.querySelector('dialog');
        w.blurs.push(`${el.isConnected ? 'in the page' : 'removed'}, ${dialog?.open ? 'open' : 'closed'}`);
        HTMLElement.prototype.blur.call(el);
      };
    },
    [field, box]
  );
}
const blurs = (page: Page) => page.evaluate(() => (window as unknown as { blurs: string[] }).blurs);

for (const [name, field] of [['message', COMMENT], ['response', RESPONSE]]) {
  for (const how of ['Close', 'Escape']) {
    test(`the quick view leaves the ${name} field before it closes with ${how}`, async ({ page }) => {
      await open(page);
      await type(page, field, 'void-dialog');
      if (how === 'Escape') await page.keyboard.press('Escape');
      else await page.locator('.flow-qv-tools [data-action="close"]').evaluate((b: HTMLElement) => b.click());
      await expect(page.locator('.flow-qv-window')).toHaveCount(0);
      expect(await blurs(page)).toEqual(['in the page, open']);
    });
  }
}

test.describe('on a phone', () => {
  test.use({ viewport: { width: 390, height: 844 } });

  test('the discussion drawer leaves the message field before it closes', async ({ page }) => {
    await open(page);
    await page.locator('[data-action="open-discussion"]').click();
    await type(page, COMMENT, 'void-drawer');
    await page.keyboard.press('Escape');
    await expect(page.locator(COMMENT)).toHaveCount(0);
    expect(await blurs(page)).toEqual(['in the page, open']);
    await expect(page.locator('.flow-qv-window')).toBeVisible();
  });
});
