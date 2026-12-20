// SPDX-License-Identifier: Apache-2.0
// Schedules bound to a work item (GET /v1/schedules?work_item_id=…), shown on
// the work item detail view with a cancel action per schedule.
import { createSignal, For, Show } from 'solid-js';
import { errorText } from '../lib/errors';
import { formatDateTime } from '../lib/datetime';
import { createResource } from '../lib/resource';
import { isTimedWake, schedulesAPI, scheduleStatus, type Schedule, type ScheduleStatus } from '../stores/schedules';

interface Props {
  itemId: string;
  /** Changes whenever the schedules may have changed (item saves, moves, approvals). */
  version: () => unknown;
  stepName: (stepId: string) => string;
  /** The caller may not change the item, so cannot cancel its schedules. */
  readOnly?: boolean;
}

const STATUS: Record<ScheduleStatus, { label: string; color: 'success' | 'info' | 'default' }> = {
  armed: { label: 'Armed', color: 'success' },
  fired: { label: 'Fired', color: 'info' },
  disabled: { label: 'Disabled', color: 'default' },
};

function Time(props: { iso?: string }) {
  return (
    <time datetime={props.iso} title={props.iso}>
      {formatDateTime(props.iso)}
    </time>
  );
}

function cadence(s: Schedule): string {
  if (s.cron_expr) return `cron ${s.cron_expr} (UTC)`;
  if (s.interval) return `every ${s.interval}`;
  return '';
}

export function ScheduledWakes(props: Props) {
  const [data, { mutate }] = createResource(
    () => ({ id: props.itemId, v: props.version() }),
    (src) => schedulesAPI.listForWorkItem(src.id)
  );
  const [deleting, setDeleting] = createSignal<string | null>(null);
  const [error, setError] = createSignal('');
  const schedules = () => data()?.schedules ?? [];

  async function cancel(s: Schedule) {
    if (deleting()) return;
    setDeleting(s.id);
    setError('');
    try {
      await schedulesAPI.delete(s.id);
      mutate((d) => (d ? { ...d, schedules: d.schedules.filter((x) => x.id !== s.id) } : d));
    } catch (err) {
      setError(errorText(err));
    } finally {
      setDeleting(null);
    }
  }

  return (
    <Show when={schedules().length > 0 || !!data.error || error()}>
      <void-section aria-label="Scheduled wakes" data-testid="scheduled-wakes">
        <void-section-head>
          <h2>Scheduled wakes</h2>
        </void-section-head>
        <Show when={!!data.error}>
          <void-alert color="warning" data-testid="schedules-error">
            <void-alert-description>Could not load scheduled wakes: {errorText(data.error)}</void-alert-description>
          </void-alert>
        </Show>
        <Show when={error()}>
          <void-banner color="error">
            <void-banner-description>{error()}</void-banner-description>
          </void-banner>
        </Show>
        <void-rows>
          <For each={schedules()}>
            {(s) => {
              const status = () => STATUS[scheduleStatus(s)];
              const nextAt = () => s.next_run_at ?? (scheduleStatus(s) === 'armed' ? s.run_at : undefined);
              return (
                <void-row data-schedule={s.id}>
                  <void-row-text>
                    <span>
                      {s.name || s.id}
                      <Show when={isTimedWake(s)}>
                        {' '}
                        <void-badge size="sm" variant="outline" color="notice" data-cue="timed-wake" title="Managed by the step's timed_wake">
                          timed wake
                        </void-badge>
                      </Show>
                      {' '}
                      <void-badge size="sm" color={status().color} variant={scheduleStatus(s) === 'disabled' ? 'outline' : undefined} data-testid="schedule-status">
                        {status().label}
                      </void-badge>
                      <Show when={s.only_in_step_id}>
                        {' '}
                        <void-badge size="sm" variant="outline" data-cue="only-in-step" title="Cancelled when the item leaves this step">
                          only in {props.stepName(s.only_in_step_id!)}
                        </void-badge>
                      </Show>
                    </span>
                    <span data-void-type="caption">
                      <Show when={nextAt()}>
                        <span data-testid="schedule-next">
                          Next <Time iso={nextAt()} />
                        </span>
                      </Show>
                      <Show when={cadence(s)}>
                        <span>{` · ${cadence(s)}`}</span>
                      </Show>
                      <Show when={s.last_fired_at}>
                        <span data-testid="schedule-fired">
                          {' · '}Fired <Time iso={s.last_fired_at} />
                        </span>
                      </Show>
                      <span data-testid="schedule-target">
                        {' → '}{s.agent_id || s.target || 'no target'}
                      </span>
                    </span>
                  </void-row-text>
                  <Show when={!props.readOnly}>
                    <void-button
                      size="sm"
                      variant="outline"
                      color="error"
                      data-action="cancel-schedule"
                      disabled={deleting() !== null}
                      onClick={() => void cancel(s)}
                    >
                      {deleting() === s.id ? 'Cancelling…' : 'Cancel'}
                    </void-button>
                  </Show>
                </void-row>
              );
            }}
          </For>
        </void-rows>
      </void-section>
    </Show>
  );
}
