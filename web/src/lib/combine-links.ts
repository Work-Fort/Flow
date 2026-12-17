// SPDX-License-Identifier: Apache-2.0
// Builds Combine UI deep-links (branch compare, local PR, upstream PR,
// commits) for a work item. Routes are relative `/combine/...` paths that
// Scope opens via the `workfort:open-route` event (Scope runs
// `<Router explicitLinks>`, so plain anchors would not navigate).
import type { Instance } from '../stores/instances';
import type { ExternalLink, WorkItem } from '../stores/work-items';

export type CombineLinkKind = 'compare' | 'pull' | 'upstream_pull' | 'commit';

export interface CombineLink {
  kind: CombineLinkKind;
  label: string;
  route: string;
}

export interface ExternalUrlLink {
  label: string;
  url: string;
}

export interface CombineLinks {
  repo: string | null;
  routes: CombineLink[];
  /** External (GitHub) URLs not already listed in the item's external links. */
  external: ExternalUrlLink[];
}

function str(v: unknown): string {
  return typeof v === 'string' ? v.trim() : '';
}

/** Normalizes a repo path; returns null when it is empty or unsafe. */
export function normalizeRepo(raw: unknown): string | null {
  let repo = str(raw).replace(/^\/+|\/+$/g, '');
  repo = repo.replace(/\.git$/, '').replace(/\/+$/, '');
  if (!repo) return null;
  const segments = repo.split('/');
  if (segments.some((s) => s === '' || s === '.' || s === '..')) return null;
  return repo;
}

function configRepo(config: unknown): unknown {
  let c = config;
  if (typeof c === 'string') {
    try {
      c = JSON.parse(c);
    } catch {
      return undefined;
    }
  }
  return c && typeof c === 'object' ? (c as Record<string, unknown>).repo : undefined;
}

/** Resolves the Combine repo from item fields, falling back to the instance's combine integration config. */
export function resolveCombineRepo(item: Pick<WorkItem, 'fields'> | null | undefined, instance?: Pick<Instance, 'integration_configs'> | null): string | null {
  const fromField = normalizeRepo(item?.fields?.combine_repo);
  if (fromField) return fromField;
  for (const ic of instance?.integration_configs ?? []) {
    if (ic?.adapter_type !== 'combine') continue;
    const repo = normalizeRepo(configRepo(ic.config));
    if (repo) return repo;
  }
  return null;
}

function branchName(v: unknown): string {
  return str(v).replace(/^refs\/heads\//, '');
}

/** Parses a positive integer from a number or numeric string. */
export function positiveInt(v: unknown): number | null {
  let n: number;
  if (typeof v === 'number') n = v;
  else if (typeof v === 'string' && /^\d+$/.test(v.trim())) n = Number(v.trim());
  else return null;
  return Number.isSafeInteger(n) && n > 0 ? n : null;
}

const SHA_RE = /^[0-9a-fA-F]{7,40}$/;

function sha(v: unknown): string | null {
  const s = str(v);
  return SHA_RE.test(s) ? s.toLowerCase() : null;
}

function httpUrl(v: unknown): string | null {
  const s = str(v);
  if (!s) return null;
  try {
    const u = new URL(s);
    return u.protocol === 'http:' || u.protocol === 'https:' ? s : null;
  } catch {
    return null;
  }
}

/** Builds all Combine routes and external URLs for a work item. */
export function buildCombineLinks(
  item: Pick<WorkItem, 'fields' | 'approved_commit'> | null | undefined,
  instance?: Pick<Instance, 'integration_configs'> | null,
  externalLinks: readonly Pick<ExternalLink, 'url'>[] = []
): CombineLinks {
  const fields = item?.fields ?? {};
  const external: ExternalUrlLink[] = [];
  const ghUrl = httpUrl(fields.github_pr_url);
  if (ghUrl && !externalLinks.some((l) => l.url === ghUrl)) {
    external.push({ label: 'GitHub PR', url: ghUrl });
  }

  const repo = resolveCombineRepo(item, instance);
  if (!repo) return { repo: null, routes: [], external };
  const base = `/combine/repos/${repo}`;
  const routes: CombineLink[] = [];

  const head = branchName(fields.combine_branch);
  if (head) {
    const baseBranch = branchName(fields.base_branch);
    const q = baseBranch
      ? `base=${encodeURIComponent(baseBranch)}&head=${encodeURIComponent(head)}`
      : `head=${encodeURIComponent(head)}`;
    routes.push({ kind: 'compare', label: baseBranch ? `Compare ${baseBranch}…${head}` : `Compare ${head}`, route: `${base}/compare?${q}` });
  }

  const pr = positiveInt(fields.combine_pr_number);
  if (pr) routes.push({ kind: 'pull', label: `Combine PR #${pr}`, route: `${base}/pulls/${pr}` });

  const ghPr = positiveInt(fields.github_pr_number);
  if (ghPr) routes.push({ kind: 'upstream_pull', label: `Upstream PR #${ghPr}`, route: `${base}/upstream/pulls/${ghPr}` });

  const commits: { sha: string; labels: string[] }[] = [];
  const addCommit = (label: string, v: unknown) => {
    const s = sha(v);
    if (!s) return;
    const existing = commits.find((c) => c.sha === s);
    if (existing) {
      if (!existing.labels.includes(label)) existing.labels.push(label);
    } else {
      commits.push({ sha: s, labels: [label] });
    }
  };
  addCommit('Approved', sha(item?.approved_commit) ? item?.approved_commit : fields.approved_commit);
  addCommit('Published', fields.published_commit);
  addCommit('Merge commit', fields.github_pr_merge_sha);
  for (const c of commits) {
    routes.push({ kind: 'commit', label: `${c.labels.join(' / ')} ${c.sha.slice(0, 7)}`, route: `${base}/commits/${c.sha}` });
  }

  return { repo, routes, external };
}

/** Asks the Scope shell to open a (Combine) route. */
export function openCombineRoute(route: string): void {
  window.dispatchEvent(new CustomEvent('workfort:open-route', { detail: route }));
}
