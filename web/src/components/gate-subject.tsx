// SPDX-License-Identifier: Apache-2.0
// Shows what an approval at the item's gate is for: every field the server
// lists for the approver, and the digest the approval sends.
import { For, Show } from 'solid-js';
import { errorText } from '../lib/errors';
import type { GateSubjectState } from '../lib/gate-subject';

/** Commit SHAs and digests are shown whole, so they have to wrap. */
const WRAP = { 'overflow-wrap': 'anywhere' } as const;

export function GateSubject(props: { state: GateSubjectState }) {
  const subject = () => props.state.subject();
  return (
    <void-stack gap="inside" data-testid="gate-subject">
      <Show when={props.state.changed()}>
        <void-banner color="warning" role="alert" data-testid="gate-subject-changed">
          <void-banner-title>What this gate approves has changed</void-banner-title>
          <void-banner-description>Nothing was approved for the new one. Check it below, then approve again.</void-banner-description>
        </void-banner>
      </Show>
      <Show when={props.state.missing()}>
        <void-banner color="warning" data-testid="gate-subject-missing">
          <void-banner-title>Nothing to approve</void-banner-title>
          <void-banner-description>
            Workflows has no valid record of what this gate approves for this item. Reject it and bring it to the gate again.
          </void-banner-description>
        </void-banner>
      </Show>
      <Show when={props.state.error()}>
        <void-banner color="error" data-testid="gate-subject-error">
          <void-banner-description>Could not load what this gate approves: {errorText(props.state.error())}</void-banner-description>
          <void-banner-actions>
            <void-button size="sm" variant="outline" data-action="reload-gate-subject" onClick={() => props.state.retry()}>
              Try again
            </void-button>
          </void-banner-actions>
        </void-banner>
      </Show>
      <Show when={subject()}>
        <void-description-list justify="start">
          <dl>
            <div>
              <dt>Kind</dt>
              <dd data-subject="kind">{subject()!.kind}</dd>
            </div>
            <div>
              <dt>Ref</dt>
              <dd data-subject="ref" style={WRAP}>{subject()!.ref}</dd>
            </div>
            <For each={subject()!.details}>
              {(d) => (
                <div>
                  <dt>{d.label || d.key}</dt>
                  <dd data-subject-detail={d.key} style={WRAP}>{d.value}</dd>
                </div>
              )}
            </For>
            <div>
              <dt>Digest</dt>
              <dd data-subject="digest" style={WRAP}>{subject()!.digest}</dd>
            </div>
          </dl>
        </void-description-list>
      </Show>
    </void-stack>
  );
}

/** Whether <GateSubject> has anything to show. */
export function hasGateSubject(s: GateSubjectState): boolean {
  return !!s.subject() || s.missing() || !!s.error();
}
