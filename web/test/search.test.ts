// SPDX-License-Identifier: Apache-2.0
import { describe, expect, it } from 'vitest';
import { decodeSearch, timestampISO } from '../src/stores/search';

describe('decodeSearch', () => {
  it('reads an answer without items', () => {
    expect(decodeSearch({ total: 0 })).toMatchObject({ items: [], total: 0 });
    // A page past the last match.
    expect(decodeSearch({ total: 40 })).toMatchObject({ items: [], total: 40 });
    // As older Flow daemons send it.
    expect(decodeSearch({ items: [], total: 0 })).toMatchObject({ items: [], total: 0 });
  });

  it('reads rows with and without a pull request and unset fields', () => {
    const { items, total } = decodeSearch({
      items: [
        {
          id: 'wi_1', title: 'Add types', instance_id: 'ins_1', instance_name: 'sdlc', current_step_id: 'stp_1', is_terminal: false,
          priority: 'high', action_urls_count: 2, updated_at: '2026-12-21T20:57:44.112368558Z', pr: { forge: 'github', number: 17, combine_branch: 'feat/x' },
        },
        { id: 'wi_2', title: 'Done', is_terminal: true, updated_at: '2026-12-21T00:00:00Z', added_later: 1 },
      ],
      total: 2,
    });
    expect(total).toBe(2);
    expect(items[0]).toMatchObject({ id: 'wi_1', instanceId: 'ins_1', isTerminal: false, actionKind: '', actionUrlsCount: 2 });
    expect(items[0].pr).toMatchObject({ forge: 'github', number: 17, repo: '', combineBranch: 'feat/x' });
    expect(timestampISO(items[0].updatedAt)).toBe('2026-12-21T20:57:44.112Z');
    expect(items[1]).toMatchObject({ isTerminal: true, status: '', dueAt: '', assignedAgentId: '', projectId: '' });
    expect(items[1].pr).toBeUndefined();
    expect(items[1].createdAt).toBeUndefined();
    expect(timestampISO(items[1].createdAt)).toBe('');
  });
});
