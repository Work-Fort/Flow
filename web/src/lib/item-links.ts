// SPDX-License-Identifier: Apache-2.0
// Every link of a work item in one list, the most useful first: the ones its
// requester gave, issues and pull requests, its branch and commits, its Chat
// message.
import type { Instance } from '../stores/instances';
import type { ExternalLink, WorkItem } from '../stores/work-items';
import { actionLinks, safeHttpUrl } from './action-urls';
import { buildCombineLinks, openCombineRoute } from './combine-links';
import { openSharkfin, sharkfinLabel } from './timeline';

export type ItemLinkEntry =
  | { kind: 'action' | 'external'; label: string; url: string }
  /** A page of another app, which the Scope shell opens. */
  | { kind: 'combine' | 'chat'; label: string; route: string; title?: string; open: () => void };

const FORGES: Record<string, string> = { github: 'GitHub', gitlab: 'GitLab' };

function externalLabel(l: ExternalLink): string {
  const forge = FORGES[l.adapter];
  return forge && l.service_type ? `${forge} ${l.service_type.replace(/_/g, ' ')}` : l.external_id;
}

export function itemLinks(item: WorkItem | null | undefined, instance: Instance | undefined): ItemLinkEntry[] {
  if (!item) return [];
  const external = item.external_links ?? [];
  const out: ItemLinkEntry[] = actionLinks(item.fields).map((l) => ({ kind: 'action', ...l }));
  for (const l of external) {
    const url = safeHttpUrl(l.url);
    if (url) out.push({ kind: 'external', label: externalLabel(l), url });
  }
  const code = buildCombineLinks(item, instance, external);
  for (const l of code.external) out.push({ kind: 'external', ...l });
  for (const l of code.routes) out.push({ kind: 'combine', label: l.label, route: l.route, open: () => openCombineRoute(l.route) });
  const chat = item.sharkfin;
  if (chat) out.push({ kind: 'chat', label: 'Open in Chat', route: chat.url, title: `Open ${sharkfinLabel(chat)} in Chat`, open: () => openSharkfin(chat) });
  return out;
}
