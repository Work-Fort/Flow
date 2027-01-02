// SPDX-License-Identifier: Apache-2.0
import { render } from '@solidjs/web';
import { flush } from 'solid-js';
import { afterEach, describe, expect, it } from 'vitest';
import { MentionProfileCard } from '../../src/components/mention-profile-card';

let dispose: (() => void) | undefined;

afterEach(() => {
  dispose?.();
  dispose = undefined;
  document.body.replaceChildren();
});

function show(type: string, online: boolean, state: string, username = 'sam'): HTMLElement {
  const host = document.createElement('div');
  document.body.append(host);
  dispose = render(() => <MentionProfileCard name={username} profile={{ kind: 'person', username, type, online, state }} />, host);
  flush();
  return host;
}

describe('MentionProfileCard status', () => {
  const cases: [type: string, online: boolean, state: string, dot: string, label: string][] = [
    ['agent', true, 'working', 'online', 'Working'],
    ['agent', true, 'active', 'online', 'Working'],
    ['agent', true, 'idle', 'away', 'Idle'],
    ['agent', true, '', 'away', 'Idle'],
    ['agent', true, 'waking', 'offline', 'Waking'],
    ['agent', false, 'waking', 'offline', 'Waking'],
    ['agent', false, '', 'offline', 'Offline'],
    ['agent', false, 'working', 'offline', 'Offline'],
    ['user', true, '', 'online', 'Online'],
    ['user', true, 'active', 'online', 'Online'],
    ['user', true, 'idle', 'away', 'Away'],
    ['user', true, 'away', 'away', 'Away'],
    ['user', false, '', 'offline', 'Offline'],
    ['user', false, 'idle', 'offline', 'Offline'],
    ['service', true, '', 'online', 'Online'],
    ['service', true, 'idle', 'online', 'Online'],
    ['service', false, '', 'offline', 'Offline'],
    ['bot', true, 'idle', 'online', 'Online'],
    ['bot', false, '', 'offline', 'Offline'],
  ];
  it.each(cases)('%s, online %s, state "%s": %s dot, "%s"', (type, online, state, dot, label) => {
    const el = show(type, online, state).querySelector('.flow-profile-card__status')!;
    expect(el.textContent).toBe(label);
    expect(el.getAttribute('data-status')).toBe(dot);
    expect(el.querySelector('void-status-dot')!.getAttribute('status')).toBe(dot);
  });
});

describe('MentionProfileCard avatar', () => {
  it.each([['workfort-lead', 'WL'], ['flow-dev', 'FD']])('has the initials of %s on the color Voidable picks for the name', (username, letters) => {
    const el = show('agent', true, 'idle', username).querySelector<HTMLElement>('void-avatar')!;
    expect(el.getAttribute('initials')).toBe(letters);
    expect(el.getAttribute('color')).toBe('auto');
    expect(el.getAttribute('color-key')).toBe(username);
    expect(el.style.background).toBe('');
    expect(el.style.color).toBe('');
  });
});

describe('MentionProfileCard type', () => {
  const cases: [type: string, text: string, color: string | null][] = [
    ['agent', 'agent', 'info'],
    ['service', 'bot', 'warning'],
    ['bot', 'bot', 'warning'],
    // Without a color the badge has the accent color.
    ['user', 'user', null],
  ];
  it.each(cases)('%s: "%s" in color %s', (type, text, color) => {
    const el = show(type, true, '').querySelector('void-badge')!;
    expect(el.textContent).toBe(text);
    expect(el.getAttribute('color')).toBe(color);
  });
});
