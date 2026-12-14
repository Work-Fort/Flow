// SPDX-License-Identifier: Apache-2.0
import { describe, expect, it } from 'vitest';
import { diffFields, fieldText, inferFieldKind, parseFieldText } from '../src/lib/fields';

describe('fields helpers', () => {
  it('infers kinds for ad-hoc values', () => {
    expect(inferFieldKind('x')).toBe('string');
    expect(inferFieldKind('a\nb')).toBe('markdown');
    expect(inferFieldKind(3)).toBe('number');
    expect(inferFieldKind(true)).toBe('boolean');
    expect(inferFieldKind(['a'])).toBe('string_list');
    expect(inferFieldKind({ a: 1 })).toBe('json');
    expect(inferFieldKind([1])).toBe('json');
  });

  it('round-trips text for each kind', () => {
    expect(parseFieldText('string_list', 'a\n\n b \n')).toEqual({ ok: true, value: ['a', 'b'] });
    expect(fieldText('string_list', ['a', 'b'])).toBe('a\nb');
    expect(parseFieldText('number', '4.5')).toEqual({ ok: true, value: 4.5 });
    expect(parseFieldText('number', 'x').ok).toBe(false);
    expect(parseFieldText('json', '{"a":1}')).toEqual({ ok: true, value: { a: 1 } });
    expect(parseFieldText('json', '{').ok).toBe(false);
  });

  it('diffs into a fields_patch with null deletions', () => {
    expect(diffFields({ a: 1, b: [1], c: 'x' }, { a: 1, b: [1, 2], d: true })).toEqual({ b: [1, 2], c: null, d: true });
    expect(diffFields({ a: { x: 1 } }, { a: { x: 1 } })).toEqual({});
  });
});
