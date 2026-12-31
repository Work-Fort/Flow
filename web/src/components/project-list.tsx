// SPDX-License-Identifier: Apache-2.0
import { For, Show } from 'solid-js';
import { createResource } from '../lib/resource';
import { flowAPI } from '../client';
import type { Project } from '../stores/projects';

interface Props {
  onSelect: (project: Project) => void;
}

export function ProjectList(props: Props) {
  const [projects] = createResource<Project[]>(
    () => flowAPI.get<Project[]>('/v1/projects')
  );

  return (
    <>
      <Show when={projects.loading}>
        <void-stack gap="tight">
          <void-skeleton shape="text" />
          <void-skeleton shape="text" />
        </void-stack>
      </Show>
      <Show when={projects.error}>
        <void-banner color="error">
          <void-banner-description>Failed to load projects</void-banner-description>
        </void-banner>
      </Show>
      <Show when={projects()}>
        <Show
          when={(projects() ?? []).length > 0}
          fallback={
            <void-empty bordered size="sm">
              <h3>No projects yet</h3>
              <p>Create a project to start tracking workflows.</p>
            </void-empty>
          }
        >
          <void-rows>
            <For each={projects()!}>
              {(p) => (
                <void-row data-project={p.id}>
                  <void-row-text>
                    <span>{p.name}</span>
                    <Show when={p.channel_name}>
                      <span data-void-type="caption">{p.channel_name}</span>
                    </Show>
                  </void-row-text>
                  <void-button variant="outline" size="sm" aria-label={`Open ${p.name}`} onClick={() => props.onSelect(p)}>
                    Open
                  </void-button>
                </void-row>
              )}
            </For>
          </void-rows>
        </Show>
      </Show>
    </>
  );
}
