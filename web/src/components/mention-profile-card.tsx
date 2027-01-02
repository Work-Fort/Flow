// SPDX-License-Identifier: Apache-2.0
// What the card of a mention says. Only draws: the same parts in the same
// order as Chat's card, until Voidable has a shared one (wi_006143ef).
import { For, Show } from 'solid-js';
import { adoptStyles } from '../lib/adopt-styles';
import { formatDateTime, formatLastSeen } from '../lib/datetime';
import { initials } from '../lib/media';
import type { MentionProfile, PersonProfile, PresenceStatus } from '../lib/sharkfin-presence';

// A mention can be bold, in italics or in a heading: its card is not.
const CSS = `
.flow-profile-card {
  display: flex;
  flex-direction: column;
  gap: var(--void-space-2);
  font-size: var(--void-text-sm);
  font-weight: 400;
  font-style: normal;
  letter-spacing: normal;
  line-height: 1.4;
  text-align: start;
  text-decoration: none;
  white-space: normal;
  overflow-wrap: anywhere;
}
.flow-profile-card__head,
.flow-profile-card__status {
  display: flex;
  align-items: center;
  gap: var(--void-space-2);
}
.flow-profile-card__status {
  flex-wrap: wrap;
}
.flow-profile-card__name {
  flex: 1;
  min-inline-size: 0;
  font-size: var(--void-text-md, 1rem);
  font-weight: 600;
}
.flow-profile-card__head > void-badge {
  flex: none;
}
.flow-profile-card__muted,
.flow-profile-card__rows dt {
  color: var(--void-color-text-muted);
}
.flow-profile-card__work-item {
  min-inline-size: 0;
  font-family: var(--void-font-mono);
  font-size: var(--void-text-xs);
}
.flow-profile-card__rows {
  display: grid;
  grid-template-columns: 5rem minmax(0, 1fr);
  gap: var(--void-space-1) var(--void-space-2);
  margin: 0;
  padding-block-start: var(--void-space-2);
  border-block-start: 1px solid var(--void-color-border);
}
.flow-profile-card__rows dd {
  margin: 0;
}
`;

const STATUS: Record<PresenceStatus, string> = { online: 'Online', away: 'Away', offline: 'Offline' };
const AGENT_STATUS: Record<PresenceStatus, string> = { online: 'Working', away: 'Idle', offline: 'Offline' };

/** The mark of what somebody is, as in Chat. */
function TypeBadge(props: { type: string }) {
  const bot = () => props.type === 'service' || props.type === 'bot';
  const agent = () => props.type === 'agent';
  return (
    <void-badge size="sm" variant="outline" color={agent() ? 'info' : bot() ? 'warning' : 'success'}>
      {agent() ? 'Agent' : bot() ? 'bot' : 'user'}
    </void-badge>
  );
}

function Person(props: { profile: PersonProfile }) {
  const p = () => props.profile;
  const details = () =>
    [
      { label: 'Model', value: p().model },
      { label: 'Harness', value: p().harness },
    ].filter((d) => d.value);
  return (
    <>
      <div class="flow-profile-card__head">
        <void-avatar size="sm" initials={initials(p().username)} alt="" aria-hidden="true"></void-avatar>
        <span class="flow-profile-card__name">{p().username}</span>
        <TypeBadge type={p().type} />
      </div>
      <Show when={p().heldHandle}>
        <div class="flow-profile-card__muted">Holds @{p().heldHandle}</div>
      </Show>
      <div class="flow-profile-card__status" data-status={p().status}>
        <void-status-dot status={p().status} aria-hidden="true"></void-status-dot>
        <span>{(p().type === 'agent' ? AGENT_STATUS : STATUS)[p().status]}</span>
        <Show when={p().workItem}>
          <span class="flow-profile-card__work-item">{p().workItem}</span>
        </Show>
      </div>
      <Show when={p().lastSeen}>
        {(seen) => (
          <div class="flow-profile-card__muted">
            Last seen{' '}
            <time datetime={seen().toISOString()} title={formatDateTime(seen().toISOString())}>
              {formatLastSeen(seen())}
            </time>
          </div>
        )}
      </Show>
      <Show when={details().length}>
        <dl class="flow-profile-card__rows">
          <For each={details()}>
            {(d) => (
              <>
                <dt>{d.label}</dt>
                <dd>{d.value}</dd>
              </>
            )}
          </For>
        </dl>
      </Show>
    </>
  );
}

/** `profile` is undefined while it loads. */
export function MentionProfileCard(props: { name: string; profile: MentionProfile | undefined }) {
  adoptStyles(CSS);
  const person = () => (props.profile?.kind === 'person' ? props.profile : undefined);
  const line = () => {
    const p = props.profile;
    switch (p?.kind) {
      case undefined:
        return 'Loading…';
      case 'group':
        return p.members ? `Group, ${p.members} ${p.members === 1 ? 'member' : 'members'}` : 'Group';
      case 'unheld':
        return 'Nobody holds this role right now';
      default:
        return 'No details available';
    }
  };
  return (
    <div class="flow-profile-card" data-profile={props.profile?.kind ?? 'loading'}>
      <Show
        when={person()}
        fallback={
          <>
            <span class="flow-profile-card__name">@{props.name}</span>
            <div class="flow-profile-card__muted">{line()}</div>
          </>
        }
      >
        {(p) => <Person profile={p()} />}
      </Show>
    </div>
  );
}
