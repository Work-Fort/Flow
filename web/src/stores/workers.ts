// SPDX-License-Identifier: Apache-2.0
// The ephemeral worker of a work item (GET /v1/items/{id}/worker).
import { flowAPI } from '../client';

/** Whether a worker runs for the item; false when it has none or it cannot be read. */
export async function isWorkerRunning(itemId: string): Promise<boolean> {
  try {
    const worker = await flowAPI.get<{ state?: string } | null>(`/v1/items/${encodeURIComponent(itemId)}/worker`);
    return worker?.state === 'running';
  } catch {
    return false;
  }
}
