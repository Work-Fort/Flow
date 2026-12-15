// SPDX-License-Identifier: Apache-2.0
import { describe, expect, it } from 'vitest';
import { mergeUIConfig, parseUIConfig, resolveView } from '../src/lib/ui-config';
import { createViewRegistry } from '../src/lib/view-registry';

const registered = (ids: string[]) => (id: string) => ids.includes(id);

describe('parseUIConfig', () => {
  it('ignores malformed input and unknown keys', () => {
    expect(parseUIConfig(null)).toEqual({});
    expect(parseUIConfig('not json')).toEqual({});
    expect(parseUIConfig([1, 2])).toEqual({});
    expect(parseUIConfig({ foo: 1, default_view: 'list', card_fields: ['priority', 3] })).toEqual({
      default_view: 'list',
      card_fields: ['priority'],
    });
  });

  it('accepts field_hints as an array or a map', () => {
    const fromArray = parseUIConfig({ field_hints: [{ key: 'requirements', type: 'string_list' }, { type: 'bad' }] });
    expect(fromArray.field_hints).toEqual([{ key: 'requirements', type: 'string_list' }]);
    const fromMap = parseUIConfig({
      field_hints: { severity: { type: 'enum', options: ['s1', 's2'], label: 'Severity' }, done: 'boolean', x: { type: 'weird' } },
    });
    expect(fromMap.field_hints).toEqual([
      { key: 'severity', type: 'enum', options: ['s1', 's2'], label: 'Severity' },
      { key: 'done', type: 'boolean' },
      { key: 'x', type: 'string' },
    ]);
  });

  it('merges instance over template key by key', () => {
    expect(mergeUIConfig({ default_view: 'list' }, { default_view: 'kanban', card_fields: ['id'] })).toEqual({
      default_view: 'list',
      card_fields: ['id'],
    });
  });
});

describe('resolveView precedence (#flow#4448)', () => {
  const base = { instance: {}, template: {}, stepCount: 3, isRegistered: registered(['kanban', 'list']) };

  it('defaults to kanban with >= 2 steps, list otherwise', () => {
    expect(resolveView(base)).toBe('kanban');
    expect(resolveView({ ...base, stepCount: 1 })).toBe('list');
  });

  it('user toggle > instance > template > default', () => {
    expect(resolveView({ ...base, template: { default_view: 'list' } })).toBe('list');
    expect(resolveView({ ...base, instance: { default_view: 'kanban' }, template: { default_view: 'list' } })).toBe('kanban');
    expect(resolveView({ ...base, userChoice: 'list', instance: { default_view: 'kanban' } })).toBe('list');
  });

  it('skips unregistered view IDs and falls back to list', () => {
    expect(resolveView({ ...base, userChoice: 'queue', instance: { default_view: 'inbox' }, template: { default_view: 'list' } })).toBe('list');
    expect(resolveView({ ...base, isRegistered: registered([]) })).toBe('list');
  });
});

describe('view registry', () => {
  it('filters and orders by ui_config views, ignoring unknown IDs', () => {
    const C = () => null;
    const reg = createViewRegistry([
      { id: 'kanban', label: 'Board', component: C },
      { id: 'list', label: 'List', component: C },
    ]);
    expect(reg.available(['list', 'queue']).map((v) => v.id)).toEqual(['list']);
    expect(reg.available(['queue']).map((v) => v.id)).toEqual(['kanban', 'list']);
    reg.register({ id: 'queue', label: 'Queue', component: C });
    expect(reg.has('queue')).toBe(true);
  });
});
