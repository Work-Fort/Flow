// SPDX-License-Identifier: Apache-2.0
import { describe, expect, it } from 'vitest';
import { actionLinks, safeHttpUrl } from '../src/lib/action-urls';

describe('safeHttpUrl', () => {
  it('accepts only absolute http(s) URLs', () => {
    expect(safeHttpUrl('https://example.com/a?b=1')).toBe('https://example.com/a?b=1');
    expect(safeHttpUrl(' HTTP://example.com ')).toBe('http://example.com/');
    expect(safeHttpUrl('javascript:alert(1)')).toBeNull();
    expect(safeHttpUrl('data:text/html,hi')).toBeNull();
    expect(safeHttpUrl('//example.com')).toBeNull();
    expect(safeHttpUrl('/relative')).toBeNull();
    expect(safeHttpUrl('https://')).toBeNull();
    expect(safeHttpUrl(42)).toBeNull();
  });
});

describe('actionLinks', () => {
  it('reads labelled and bare links, dropping unsafe ones', () => {
    expect(
      actionLinks({
        action_urls: [
          { label: 'Runbook', url: 'https://example.com/runbook' },
          'https://example.com/bare',
          { label: 'Bad', url: 'javascript:void(0)' },
          { label: '  ', url: 'http://example.com/x' },
          null,
          { label: 'No URL' },
        ],
      })
    ).toEqual([
      { label: 'Runbook', url: 'https://example.com/runbook' },
      { label: 'https://example.com/bare', url: 'https://example.com/bare' },
      { label: 'http://example.com/x', url: 'http://example.com/x' },
    ]);
  });

  it('is empty when the field is missing or not a list', () => {
    expect(actionLinks(undefined)).toEqual([]);
    expect(actionLinks({ action_urls: 'https://example.com' })).toEqual([]);
  });
});
