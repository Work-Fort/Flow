// SPDX-License-Identifier: Apache-2.0
// Answers for Flow's API with what stretches a layout: long names, words that
// cannot break, wide tables and code.
import type { Page } from '@playwright/test';

const WORD = 'feature/very-long-branch-name_without_any_space_'.repeat(4);
const LONG = 'Fix the horizontal overflow of the quick view after a refresh in the desktop app and keep every button within reach';
const AT = '2026-12-18T10:00:00Z';

const STEPS = ['Triage', 'In progress', 'Waiting for the local review', 'Publish gate', 'Merged', 'Released', 'Closed without publishing'];

const template = {
  id: 'tpl_1', name: 'sdlc', description: '', version: 1, created_at: AT, updated_at: AT,
  steps: STEPS.map((name, position) => ({ id: `stp_${position}`, template_id: 'tpl_1', key: `s${position}`, name, type: position === 3 ? 'gate' : 'task', position })),
  transitions: [
    ['ready', 'Hand in the finished work for the local review', 1, 2],
    ['back', 'Return the unfinished work to triage', 1, 0],
    ['close', 'Close Without Publishing', 1, 6],
  ].map(([key, name, from, to]) => ({ id: `trn_${key}`, template_id: 'tpl_1', key, name, from_step_id: `stp_${from}`, to_step_id: `stp_${to}` })),
};

const instances = ['Flow development and release workflow of the whole team', WORD].map((name, i) => ({
  id: `ins_${i + 1}`, key: `k${i}`, template_id: 'tpl_1', project_id: 'prj_1', name, status: 'active', created_at: AT, updated_at: AT,
}));

const DESCRIPTION = [
  `A plain paragraph with ${WORD} in it and a link to https://example.com/${WORD}.`,
  `\`\`\`sh\n${'echo a-long-command --with-many-flags '.repeat(8)}\n\`\`\``,
  `Inline \`${WORD}\` code.`,
  `| Name | Value | Third | Fourth | Fifth |\n| --- | --- | --- | --- | --- |\n| ${WORD} | ${WORD} | c | d | e |`,
  `- [ ] ${LONG}\n- [x] ${WORD}`,
].join('\n\n');

const item = (n: number) => ({
  id: `wi_${n}`, instance_id: 'ins_1', title: n % 2 ? LONG : WORD, description: DESCRIPTION,
  current_step_id: `stp_${n === 3 ? 3 : 1}`, assigned_agent_id: 'agt_dev', priority: 'high',
  fields: {
    instructions: `Use ${WORD}`, requester: 'agt_dev', due_at: '2026-12-24T09:00:00Z', combine_branch: WORD, ticket: 'OPS-7',
    action_urls: [{ label: WORD, url: `https://example.com/${WORD}` }],
  },
  tags: ['web', 'a-rather-long-tag-name', WORD.slice(0, 60)], milestone_id: 'ms_1', bucket: 'backlog', can_write: true, can_comment: true, created_at: AT, updated_at: AT,
});

const entry = (n: number) => ({
  id: `wi_${n}`, title: item(n).title, instance_id: 'ins_1', instance_name: instances[n % 2].name, project_id: 'prj_1',
  project_name: n % 2 ? 'Flow' : WORD, template_id: n === 4 ? 'tpl_builtin_human_action' : 'tpl_1', template_key: n === 4 ? 'human-action' : 'sdlc',
  current_step_id: n === 4 ? 'stp_ha_open' : item(n).current_step_id, status: STEPS[n === 3 ? 3 : 2], tone: 'info', step_type: n === 3 ? 'gate' : 'task',
  is_terminal: false, assigned_agent_id: 'agt_dev', action_kind: n === 3 ? 'both' : 'assigned', priority: 'high',
  due_at: n === 2 ? undefined : '2026-12-24T09:00:00Z', url: `/flow/work-items/wi_${n}`, tags: item(n).tags, updated_at: AT,
});

const comment = (n: number) => ({
  id: `cmt_${n}`, work_item_id: 'wi_1', author_principal: 'agt_dev', body: n === 3 ? DESCRIPTION : `★ message ${n} ${WORD}`,
  attachment_ids: [], kind: n === 2 ? 'review' : 'comment', created_at: AT, deleted: false,
});

const board = {
  instance_id: 'ins_1', instance_key: 'k0', name: instances[0].name, status: 'active', project_id: 'prj_1', project_name: WORD,
  done: 3, total: 9, in_progress: 2, excluded: 1, updated_at: AT,
  steps: template.steps.map((s) => ({ id: s.id, key: s.key, name: s.name, type: s.type, phase: 'open', count: 2 })),
};

const milestone = {
  id: 'ms_1', key: 'm1', name: WORD, description: LONG, scope_type: 'org', scope_id: 'default', status: 'active', position: 1, created_at: AT, updated_at: AT,
};
const project = { id: 'prj_1', name: WORD, key: 'flow', description: LONG, status: 'active', created_at: AT, updated_at: AT };

const principals = [
  { kind: 'user', principal: 'sub-kaz', username: 'kaz', display_name: 'Kaz Walker', enabled: true },
  { kind: 'agent', principal: 'agt_dev', username: 'flow-dev-with-a-long-user-name', display_name: 'Flow Development Agent With A Long Name', enabled: true },
];

function answer(path: string): unknown {
  const ids = [1, 2, 3, 4, 5, 6];
  const one = path.match(/^items\/wi_(\d)(?:\/(\w+))?/);
  if (one) {
    const n = Number(one[1]);
    switch (one[2]) {
      case undefined: return item(n);
      case 'comments': return [1, 2, 3].map(comment);
      case 'history': return [{ id: 'h1', work_item_id: `wi_${n}`, from_step_id: 'stp_0', to_step_id: 'stp_1', transition_id: 't', triggered_by: 'agt_dev', reason: WORD, report: DESCRIPTION, timestamp: AT }];
      case 'gate': return { can_approve: true, can_reject: true, subject: { kind: 'release', ref: 'c'.repeat(40), digest: 'a'.repeat(64), details: [{ key: 'branch', label: 'Branch', value: WORD }] } };
      case 'approvals': case 'attachments': case 'links': return [];
      default: return undefined;
    }
  }
  if (/^instances\/\w+\/items/.test(path)) return ids.map(item);
  if (/^instances\/\w+$/.test(path)) return instances[0];
  if (/^templates\/\w+$/.test(path)) return template;
  if (/^projects\/\w+$/.test(path)) return project;
  switch (path) {
    case 'items': return { items: ids.map(entry), total: 120 };
    case 'instances': return instances;
    case 'templates': return [template];
    case 'projects': return [project];
    case 'boards': return [board];
    case 'milestones': return [milestone];
    case 'principals': return { available: true, principals };
    case 'me/action-summary': return { assigned_count: 6, approval_count: 1, total_count: 6 };
    case 'me/preferences': return { preferences: {} };
    case 'agents': case 'audit': case 'schedules': return [];
    default: return undefined;
  }
}

/** Answers every API call of the page. */
export async function stubAPI(page: Page): Promise<void> {
  await page.route(/\/v1\//, (route) => {
    const body = answer(new URL(route.request().url()).pathname.replace(/^.*?\/v1\//, ''));
    return body === undefined ? route.fulfill({ status: 404, json: { detail: 'not found' } }) : route.fulfill({ json: body });
  });
}
