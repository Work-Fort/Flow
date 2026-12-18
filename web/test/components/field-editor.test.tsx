// SPDX-License-Identifier: Apache-2.0
import { createSignal } from 'solid-js';
import { render } from '@solidjs/web';
import { describe, expect, it } from 'vitest';
import { FieldEditor } from '../../src/components/primitives/field-editor';
import { click, input } from '../helpers';

function setup(initial: Record<string, unknown>) {
  const el = document.createElement('div');
  const [value, setValue] = createSignal(initial);
  const [valid, setValid] = createSignal(true);
  render(
    () => (
      <FieldEditor
        value={value()}
        hints={[
          { key: 'requirements', type: 'string_list', label: 'Requirements' },
          { key: 'severity', type: 'enum', options: ['s1', 's2'] },
          { key: 'blocking', type: 'boolean' },
        ]}
        onChange={setValue}
        onValidityChange={setValid}
      />
    ),
    el
  );
  const row = (key: string) => el.querySelector(`[data-field="${key}"]`)!;
  return { el, value, valid, row };
}

describe('FieldEditor', () => {
  it('renders typed controls for hints and inferred controls for ad-hoc keys', () => {
    const { el, row } = setup({ requirements: ['a'], count: 2, meta: { x: 1 } });
    expect(row('requirements').querySelector('void-textarea')!.getAttribute('value')).toBe('a');
    expect(row('severity').querySelectorAll('option').length).toBe(3);
    expect(row('blocking').querySelector('void-checkbox')).not.toBeNull();
    expect(row('count').querySelector('void-input[type="number"]')).not.toBeNull();
    expect(row('meta').querySelector('void-textarea[data-kind="json"]')).not.toBeNull();
    expect(el.querySelector('void-field[label="Requirements"]')).not.toBeNull();
  });

  it('edits, adds and removes keys', () => {
    const { el, value, row } = setup({ requirements: ['a'], note: 'x' });
    input(row('requirements').querySelector('void-textarea')!, 'a\nb\n');
    expect(value().requirements).toEqual(['a', 'b']);
    // Draft text survives the trailing newline while typing.
    expect(row('requirements').querySelector('void-textarea')!.getAttribute('value')).toBe('a\nb\n');

    input(row('severity').querySelector('select')!, 's2');
    expect(value().severity).toBe('s2');

    input(el.querySelector('void-field[label="New field name"] void-input'), 'estimate');
    input(el.querySelector('void-field[label="New field type"] select') as HTMLSelectElement, 'number');
    click(Array.from(el.querySelectorAll('void-button')).find((b) => b.textContent === 'Add field'));
    expect(value().estimate).toBe(0);

    click(row('note').querySelector('[data-action="remove-field"]'));
    expect('note' in value()).toBe(false);
  });

  it('reports invalid JSON without committing it', () => {
    const { value, valid, row } = setup({ meta: { x: 1 } });
    input(row('meta').querySelector('void-textarea')!, '{ broken');
    expect(valid()).toBe(false);
    expect(value().meta).toEqual({ x: 1 });
    input(row('meta').querySelector('void-textarea')!, '{"x":2}');
    expect(valid()).toBe(true);
    expect(value().meta).toEqual({ x: 2 });
  });
});
