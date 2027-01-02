// SPDX-License-Identifier: Apache-2.0
// What a fort has to choose from when a workflow is set up: teams and roles in
// Hive, channels in Sharkfin, repositories in Combine and build jobs in Nexus.
// Each service answers with what the person may see.
import {
  ChannelRecordSchema,
  JobFormatSchema,
  RepoSchema,
  RoleRecordSchema,
  TeamRecordSchema,
  type ChannelRecord,
  type JobBuildProfile,
  type Repo,
  type RoleRecord,
  type TeamRecord,
} from '@workfort/proto';
import { decodeList, decodeWire } from '../lib/wire';
import { fortPrefix, request } from './provisioning';

export function createSetupChoices(fort: string | undefined, signal?: AbortSignal) {
  const get = (path: string) => request('GET', `${fortPrefix(fort)}/api/${path}`, undefined, signal);
  return {
    teams: async (): Promise<TeamRecord[]> => decodeList(TeamRecordSchema, await get('hive/v1/teams'), 'teams'),
    roles: async (): Promise<RoleRecord[]> => decodeList(RoleRecordSchema, await get('hive/v1/roles'), 'roles'),
    channels: async (): Promise<ChannelRecord[]> =>
      decodeList(ChannelRecordSchema, await get('sharkfin/api/v1/channels'), 'channels').filter((c) => !c.archived),
    repos: async (): Promise<Repo[]> => decodeList(RepoSchema, await get('combine/api/v1/repos'), 'repos'),
    /** The build profiles of this fort's Nexus; empty when it runs no builds. */
    jobs: async (): Promise<JobBuildProfile[]> => decodeWire(JobFormatSchema, await get('nexus/v1/job-format')).builds,
  };
}
