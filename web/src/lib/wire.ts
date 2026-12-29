// SPDX-License-Identifier: Apache-2.0
// Messages of `@workfort/proto` as the snake_case JSON the services speak.
import { create, type DescMessage, type JsonObject, type JsonValue, type MessageInitShape, type MessageShape } from '@bufbuild/protobuf';
import { fromWireJson, toWireJson } from '@workfort/proto';

function isObject(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === 'object' && !Array.isArray(value);
}

/** Drops `null` fields: they mean "not set", but the decoders refuse them for lists. */
function stripNulls(value: unknown): JsonValue {
  if (Array.isArray(value)) return value.map(stripNulls);
  if (!isObject(value)) return value as JsonValue;
  const out: JsonObject = {};
  for (const [key, v] of Object.entries(value)) {
    if (v !== null && v !== undefined) out[key] = stripNulls(v);
  }
  return out;
}

/** Decodes a service's JSON into a message; throws on a malformed one. */
export function decodeWire<S extends DescMessage>(schema: S, raw: unknown): MessageShape<S> {
  if (!isObject(raw)) throw new Error('wire: the message is not a JSON object');
  return fromWireJson(schema, stripNulls(raw));
}

/** Decodes a bare array, or the list under `key`. A malformed entry is skipped, so it doesn't drop the others. */
export function decodeList<S extends DescMessage>(schema: S, raw: unknown, key: string): MessageShape<S>[] {
  const list = isObject(raw) ? raw[key] : raw;
  if (!Array.isArray(list)) return [];
  const out: MessageShape<S>[] = [];
  for (const entry of list) {
    try {
      out.push(decodeWire(schema, entry));
    } catch {
      // Skip a malformed entry.
    }
  }
  return out;
}

/** A message as its snake_case JSON object, with defaults left out. */
export function encodeWire<S extends DescMessage>(schema: S, init: MessageInitShape<S>): JsonObject {
  return toWireJson(schema, create(schema, init)) as JsonObject;
}
