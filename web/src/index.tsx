// SPDX-License-Identifier: Apache-2.0
import { render } from 'solid-js/web';
import { setAPIBase } from './client';
import { AppShell } from './components/app-shell';
import { BusyContext, createBusyTracker } from './lib/busy';

export interface MountProps {
  fort?: string;
  apiBase?: string;
  connected: boolean;
  route?: string;
}

const roots = new WeakMap<HTMLElement, () => void>();

export function mount(el: HTMLElement, props: MountProps) {
  setAPIBase(props.apiBase ?? '');
  const busy = createBusyTracker(el);
  const dispose = render(
    () => (
      <BusyContext.Provider value={busy}>
        <AppShell connected={props.connected} route={props.route} />
      </BusyContext.Provider>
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
  label: 'Flow' as const,
  route: '/flow' as const,
  display: 'nav' as const,
};
