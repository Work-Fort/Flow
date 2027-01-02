// SPDX-License-Identifier: Apache-2.0
import { flowAPI } from '../client';
import type { StarterRule } from './templates';

export interface IntegrationConfig {
  id?: string;
  instance_id?: string;
  adapter_type: string;
  /** Adapter config; usually a parsed object, possibly a JSON string. */
  config?: unknown;
}

export interface Instance {
  id: string;
  key?: string;
  template_id: string;
  template_version: number;
  team_id: string;
  project_id?: string;
  name: string;
  status: string;
  ui_config?: unknown;
  integration_configs?: IntegrationConfig[];
  created_at: string;
  updated_at: string;
}

/** Lists instances, filtered client-side by project when one is given. */
export async function fetchInstances(projectId?: string | null): Promise<Instance[]> {
  const all = (await flowAPI.get<Instance[]>('/v1/instances')) ?? [];
  return projectId ? all.filter((i) => i.project_id === projectId) : all;
}

export function fetchInstance(id: string): Promise<Instance> {
  return flowAPI.get<Instance>(`/v1/instances/${encodeURIComponent(id)}`);
}

export interface CreateInstanceBody {
  template_id: string;
  team_id: string;
  name: string;
  integration_configs?: IntegrationConfig[];
  rules?: StarterRule[];
}

export function createInstance(body: CreateInstanceBody): Promise<Instance> {
  return flowAPI.post<Instance>('/v1/instances', body);
}
