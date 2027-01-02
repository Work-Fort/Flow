// SPDX-License-Identifier: Apache-2.0
import { create } from '@bufbuild/protobuf';
import { ExportTextFindingKind, ExportTextFindingSchema, WorkflowBundleSchema } from '@workfort/proto';
import { describe, expect, it } from 'vitest';
import { formatFlowRoute, parseFlowRoute } from '../src/lib/deeplink';
import { choicesFor, editsFrom, handoffUrl, leftOut, namesIn, replaceNames, replacementsFor, sentenceWith, storeBase, suggestionFor, textsOf } from '../src/lib/share';
import { abilitiesOf, abilitySummary } from '../src/lib/workflow-facts';

const bundle = create(WorkflowBundleSchema, {
  steps: [
    { key: 'ask', name: 'Request' },
    { key: 'boss', name: 'Manager', approval: { approverRoleSlot: 'role_1' } },
  ],
  slots: [{ key: 'role_1', kind: 'role', label: 'Approvers of Manager' }],
  transitions: [{ key: 'go', name: 'Go', fromStep: 'ask', toStep: 'boss' }],
  hooks: [
    { transition: 'go', adapterType: 'nexus', action: 'submit_job' },
    { transition: 'go', adapterType: 'chat', action: 'post_message', text: 'Hi' },
  ],
  starterRules: [{ key: 'r', on: 'item.created', actions: [{ kind: { case: 'wake', value: { prompt: 'Go' } } }] }],
});
const finding = (matchedText: string, location: string, kind = ExportTextFindingKind.PERSON, suggestedSlotKey = '') =>
  create(ExportTextFindingSchema, { matchedText, location, kind, suggestedSlotKey, excerpt: matchedText });

describe('texts of a workflow', () => {
  it('lists what people wrote, and nothing with a fixed meaning', () => {
    const json = JSON.stringify({
      key: 'k', name: 'Buy',
      hooks: [{ action: 'post_message', channel_slot: 'c', text: 'Hi' }],
      starter_rules: [{ key: 'r', on: 'schedule', schedule: '0 8 * * 1', vars: { 'a.key': 'Maya' }, actions: [{ create_item: { title: 'T', fields: { on: 'Tom' } } }] }],
      preview_screens: [{ name: 'Board', kind: 'board', items: [{ step: 's', fields: [{ key: 'p', number: '5' }] }] }],
    });
    expect(textsOf(json).map((t) => t.location)).toEqual([
      'name', 'hooks[0].text', 'starter_rules[0].vars.a.key', 'starter_rules[0].actions[0].create_item.title',
      'starter_rules[0].actions[0].create_item.fields.on', 'preview_screens[0].name', 'preview_screens[0].items[0].fields[0].number',
    ]);
  });

  it('replaces each name as chosen, the longest first and only once', () => {
    const names = new Map([['Maya', 'Manager'], ['Maya Chen', 'Maya Chen'], ['#buy', 'the chat channel'], ['Tom', '']]);
    expect(replaceNames('Ask Maya, Maya Chen or Tom in #buy.', names)).toBe('Ask Manager, Maya Chen or in the chat channel.');
    expect(replaceNames('Tom pays', names)).toBe('pays');
    expect(replaceNames('a.b', new Map([['a.b', '$&']]))).toBe('$&');
  });

  it('sends each changed text once and as a whole, and drops an edit of a text that is no longer there', () => {
    const originals = [{ location: 'a', text: 'Ask Maya' }, { location: 'b', text: 'Same' }];
    const edits = editsFrom([{ location: 'a', matchedText: 'Ask Maya', replacement: 'Tell Maya' }, { location: 'b', matchedText: 'Old', replacement: 'x' }], originals);
    expect(replacementsFor(originals, edits, new Map([['Maya', 'Manager']]))).toEqual([{ location: 'a', matchedText: 'Ask Maya', replacement: 'Tell Manager' }]);
  });

  it('suggests the step for an approver and the channel for a channel, and lets every name be removed or kept', () => {
    const [maya, chat, repo] = namesIn([
      finding('Maya', 'a', undefined, 'role_1'), finding('#buy', 'a', ExportTextFindingKind.CHANNEL), finding('repo', 'a', ExportTextFindingKind.REPOSITORY), finding('Maya', 'b'),
    ]);
    expect(maya!.locations).toEqual(['a', 'b']);
    expect([maya!, chat!, repo!].map((f) => suggestionFor(f, bundle))).toEqual(['Manager', 'the chat channel', 'repo']);
    expect(choicesFor(maya!, bundle).map((c) => c.label)).toEqual(['Manager', 'Approvers of Manager', 'The chat channel', 'Keep the name']);
  });

  it('shows the sentence of a name', () => {
    expect(sentenceWith('One.\nAsk Maya at 8.30 or v1.2 now. Two.', 'Maya')).toBe('Ask Maya at 8.30 or v1.2 now.');
    expect(sentenceWith('x', 'Maya')).toBeUndefined();
  });
});

it('sums up what a workflow may do in the approved words', () => {
  expect(abilitySummary(abilitiesOf(bundle))).toBe('Start agents, send messages, run a job');
});

it('opens only a handoff on the approved store', () => {
  const token = 'A'.repeat(43);
  expect(handoffUrl('https://apps.example', token)).toBe(`https://apps.example/submit-workflow#handoff=${token}`);
  expect(handoffUrl('https://apps.example', `${token}&x`)).toBeUndefined();
  expect(storeBase('https://apps.example/')).toBe('https://apps.example');
  for (const bad of ['http://apps.example', 'javascript:alert(1)', 'https://a:b@apps.example', 'x']) expect(storeBase(bad), bad).toBeUndefined();
});

it('has an address for every page', () => {
  for (const url of ['/flow/templates/tpl_1/share', '/flow/templates/tpl_1/share/names?instance_id=ins_1&text=steps%5B0%5D', '/flow/templates/tpl_1/share/screens']) {
    expect(formatFlowRoute('/flow', parseFlowRoute(url)!)).toBe(url);
  }
  expect(parseFlowRoute('/flow/templates/tpl_1')).toBeNull();
});

it('tells what others choose from what nobody does', () => {
  const parts = ['team_id', 'project_id', 'lead', 'accepts_items_from', 'steps[0].approval.approver_role_id', 'steps[1].approval.allowed_approvers', 'integration_hooks[0].config', 'protected', 'rules[2]', 'integration_hooks[1]', 'ui_config'].map((part) => ({ part }));
  const { own, also } = leftOut(parts);
  expect(own).toEqual(['Team', 'Project', 'People and agents', 'Other boards', 'Connections to other services']);
  expect(also.map((a) => [a.name, a.caption])).toEqual([['Protection', undefined], ['Some rules', "Turned off or can't be shared"], ['Layout of the fields', "Can't be shared"]]);
  expect(leftOut([]).also).toEqual([]);
});
