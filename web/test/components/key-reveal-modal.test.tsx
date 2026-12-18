// SPDX-License-Identifier: Apache-2.0
import { check, click } from '../helpers';
import { render } from '@solidjs/web';
import { describe, it, expect, vi } from 'vitest';
import { KeyRevealModal } from '../../src/components/key-reveal-modal';

describe('KeyRevealModal', () => {
  it('shows the plaintext key', () => {
    const el = document.createElement('div');
    render(() => <KeyRevealModal plaintext="flk_test_key_123" onDismiss={() => {}} />, el);
    expect(el.textContent).toContain('flk_test_key_123');
  });

  it('calls onDismiss when acknowledged', async () => {
    const onDismiss = vi.fn();
    const el = document.createElement('div');
    render(() => <KeyRevealModal plaintext="secret" onDismiss={onDismiss} />, el);

    // Find and check the checkbox
    const checkbox = el.querySelector('void-checkbox');
    expect(checkbox).not.toBeNull();
    check(checkbox);

    await new Promise(r => setTimeout(r, 10));

    // Find and click the dismiss button
    const buttons = el.querySelectorAll('void-button');
    const dismissButton = Array.from(buttons).find(b => b.textContent?.includes('I have saved'));
    expect(dismissButton).not.toBeNull();
    expect(dismissButton!.hasAttribute('disabled')).toBe(false);
    click(dismissButton);
    expect(onDismiss).toHaveBeenCalled();
  });
});
