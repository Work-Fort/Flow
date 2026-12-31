// SPDX-License-Identifier: Apache-2.0
import { describe, expect, it } from 'vitest';
import { blockedBy, type BlockedItem } from '../src/stores/boards';

const item = (over: Partial<BlockedItem>): BlockedItem => ({ id: 'wi_a', title: 'A', step_id: 's', blockers: [], hidden_blocker: false, ...over });
const blocker = (id: string, title: string) => ({ id, title, instance_id: 'ins_1' });

describe('blockedBy', () => {
  it('names the blockers', () => {
    expect(blockedBy(item({ blockers: [blocker('wi_b', 'Move DB'), blocker('wi_c', '')] }))).toBe('Blocked by Move DB, wi_c');
  });

  it('does not name a blocker the viewer cannot read', () => {
    expect(blockedBy(item({ hidden_blocker: true }))).toBe("Blocked by an item you can't see");
    expect(blockedBy(item({ hidden_blocker: true, blockers: [blocker('wi_b', 'Move DB')] }))).toBe("Blocked by Move DB and an item you can't see");
  });
});
