// SPDX-License-Identifier: Apache-2.0
import type { Template } from '../src/stores/templates';

/** An imported workflow as Flow answers it, with each kind of slot still empty. */
export function purchases(): Template {
  const template_id = 'tpl_p';
  return {
    id: template_id,
    name: 'Purchases',
    description: '',
    version: 1,
    slots: [
      { key: 'manager', kind: 'role', label: 'Manager', description: 'Says yes or no to a request' },
      { key: 'finance', kind: 'role', label: 'Finance', description: 'Checks the budget' },
      { key: 'buyer', kind: 'agent', label: 'Places the order', description: 'After both said yes' },
      { key: 'news', kind: 'channel', label: 'Chat channel' },
      { key: 'checks', kind: 'job', label: 'Job in Compute', optional: true },
      { key: 'unused', kind: 'role', label: 'Nobody needs this' },
    ],
    steps: [
      { id: 'stp_1', template_id, key: 'asked', name: 'Asked', type: 'task', position: 0, timed_wake: { at_field: 'due_on', agent_id: 'slot:buyer', prompt: 'Go' } },
      { id: 'stp_2', template_id, key: 'manager', name: 'Manager', type: 'gate', position: 1, approval: { mode: 'any', required_approvers: 1, approver_role_id: 'slot:manager' } },
      { id: 'stp_3', template_id, key: 'ordered', name: 'Ordered', type: 'task', position: 2 },
    ],
    transitions: [
      { id: 'trn_1', template_id, key: 'ask', name: 'Ask', from_step_id: 'stp_1', to_step_id: 'stp_2', required_role_id: 'slot:finance' },
      { id: 'trn_2', template_id, key: 'order', name: 'Order', from_step_id: 'stp_2', to_step_id: 'stp_3', required_role_id: 'slot:manager' },
    ],
    integration_hooks: [
      { id: 'ih_1', transition_id: 'trn_1', adapter_type: 'git-forge', action: 'require_commits', config: {} },
      { id: 'ih_2', transition_id: 'trn_2', adapter_type: 'chat', action: 'post_message', config: { channel: 'slot:news', template: 'Ordered' } },
      { id: 'ih_3', transition_id: 'trn_2', adapter_type: 'nexus', action: 'submit_job', config: { job: 'slot:checks' } },
    ],
    starter_rules: [
      {
        key: 'ask',
        on: 'item.entered_step',
        do: [{ post: { channel: 'slot:news', mentions: ['slot:buyer', 'sam'], text: 'Hi' } }, { wake: { agent_id: 'slot:buyer', prompt: 'Go' } }],
      },
      { key: 'note', do: [{ update_fields: { fields: { a: 'b' } } }] },
    ],
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
  } as Template;
}
