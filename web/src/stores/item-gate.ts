// SPDX-License-Identifier: Apache-2.0
// What an approval at a work item's current gate is for (GET /v1/items/{id}/gate).
import { ItemGateSchema, fromWireJson, type ApprovalSubject, type ItemGate } from '@workfort/proto';
import { flowAPI } from '../client';

export type { ApprovalSubject, ItemGate };

type JsonValue = Parameters<typeof fromWireJson>[1];

export async function fetchItemGate(itemId: string): Promise<ItemGate> {
  return fromWireJson(ItemGateSchema, await flowAPI.get<JsonValue>(`/v1/items/${encodeURIComponent(itemId)}/gate`));
}
