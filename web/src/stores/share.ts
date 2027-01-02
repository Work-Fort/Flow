// SPDX-License-Identifier: Apache-2.0
// Sharing a workflow. Flow makes the bundle and keeps the draft; the browser
// itself hands the bundle to the store, without any credential. Nothing is
// kept in the browser.
import {
  CatalogWorkflowSchema,
  CreateWorkflowHandoffRequestSchema,
  CreateWorkflowHandoffResponseSchema,
  ExportTemplateRequestSchema,
  ExportTemplateResponseSchema,
  ListCatalogSourcesResponseSchema,
  type ExportTemplateResponse,
} from '@workfort/proto';
import { flowAPI } from '../client';
import { handoffUrl, storeBase, type Replacement } from '../lib/share';
import { decodeWire, encodeWire } from '../lib/wire';

/** What people see in the store. */
export interface Listing {
  name: string;
  sentence: string;
  category: string;
  license: string;
  /** Digest of the bundle that was handed to the store last; empty before. */
  shared: string;
}

export interface Draft {
  /** Undefined before the person entered anything. */
  listing?: Listing;
  /** Changed texts, also of the examples. */
  texts: Replacement[];
  /** What was chosen for each name. */
  names: Replacement[];
}

const path = (templateId: string) => `/v1/templates/${encodeURIComponent(templateId)}`;

export async function loadDraft(templateId: string): Promise<Draft> {
  const part = (name: string) => flowAPI.get<unknown>(`${path(templateId)}/share/${name}`);
  const [listing, texts, names] = await Promise.all([part('listing'), part('texts'), part('names')]);
  const l = decodeWire(CatalogWorkflowSchema, listing);
  return {
    listing: l.label ? { name: l.label, sentence: l.tagline, category: l.category, license: l.license, shared: l.bundleDigest } : undefined,
    texts: decodeWire(ExportTemplateRequestSchema, texts).replacements,
    names: decodeWire(ExportTemplateRequestSchema, names).replacements,
  };
}

export const saveListing = (templateId: string, l: Listing) =>
  flowAPI.put(
    `${path(templateId)}/share/listing`,
    encodeWire(CatalogWorkflowSchema, { label: l.name, tagline: l.sentence, category: l.category, license: l.license, bundleDigest: l.shared })
  );

export const saveReplacements = (templateId: string, part: 'texts' | 'names', replacements: Replacement[]) =>
  flowAPI.put(`${path(templateId)}/share/${part}`, encodeWire(ExportTemplateRequestSchema, { replacements }));

/** The workflow as others would get it, with these changes to its texts. */
export async function exportTemplate(templateId: string, instanceId: string | undefined, replacements: Replacement[]): Promise<ExportTemplateResponse> {
  const body = encodeWire(ExportTemplateRequestSchema, { instanceId, includeStarterRules: instanceId ? true : undefined, replacements });
  return decodeWire(ExportTemplateResponseSchema, await flowAPI.post(`${path(templateId)}/export`, body));
}

/** The store to share to: the first one that the fort approves. */
export async function fetchStore(): Promise<string | undefined> {
  const { catalogSources } = decodeWire(ListCatalogSourcesResponseSchema, await flowAPI.get('/v1/catalog-sources'));
  for (const { url } of catalogSources) {
    const base = storeBase(url);
    if (base) return base;
  }
  return undefined;
}

const TIMEOUT_MS = 20_000;

/** A request to the store that says nothing about the person or the fort. */
const anonymous = (signal: AbortSignal): RequestInit => ({
  credentials: 'omit',
  referrerPolicy: 'no-referrer',
  redirect: 'error',
  cache: 'no-store',
  signal: AbortSignal.any([signal, AbortSignal.timeout(TIMEOUT_MS)]),
});

/** Hands the bundle to the store, and answers where the person goes on. Throws if that failed. */
export async function handOver(store: string, bundle: ExportTemplateResponse, listing: Listing, sentence: string, signal: AbortSignal): Promise<string> {
  const cut = (s: string, max: number) => [...s].slice(0, max).join('');
  const body = encodeWire(CreateWorkflowHandoffRequestSchema, {
    bundle: bundle.canonicalBundle,
    metadata: {
      name: cut(bundle.bundle?.name || listing.name, 120),
      summary: cut(sentence, 240),
      description: cut(bundle.bundle?.description ?? '', 4000),
      category: listing.category,
    },
  });
  const res = await fetch(`${store}/api/v1/workflow-handoffs`, {
    ...anonymous(signal),
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  });
  if (!res.ok) throw new Error(`the store answered ${res.status}`);
  const url = handoffUrl(store, decodeWire(CreateWorkflowHandoffResponseSchema, await res.json()).handoffToken);
  if (!url) throw new Error('the store gave no valid handoff');
  return url;
}

export async function digestOf(text: string): Promise<string> {
  const hash = new Uint8Array(await crypto.subtle.digest('SHA-256', new TextEncoder().encode(text)));
  return `sha256:${Array.from(hash, (b) => b.toString(16).padStart(2, '0')).join('')}`;
}
