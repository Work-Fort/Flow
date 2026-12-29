// SPDX-License-Identifier: Apache-2.0
// Combine's references to a private repository while the wizard is open. Each
// is made with the person's token, which goes nowhere else.
import { timestampMs } from '@bufbuild/protobuf/wkt';
import type { CreateImportSourceResponse } from '@workfort/proto';
import type { ProvisioningAPI } from '../stores/provisioning';

/** Time that must be left for a plan to be made and started. */
const MARGIN_MS = 5 * 60_000;

export interface ImportRequest {
  sourceUrl: string;
  teamId: string;
  token: string;
}

export class ImportAccess {
  private held?: { request: ImportRequest; source: CreateImportSourceResponse };

  constructor(private readonly api: Pick<ProvisioningAPI, 'createImportSource' | 'dropImportSource'>) {}

  /** A reference for `request`: the one it has when that still fits, else a new one. None without a request. */
  async ensure(request: ImportRequest | null): Promise<CreateImportSourceResponse | undefined> {
    const held = this.held;
    if (request && held && same(held.request, request) && lasts(held.source)) return held.source;
    this.abandon();
    if (!request) return undefined;
    const source = await this.api.createImportSource(request);
    this.held = { request, source };
    return source;
  }

  /** The setup uses the reference now. */
  started(): void {
    this.held = undefined;
  }

  /** Withdraws the reference. It also ends by itself within an hour, so a failure needs no answer. */
  abandon(): void {
    if (this.held) void this.api.dropImportSource(this.held.source.importRef).catch(() => {});
    this.held = undefined;
  }
}

const same = (a: ImportRequest, b: ImportRequest) => a.sourceUrl === b.sourceUrl && a.teamId === b.teamId && a.token === b.token;
const lasts = (s: CreateImportSourceResponse) => !s.expiresAt || timestampMs(s.expiresAt) - Date.now() > MARGIN_MS;
