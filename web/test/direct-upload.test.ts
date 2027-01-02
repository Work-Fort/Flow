// SPDX-License-Identifier: Apache-2.0
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { setAPIBase } from '../src/client';
import { mediaAPI } from '../src/stores/media';

const uploads = '/fort/api/flow/v1/items/wi_1/attachments/uploads';
const storageURL = 'https://storage.example.com/flow/pending/upl_1?X-Amz-Signature=s';
const attachment = { id: 'att_1', work_item_id: 'wi_1', filename: 'a.png', source: 'upload', created_at: '2027-01-02T12:00:00Z' };
const init = {
  upload_id: 'upl_1',
  upload_url: storageURL,
  method: 'PUT',
  headers: { 'Content-Length': '5', 'Content-Type': 'application/octet-stream', 'If-None-Match': '*' },
  expires_at: '2027-01-02T12:15:00Z',
};
const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status });
const file = new File(['hello'], 'a.png', { type: 'image/png' });

type Call = { url: string; init: RequestInit };
let calls: Call[];

/** Answers the requests in order; an Error is a lost connection. */
function answer(...answers: (Response | Error)[]) {
  calls = [];
  vi.stubGlobal('fetch', (url: string, init: RequestInit) => {
    calls.push({ url, init });
    const next = answers.shift();
    return next instanceof Response ? Promise.resolve(next) : Promise.reject(next ?? new Error('unexpected request'));
  });
}

beforeEach(() => {
  setAPIBase('/fort/api/flow');
  vi.useFakeTimers();
});
afterEach(() => {
  setAPIBase('');
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe('mediaAPI.upload', () => {
  it('sends the file to the object storage, without credentials', async () => {
    answer(json(201, init), new Response(null, { status: 200 }), json(200, { ...attachment, content_type: 'image/png', size_bytes: '5' }));
    await expect(mediaAPI.upload('wi_1', file)).resolves.toEqual({ ...attachment, content_type: 'image/png', size_bytes: 5 });
    expect(calls.map((c) => c.url)).toEqual([uploads, storageURL, `${uploads}/upl_1/commit`]);
    expect(JSON.parse(calls[0].init.body as string)).toEqual({ filename: 'a.png', content_type: 'image/png', size_bytes: '5' });

    const put = calls[1].init;
    expect(put).toMatchObject({ method: 'PUT', credentials: 'omit', referrerPolicy: 'no-referrer' });
    expect(put.body).toBe(file);
    expect(Object.fromEntries(put.headers as Headers)).toEqual({ 'content-type': 'application/octet-stream', 'if-none-match': '*' });
    expect(calls[2].init).toMatchObject({ method: 'POST', credentials: 'same-origin', body: '{}' });
  });

  it.each([404, 405, 501])('goes through Flow when the start of an upload answers %i', async (status) => {
    answer(json(status, {}), json(201, { ...attachment, content_type: 'image/png', size_bytes: 5 }));
    await expect(mediaAPI.upload('wi_1', file)).resolves.toMatchObject({ id: 'att_1', size_bytes: 5 });
    expect(calls[1].url).toBe('/fort/api/flow/v1/items/wi_1/attachments');
    expect((calls[1].init.body as FormData).get('file')).toMatchObject({ name: 'a.png', size: 5 });
  });

  it.each([403, 413, 429, 507])('reports %i instead of trying another way', async (status) => {
    answer(json(status, { detail: 'no' }));
    await expect(mediaAPI.upload('wi_1', file)).rejects.toMatchObject({ status });
    expect(calls).toHaveLength(1);
  });

  it('does not commit what the storage refused', async () => {
    answer(json(201, init), new Response('<Error/>', { status: 403 }));
    await expect(mediaAPI.upload('wi_1', file)).rejects.toMatchObject({ status: 403 });
    expect(calls).toHaveLength(2);
  });

  it('sends a commit again when its answer is lost', async () => {
    answer(json(201, init), new Response(null), new TypeError('network'), json(503, {}), json(200, attachment));
    const done = mediaAPI.upload('wi_1', file);
    await vi.runAllTimersAsync();
    await expect(done).resolves.toMatchObject({ id: 'att_1', size_bytes: 0 });
    expect(calls.slice(2).map((c) => c.url)).toEqual(Array(3).fill(`${uploads}/upl_1/commit`));
  });

  it('gives a commit up in the end, and at once when it is refused', async () => {
    answer(json(201, init), new Response(null), ...Array.from({ length: 4 }, () => json(503, {})));
    const failed = expect(mediaAPI.upload('wi_1', file)).rejects.toMatchObject({ status: 503 });
    await vi.runAllTimersAsync();
    await failed;
    expect(calls).toHaveLength(6);

    answer(json(201, init), new Response(null), json(409, {}));
    await expect(mediaAPI.upload('wi_1', file)).rejects.toMatchObject({ status: 409 });
    expect(calls).toHaveLength(3);
  });
});
