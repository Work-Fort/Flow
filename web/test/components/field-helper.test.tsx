// SPDX-License-Identifier: Apache-2.0
// Runs with the real <void-field>, which moves its children: the helper has to
// survive that, describe the control, and give way to an error.
import '@voidable/ui/components/field';
import '@voidable/ui/components/textarea';
import { createSignal } from 'solid-js';
import { render } from '@solidjs/web';
import { afterEach, expect, it } from 'vitest';
import { FieldEditor } from '../../src/components/primitives/field-editor';
import { input, tick } from '../helpers';

let dispose: (() => void) | undefined;
afterEach(() => {
  dispose?.();
  document.body.replaceChildren();
});

it('describes the control with the helper, except while there is an error', async () => {
  const [value, setValue] = createSignal<Record<string, unknown>>({ meta: { x: 1 } });
  const el = document.createElement('div');
  document.body.append(el);
  dispose = render(() => <FieldEditor value={value()} onChange={setValue} />, el);
  await tick();
  const field = el.querySelector('[data-field="meta"] void-field')!;
  const helper = field.querySelector(':scope > void-field-helper')!;
  const described = () => field.querySelector('textarea')!.getAttribute('aria-describedby');
  expect(helper.textContent).toBe('JSON');
  expect(described()).toBe(helper.id);

  input(field.querySelector('void-textarea'), '{ broken');
  await tick();
  expect(helper.hasAttribute('hidden')).toBe(true);
  expect(field.querySelector(`[id="${described()}"]`)!.className).toBe('void-field-error');

  input(field.querySelector('void-textarea'), '{"x":2}');
  await tick();
  expect(helper.hasAttribute('hidden')).toBe(false);
  expect(described()).toBe(helper.id);
});
