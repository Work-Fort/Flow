// SPDX-License-Identifier: Apache-2.0
// A picture of a work item stays in sight in the quick view: at rest, under the
// pointer, while it is pressed, and large after a click. Read from what the
// browser paints: a cover over the picture leaves its element "visible".
import { expect, test, type Locator, type Page } from '@playwright/test';
import { stubAPI } from './api';

// Of Node, whose types this package does not have.
declare const Buffer: { from(data: string, encoding: 'base64'): Uint8Array };

/** 64 x 36 pixels, all of them `RED`. */
const RED = [230, 60, 60];
const PICTURES = {
  png: 'iVBORw0KGgoAAAANSUhEUgAAAEAAAAAkCAYAAAA5DDySAAAAeklEQVR4AeyVsQ0AIQwDUebK/qOwBvRu0ufupS8sKttnqNv9yH8d+GcAcACOBEgAPAEnAAfAS9AJOAF4Ak4ADgDvFcjCnUAmQtMSQGs8/UpAJkLTEkBrPP1KQCZC0xJAazz9SkAmQtMSsL3xyZ8ETAltP5eA7Q1P/j4AAAD//5FUacwAAAAGSURBVAMA6YSXiVFN8dkAAAAASUVORK5CYII=',
  jpeg: '/9j/4AAQSkZJRgABAQAAAQABAAD/2wBDAAYEBQYFBAYGBQYHBwYIChAKCgkJChQODwwQFxQYGBcUFhYaHSUfGhsjHBYWICwgIyYnKSopGR8tMC0oMCUoKSj/2wBDAQcHBwoIChMKChMoGhYaKCgoKCgoKCgoKCgoKCgoKCgoKCgoKCgoKCgoKCgoKCgoKCgoKCgoKCgoKCgoKCgoKCj/wAARCAAkAEADASIAAhEBAxEB/8QAFQABAQAAAAAAAAAAAAAAAAAAAAX/xAAUEAEAAAAAAAAAAAAAAAAAAAAA/8QAFgEBAQEAAAAAAAAAAAAAAAAAAAYH/8QAFBEBAAAAAAAAAAAAAAAAAAAAAP/aAAwDAQACEQMRAD8AkAJ5sIAAAAAAAAAAAAAAAAAAAAAD/9k=',
  webp: 'UklGRk4AAABXRUJQVlA4IEIAAACQAwCdASpAACQAPm02mEkkIyKhIqgAgA2JZwB2AAAqszoTaYoAAP7l+j//FrW4Wlh//9pZ/9Sz/6ln+MSopVjgAAA=',
};
const TYPES = Object.keys(PICTURES) as (keyof typeof PICTURES)[];

const attachments = TYPES.map((type) => ({
  id: `att_${type}`, work_item_id: 'wi_1', filename: `image.${type}`, content_type: `image/${type}`, size_bytes: 30845, source: 'upload',
  created_by: 'agt_dev', created_at: '2026-12-18T10:00:00Z', url: `/media/att_${type}?exp=1&sig=s`, download_url: `/media/att_${type}?exp=1&sig=d`,
  url_expires_at: '2099-01-01T00:00:00Z',
}));

/** The layout of a workflow without blocks of its own, and of one that chose pictures. */
const BLOCKS = { files: undefined, pictures: { quick_view: { blocks: ['pictures', 'files'] } } };

async function open(page: Page, block: keyof typeof BLOCKS) {
  await stubAPI(page);
  await page.route(/\/v1\/items\/wi_1\/attachments$/, (route) => route.fulfill({ json: attachments }));
  await page.route(/\/v1\/instances\/ins_1$/, (route) =>
    route.fulfill({ json: { id: 'ins_1', key: 'k0', template_id: 'tpl_1', project_id: 'prj_1', name: 'Flow', status: 'active', ui_config: BLOCKS[block] } })
  );
  await page.route(/\/media\/att_\w+\?/, (route) => {
    const type = TYPES.find((t) => route.request().url().includes(`att_${t}?`))!;
    return route.fulfill({ contentType: `image/${type}`, body: Buffer.from(PICTURES[type], 'base64') });
  });
  await page.goto(`/test/browser/host.html?route=${encodeURIComponent('/flow/inbox?item=wi_1')}`);
  await expect(page.locator('.flow-qv-main [data-kind="image"]')).toHaveCount(TYPES.length);
  await expect(page.locator('.flow-qv-main [data-picture]')).toHaveCount(block === 'pictures' ? TYPES.length : 0);
}

/** How far the painted middle of the element is from the picture's colour, 0 to 255. */
async function distance(page: Page, el: Locator): Promise<number> {
  const box = (await el.boundingBox())!;
  const shot = await page.screenshot({ clip: { x: Math.round(box.x + box.width / 2), y: Math.round(box.y + box.height / 2), width: 4, height: 4 } });
  const painted = await page.evaluate(async (data) => {
    const img = new Image();
    img.src = `data:image/png;base64,${data}`;
    await img.decode();
    const canvas = document.createElement('canvas');
    const ctx = canvas.getContext('2d')!;
    ctx.drawImage(img, 0, 0);
    return [...ctx.getImageData(1, 1, 1, 1).data.slice(0, 3)];
  }, shot.toString('base64'));
  return Math.max(...painted.map((c, i) => Math.abs(c - RED[i])));
}

/** The cover of a hovered or pressed picture fades in: look when it is all there. */
const faded = (button: Locator) => button.evaluate((e) => Promise.all(e.getAnimations().map((a) => a.finished)).then(() => undefined));

for (const block of ['files', 'pictures'] as const) {
  for (const type of TYPES) {
    test(`${type} in the ${block} block is in sight at rest, hovered, pressed and enlarged`, async ({ page }) => {
      await open(page, block);
      const picture = page.locator(`.flow-qv-main [data-attachment="att_${type}"] void-image`);
      const button = picture.locator('.void-image-open');
      await picture.scrollIntoViewIfNeeded();
      await expect.poll(() => picture.locator('img').evaluate((i: HTMLImageElement) => i.naturalWidth)).toBe(64);
      expect(await distance(page, picture), 'at rest').toBeLessThan(10);

      await picture.hover();
      expect(await button.evaluate((e) => e.matches(':hover'))).toBe(true);
      await faded(button);
      expect(await distance(page, picture), 'hovered').toBeLessThan(40);

      await page.mouse.down();
      await faded(button);
      expect(await distance(page, picture), 'pressed').toBeLessThan(60);
      await page.mouse.up();

      const large = page.locator('.void-lightbox-viewer-stage > img');
      await expect(large).toBeVisible();
      await expect.poll(() => distance(page, large), { message: 'enlarged' }).toBeLessThan(10);

      await page.keyboard.press('Escape');
      await expect(large).toBeHidden();
      await expect(page.locator('.flow-qv-window')).toBeVisible();
    });
  }
}

test('a message of the host over the quick view can be clicked', async ({ page }) => {
  await open(page, 'files');
  await page.evaluate(() => {
    const box = document.createElement('void-toast-container');
    box.innerHTML =
      '<void-toast duration="0"><void-toast-description>Saved</void-toast-description>' +
      '<void-toast-actions><button type="button" id="undo">Undo</button></void-toast-actions></void-toast>';
    document.body.append(box);
    box.querySelector('#undo')!.addEventListener('click', () => (document.title = 'undone'));
  });
  await page.locator('#undo').click();
  await expect(page).toHaveTitle('undone');
  await expect(page.locator('.flow-qv-window')).toBeVisible();
});
