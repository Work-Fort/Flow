// SPDX-License-Identifier: Apache-2.0
// Combine's grant to work on GitHub while the wizard is open. It is made with
// the person's token, which goes nowhere else.
import { timestampMs } from '@bufbuild/protobuf/wkt';
import { ForgeGrantState, type ForgeGrant } from '@workfort/proto';
import { newKey, ProvisioningFailure, type ProvisioningAPI } from '../stores/provisioning';
import type { GrantRequest } from './project-setup';

/** Time that must be left for a plan to be made and started. */
const MARGIN_MS = 5 * 60_000;

export class GrantAccess {
  private held?: { key: string; grant: ForgeGrant; revokeKey: string };
  /** What was asked for without an answer yet: asking again must not make a second grant. */
  private asked?: { key: string; idempotencyKey: string };

  /** `changed` is called with whether there is a grant now. */
  constructor(
    private readonly api: Pick<ProvisioningAPI, 'createGrant' | 'revokeGrant'>,
    private readonly changed: (held: boolean) => void = () => {}
  ) {}

  /** A grant for `request`: the one it has when that still fits, else a new one. None without a request. */
  async ensure(request: GrantRequest | null, token: string): Promise<ForgeGrant | undefined> {
    // Another token is for another account.
    const key = request ? JSON.stringify([token, request]) : '';
    if (this.held?.key === key && lasts(this.held.grant)) return this.held.grant;
    this.abandon();
    if (!request) return undefined;
    if (this.asked?.key !== key) this.asked = { key, idempotencyKey: newKey() };
    const grant = await this.api.createGrant({ ...request, token, idempotencyKey: this.asked.idempotencyKey });
    this.asked = undefined;
    this.hold({ key, grant, revokeKey: newKey() });
    if (request.target?.case === 'fork' && !grant.target?.forkVerified) {
      this.abandon();
      throw new ProvisioningFailure(422);
    }
    return grant;
  }

  /** Withdraws the grant because the person wants that. It stays held when this fails. */
  async revoke(): Promise<void> {
    const held = this.held;
    if (!held) return;
    await this.api.revokeGrant(held.grant.grantId, held.revokeKey);
    if (this.held === held) this.hold(undefined);
  }

  /** The setup uses the grant now. */
  started(): void {
    this.asked = undefined;
    this.hold(undefined);
  }

  /** Withdraws the grant. An unused one also ends by itself, so a failure needs no answer. */
  abandon(): void {
    const held = this.held;
    if (!held) return;
    void this.api.revokeGrant(held.grant.grantId, held.revokeKey).catch(() => {});
    this.hold(undefined);
  }

  private hold(held: GrantAccess['held']): void {
    this.held = held;
    this.changed(!!held);
  }
}

const lasts = (g: ForgeGrant) =>
  g.state === ForgeGrantState.PENDING && (!g.pendingUntil || timestampMs(g.pendingUntil) - Date.now() > MARGIN_MS);
