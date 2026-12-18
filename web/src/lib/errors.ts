// SPDX-License-Identifier: Apache-2.0
import { FlowAPIError } from '../client';

/** Human-readable text for an API or runtime error (Huma problem details aware). */
export function errorText(err: unknown): string {
  if (err instanceof FlowAPIError) {
    try {
      const parsed = JSON.parse(err.message) as { detail?: string; title?: string };
      return parsed.detail || parsed.title || err.message;
    } catch {
      return err.message;
    }
  }
  return err instanceof Error ? err.message : String(err);
}
