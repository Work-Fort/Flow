// SPDX-License-Identifier: Apache-2.0
import { render } from '@solidjs/web';
import { setAPIBase } from './client';
import { AppShell } from './components/app-shell';
import { BusyContext, createBusyTracker } from './lib/busy';
import { resetPresence } from './lib/sharkfin-presence';

export interface MountProps {
  fort?: string;
  apiBase?: string;
  connected: boolean;
  route?: string;
}

const roots = new WeakMap<HTMLElement, () => void>();

export function mount(el: HTMLElement, props: MountProps) {
  setAPIBase(props.apiBase ?? '');
  // Another Fort or another viewer: nothing learned from Chat carries over.
  resetPresence();
  const busy = createBusyTracker(el);
  const dispose = render(
    () => (
      <BusyContext value={busy}>
        <AppShell connected={props.connected} route={props.route} fort={props.fort} />
      </BusyContext>
    ),
    el
  );
  roots.set(el, dispose);
}

export function unmount(el: HTMLElement) {
  const dispose = roots.get(el);
  if (dispose) {
    dispose();
    roots.delete(el);
  }
}

export const manifest = {
  name: 'flow' as const,
  label: 'Workflows' as const,
  route: '/flow' as const,
  display: 'nav' as const,
};
