// SPDX-License-Identifier: Apache-2.0
// A host page like Scope's: the theme, the components, and optionally a
// sidebar of its own beside the app. `?route=` is the Flow route to open.
import '@voidable/theme/dist/void.css';
import '@voidable/ui';
import { mount } from '../../src/index';

const params = new URLSearchParams(window.location.search);
document.body.style.margin = '0';

const shell = document.createElement('void-shell');
if (params.has('sidebar')) {
  shell.setAttribute('nav', 'side');
  const side = document.createElement('void-sidebar');
  side.textContent = 'Host';
  shell.append(side);
}
const main = document.createElement('main');
shell.append(main);
document.body.append(shell);

mount(main, { connected: true, route: params.get('route') ?? '/flow/inbox' });
