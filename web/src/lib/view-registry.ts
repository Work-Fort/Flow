// SPDX-License-Identifier: Apache-2.0
// Pluggable workspace view registry. Views receive the shared workspace
// context and render it however they like; they never own editing — they
// call `openItem` and the shared detail view takes over.
import type { Component } from 'solid-js';
import type { UIConfig } from './ui-config';
import type { Step, Template, Transition } from '../stores/templates';
import type { Milestone } from '../stores/milestones';
import type { PlacementBody, WorkItem } from '../stores/work-items';

/** Planning context shared with views when milestones are available. */
export interface WorkspacePlanning {
  /** Milestones accepting the instance's items, in stack order. */
  milestones: Milestone[];
  /** Board scope: only items of active milestones, or everything. */
  scope: 'active' | 'all';
  /** With the active scope: the one active milestone to show; all of them when unset. */
  milestoneId?: string;
  /** Moves an item between milestones/buckets or within its group. */
  place: (item: WorkItem, body: PlacementBody) => Promise<void>;
}

export interface WorkspaceViewProps {
  /** The board's name. */
  name: string;
  template: Template;
  steps: Step[];
  transitions: Transition[];
  items: WorkItem[];
  config: UIConfig;
  openItem: (item: WorkItem) => void;
  /** Link target of an item (open in a new tab); defaults to its canonical path. */
  itemHref?: (item: WorkItem) => string;
  planning?: WorkspacePlanning;
  /** The items with an open blocker, by ID, each with what blocks it. */
  blocked?: ReadonlyMap<string, string>;
  /** What an item at the blocked step waits for; '' when unknown. */
  blockReason?: (itemId: string) => string;
  /** Display name of an assignee; defaults to the stored value. */
  ownerName?: (id: string) => string;
}

export interface WorkspaceViewDefinition {
  id: string;
  label: string;
  component: Component<WorkspaceViewProps>;
}

export function createViewRegistry(initial: WorkspaceViewDefinition[] = []) {
  const views = new Map<string, WorkspaceViewDefinition>();
  for (const v of initial) views.set(v.id, v);
  return {
    register(def: WorkspaceViewDefinition) {
      views.set(def.id, def);
    },
    has(id: string): boolean {
      return views.has(id);
    },
    get(id: string): WorkspaceViewDefinition | undefined {
      return views.get(id);
    },
    list(): WorkspaceViewDefinition[] {
      return [...views.values()];
    },
    /** Registered views, optionally restricted/ordered by a ui_config `views` list. */
    available(allowed?: string[]): WorkspaceViewDefinition[] {
      if (!allowed || allowed.length === 0) return [...views.values()];
      const picked = allowed.map((id) => views.get(id)).filter((v): v is WorkspaceViewDefinition => !!v);
      return picked.length > 0 ? picked : [...views.values()];
    },
  };
}

export type ViewRegistry = ReturnType<typeof createViewRegistry>;
