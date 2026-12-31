// SPDX-License-Identifier: Apache-2.0
// Which gated sections the caller may open. Flow has no call that lists the
// caller's rights, so each section's own list is asked: 403 means no access,
// 404 that this Flow does not serve it. The project list leaves out what the
// caller may not read instead of refusing, so today Projects always shows; an
// empty list may also be a new Flow, whose first project is created there.
import { flowAPI, FlowAPIError } from '../client';
import { createResource } from '../lib/resource';

async function readable(path: string): Promise<boolean> {
  try {
    await flowAPI.get(path);
    return true;
  } catch (err) {
    // Any other failure says nothing about access; the page itself reports it.
    return !(err instanceof FlowAPIError && (err.status === 403 || err.status === 404));
  }
}

/** Access to the gated sections; false until the answer is in, so a section never shows and then goes away. */
export function createSectionAccess(projectId: () => string | undefined) {
  const [projects] = createResource(() => readable('/v1/projects'));
  const [agents] = createResource(() => readable('/v1/agents'));
  // The audit page shows the log of the selected project, or of all of them.
  const [audit] = createResource(
    () => ({ id: projectId() }),
    ({ id }) => readable(`/v1/audit?limit=1${id ? `&project_id=${encodeURIComponent(id)}` : ''}`)
  );
  return {
    projects: () => projects() ?? false,
    agents: () => agents() ?? false,
    audit: () => audit() ?? false,
  };
}
