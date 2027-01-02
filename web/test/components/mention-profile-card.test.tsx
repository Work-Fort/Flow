// SPDX-License-Identifier: Apache-2.0
import { render } from '@solidjs/web';
import { flush } from 'solid-js';
import { afterEach, describe, expect, it } from 'vitest';
import { MentionProfileCard } from '../../src/components/mention-profile-card';
import type { PresenceStatus } from '../../src/lib/sharkfin-presence';

let dispose: (() => void) | undefined;

afterEach(() => {
  dispose?.();
  dispose = undefined;
  document.body.replaceChildren();
});

function statusOf(type: string, status: PresenceStatus): Element {
  const host = document.createElement('div');
  document.body.append(host);
  dispose = render(() => <MentionProfileCard name="sam" profile={{ kind: 'person', username: 'sam', type, status }} />, host);
  flush();
  return host.querySelector('.flow-profile-card__status')!;
}

describe('MentionProfileCard status', () => {
  const cases: [string, PresenceStatus, string][] = [
    ['agent', 'online', 'Working'],
    ['agent', 'away', 'Idle'],
    ['agent', 'offline', 'Offline'],
    ['user', 'online', 'Online'],
    ['user', 'away', 'Away'],
    ['user', 'offline', 'Offline'],
    ['service', 'online', 'Online'],
    ['service', 'away', 'Away'],
    ['service', 'offline', 'Offline'],
  ];
  it.each(cases)('calls %s %s "%s"', (type, status, label) => {
    const el = statusOf(type, status);
    expect(el.textContent).toBe(label);
    // The words differ by type; the dot's color does not.
    expect(el.getAttribute('data-status')).toBe(status);
    expect(el.querySelector('void-status-dot')!.getAttribute('status')).toBe(status);
  });
});
