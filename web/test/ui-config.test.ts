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

describe('quick_view', () => {
  const parse = (quick_view: unknown) => parseUIConfig({ quick_view }).quick_view;

  it('keeps at most four facts, by key or with a label', () => {
    expect(parse({ facts: ['assignee', { key: ' starts_on ', label: 'Starts' }, 'assignee', 3, { label: 'x' }, 'a', 'b', 'c'] })).toEqual({
      facts: [{ key: 'assignee' }, { key: 'starts_on', label: 'Starts' }, { key: 'a' }, { key: 'b' }],
    });
  });

  it('keeps a person with a name, and a role when it has one', () => {
    expect(parse({ person: { name: ' full_name ', role: 'job' } })).toEqual({ person: { name: 'full_name', role: 'job' } });
    expect(parse({ person: { name: 'full_name', role: 3 } })).toEqual({ person: { name: 'full_name' } });
    for (const person of ['full_name', null, {}, { role: 'job' }, { name: ' ' }]) expect(parse({ person })).toBeUndefined();
  });

  it('keeps the blocks in order, without unknown, incomplete and repeated ones', () => {
    expect(
      parse({
        blocks: [
          'response',
          { type: 'text' },
          { type: 'text', key: 'description', label: 'What is wrong' },
          { type: 'text', key: 'cause' },
          { type: 'iframe', key: 'x' },
          { type: 'progress', key: 'tasks', max: -1 },
          { type: 'progress', key: 'boxes', max: 12 },
          'response',
        ],
      })
    ).toEqual({
      blocks: [
        { type: 'response' },
        { type: 'text', key: 'description', label: 'What is wrong' },
        { type: 'text', key: 'cause' },
        { type: 'progress', key: 'tasks' },
        { type: 'progress', key: 'boxes', max: 12 },
      ],
    });
  });

  it('is not set when nothing in it is usable, so the template or the standard view applies', () => {
    for (const bad of [null, 'x', [], {}, { facts: [], blocks: [] }, { facts: 'assignee', blocks: [{ type: 'nope' }] }]) expect(parse(bad)).toBeUndefined();
    const template = parseUIConfig({ quick_view: { facts: ['team'] } });
    expect(mergeUIConfig(parseUIConfig({ quick_view: {} }), template).quick_view).toEqual({ facts: [{ key: 'team' }] });
    expect(mergeUIConfig(parseUIConfig({ quick_view: { blocks: ['files'] } }), template).quick_view).toEqual({ blocks: [{ type: 'files' }] });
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
