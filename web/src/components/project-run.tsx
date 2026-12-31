// SPDX-License-Identifier: Apache-2.0
// A project setup that runs in Flow: its steps, what the person has to do, and
// links to what it made.
import { createEffect, createSignal, For, onCleanup, onSettled, Show } from 'solid-js';
import {
  AudienceScope,
  ProvisioningErrorCode,
  ProvisioningRunState,
  ProvisioningStepState,
  type ProjectProvisioningRun,
  type ProjectProvisioningStep,
  type ProjectStepConfirmation,
  type PublicationPolicy,
} from '@workfort/proto';
import { eventValue, listen } from '../lib/events';
import { followRun } from '../lib/follow-run';
import { ImportAccess } from '../lib/import-access';
import { audienceText, CANCELLING, completionLinks, githubURL, isOpen, runStatus, stepStatus, type CompletionLink } from '../lib/project-setup';
import { failureText, fortPrefix, newKey, ProvisioningFailure, type ProvisioningAPI } from '../stores/provisioning';
import { StatusBadge, TokenField } from './project-setup-parts';

interface Props {
  api: ProvisioningAPI;
  fort?: string;
  runId: string;
  onOpenBoard: (instanceId: string) => void;
}

export function ProjectRun(props: Props) {
  const { api, runId } = props;
  const [run, setRun] = createSignal<ProjectProvisioningRun | undefined>(undefined);
  // Null: no failure. Empty: one that the service didn't explain.
  const [failure, setFailure] = createSignal<string | null>(null);
  const [acting, setActing] = createSignal(false);
  const [askingCancel, setAskingCancel] = createSignal(false);
  const [cancelling, setCancelling] = createSignal(false);

  // One key for each thing the person does: a click after a lost answer repeats it and doesn't do it twice.
  const keys = new Map<string, string>();
  const keyOf = (what: string) => {
    const key = keys.get(what) ?? newKey();
    keys.set(what, key);
    return key;
  };

  const following = followRun(api, props.fort, runId, {
    run: (next) => {
      setRun(next);
      setFailure(null);
    },
    failed: (e) => setFailure(failureText(e)),
  });
  onCleanup(following.stop);

  /** Resolves to whether the call was accepted. */
  async function act(call: () => Promise<ProjectProvisioningRun>): Promise<boolean> {
    if (acting()) return false;
    setActing(true);
    setFailure(null);
    try {
      following.put(await call());
      return true;
    } catch (e) {
      // It may have changed meanwhile, for example on another device.
      await following.refresh();
      setFailure(failureText(e));
      return false;
    } finally {
      setActing(false);
    }
  }

  async function cancel() {
    setAskingCancel(false);
    setCancelling(true);
    await act(() => api.cancelRun(runId, keyOf('cancel')));
    setCancelling(false);
  }

  /** The board that this setup made, once it is done. */
  const boardId = () => {
    const r = run();
    if (r?.state !== ProvisioningRunState.SUCCEEDED) return undefined;
    return r.steps.flatMap((s) => s.resources).find((made) => made.service === 'flow' && made.kind === 'board')?.id;
  };

  function open(link: CompletionLink) {
    if (link.kind === 'board') props.onOpenBoard(link.instanceId);
    else window.dispatchEvent(new CustomEvent('workfort:open-route', { detail: `${fortPrefix(props.fort)}${link.path}` }));
  }

  return (
    <void-section data-run={runId}>
      <void-section-head>
        <h2 tabindex="-1">Progress</h2>
        <Show when={run()}>{(r) => <StatusBadge status={cancelling() ? CANCELLING : runStatus(r().state)} name="run" />}</Show>
      </void-section-head>
      <void-stack>
        <Show when={failure() !== null}>
          <void-banner color="error" role="alert" data-error="run">
            <void-banner-description>{failure() || 'Failed'}</void-banner-description>
          </void-banner>
          <Show when={!run()}>
            <void-actions>
              <void-button variant="outline" onClick={() => void following.refresh()}>Try again</void-button>
            </void-actions>
          </Show>
        </Show>
        <Show when={run()} fallback={<Show when={failure() === null}><void-skeleton shape="text" /></Show>}>
          {(r) => (
            <>
              <strong>{r().displayName}</strong>
              <Show when={r().waitingReason}>
                <void-banner color="warning" role="status">
                  <void-banner-description>{r().waitingReason}</void-banner-description>
                </void-banner>
              </Show>
              <void-rows aria-live="polite">
                <For each={r().steps} keyed={(s) => s.stepId}>
                  {(s) => (
                    <void-row data-step={s().stepId}>
                      <void-row-text>
                        <span>{s().title}</span>
                        <span data-void-type="caption">{s().kind.replaceAll('_', ' ')}</span>
                        <Show when={s().state === ProvisioningStepState.RUNNING && s().progressPercent !== undefined}>
                          <span data-void-type="caption">{s().progressPercent}%</span>
                        </Show>
                        <Show when={s().state !== ProvisioningStepState.SUCCEEDED && s().error?.message}>
                          <span data-void-type="caption">{s().error?.message}</span>
                        </Show>
                        <Show when={s().state === ProvisioningStepState.WAITING_FOR_USER && isOpen(r())}>
                          <Confirmation
                            api={api}
                            run={r()}
                            step={s()}
                            busy={acting()}
                            onConfirm={(c) => act(() => api.confirmStep(runId, s().stepId, c.confirmationId, keyOf(`confirm:${c.confirmationId}`)))}
                          />
                        </Show>
                      </void-row-text>
                      <StatusBadge status={stepStatus(s().state)} name="step" />
                      <Show when={s().state === ProvisioningStepState.FAILED_RETRYABLE && isOpen(r())}>
                        <void-button
                          size="sm"
                          variant="outline"
                          data-action="retry"
                          disabled={acting()}
                          onClick={() => void act(() => api.retryStep(runId, s().stepId, keyOf(`retry:${s().stepId}:${s().revision}`)))}
                        >
                          Retry
                        </void-button>
                      </Show>
                    </void-row>
                  )}
                </For>
                {/* What a cancelled setup left in place, and why. */}
                <For each={r().retained} keyed={(k) => `${k.service}/${k.kind}/${k.id}`}>
                  {(k) => (
                    <void-row data-retained={k().kind}>
                      <void-row-text>
                        <span>{k().name || k().kind}</span>
                        <Show when={k().detail}><span data-void-type="caption">{k().detail}</span></Show>
                      </void-row-text>
                    </void-row>
                  )}
                </For>
              </void-rows>
              <Show when={boardId()} keyed>{(id) => <Publishing api={api} instanceId={id} />}</Show>
              <void-actions>
                <For each={completionLinks(r())} keyed={(l) => l.kind}>
                  {(l) => (
                    <void-button variant="outline" data-open={l().kind} onClick={() => open(l())}>{l().label}</void-button>
                  )}
                </For>
                <Show when={isOpen(r())}>
                  <void-button
                    variant="outline"
                    data-action="cancel"
                    disabled={acting()}
                    onClick={() => setAskingCancel(true)}
                  >
                    Cancel
                  </void-button>
                </Show>
              </void-actions>
              {/* It closes by itself when the setup ends meanwhile. */}
              <void-dialog open={(askingCancel() && isOpen(r())) || undefined} size="sm" ref={listen('void-close', () => setAskingCancel(false))}>
                <void-dialog-title>Cancel project setup?</void-dialog-title>
                <void-dialog-description>Stops remaining steps and removes untouched resources created so far.</void-dialog-description>
                <void-dialog-actions>
                  <void-button variant="ghost" onClick={() => setAskingCancel(false)}>Keep running</void-button>
                  <void-button variant="filled" color="error" disabled={acting()} onClick={() => void cancel()}>Cancel setup</void-button>
                </void-dialog-actions>
              </void-dialog>
            </>
          )}
        </Show>
      </void-stack>
    </void-section>
  );
}

/** Where the new board may open pull requests, and the way to take that back. Nothing when it may not. */
function Publishing(props: { api: ProvisioningAPI; instanceId: string }) {
  const { api, instanceId } = props;
  const aborter = new AbortController();
  const key = newKey();
  const [policy, setPolicy] = createSignal<PublicationPolicy | undefined>(undefined);
  const [failure, setFailure] = createSignal<{ label: string; detail: string } | null>(null);
  const [busy, setBusy] = createSignal(false);
  onCleanup(() => aborter.abort());

  async function work(label: string, call: () => Promise<PublicationPolicy>) {
    if (busy()) return;
    setBusy(true);
    setFailure(null);
    try {
      const next = await call();
      if (!aborter.signal.aborted) setPolicy(next);
    } catch (e) {
      if (!aborter.signal.aborted) setFailure({ label, detail: failureText(e) });
    } finally {
      setBusy(false);
    }
  }
  const load = () => work('Failed', () => api.getPublicationPolicy(instanceId, aborter.signal));
  const revoke = () => work('Could not revoke GitHub grant.', () => api.revokePublication(instanceId, key));
  onSettled(() => void load());

  const target = () => (policy()?.consentRevokedAt ? undefined : policy()?.target);
  return (
    <>
      <Show when={failure()}>
        {(f) => (
          <>
            <void-banner color="error" role="alert" data-error="publishing">
              <void-banner-title>{f().label}</void-banner-title>
              <void-banner-description>{f().detail}</void-banner-description>
            </void-banner>
            <Show when={!policy()}>
              <void-actions>
                <void-button variant="outline" onClick={() => void load()}>Try again</void-button>
              </void-actions>
            </Show>
          </>
        )}
      </Show>
      <Show when={target()}>
        {(t) => (
          <void-rows>
            <void-row data-publishing>
              <void-row-text>
                <span data-void-type="caption">Publish pull requests to GitHub</span>
                <span>{t().upstreamName}</span>
              </void-row-text>
              <void-button size="sm" variant="outline" color="error" data-action="revoke-grant" disabled={busy()} onClick={() => void revoke()}>
                Revoke grant
              </void-button>
            </void-row>
          </void-rows>
        )}
      </Show>
    </>
  );
}

interface ConfirmationProps {
  api: ProvisioningAPI;
  run: ProjectProvisioningRun;
  step: ProjectProvisioningStep;
  busy: boolean;
  onConfirm: (c: ProjectStepConfirmation) => Promise<boolean>;
}

/** A step that waits: shows who would see it now, and takes a yes to exactly that. */
function Confirmation(props: ConfirmationProps) {
  const { api } = props;
  const access = new ImportAccess(api);
  // Written from the effect below, so opt into owned writes.
  const [found, setFound] = createSignal<ProjectStepConfirmation | undefined>(undefined, { ownedWrite: true });
  const [failure, setFailure] = createSignal<string | null>(null, { ownedWrite: true });
  const [asking, setAsking] = createSignal(false, { ownedWrite: true });
  // The import's reference is used up or expired: Combine has to read the repository again.
  const [accessEnded, setAccessEnded] = createSignal(false, { ownedWrite: true });
  const [repository, setRepository] = createSignal('');
  const [token, setToken] = createSignal('');
  let scope = AudienceScope.TEAM;
  let members: string[] = [];
  let asked = 0;
  let disposed = false;
  onCleanup(() => {
    disposed = true;
    access.abandon();
  });

  const renewal = () => {
    const sourceUrl = githubURL(repository());
    return accessEnded() && sourceUrl && token().trim() ? { sourceUrl, teamId: props.run.teamId, token: token().trim() } : null;
  };

  async function refresh(runId: string, stepId: string, renew: ReturnType<typeof renewal>) {
    const id = ++asked;
    setAsking(true);
    setFailure(null);
    setFound(undefined);
    try {
      const replacementImportRef = (await access.ensure(renew))?.importRef;
      const answer = await api.refreshConfirmation(runId, stepId, {
        idempotencyKey: newKey(),
        ...(replacementImportRef ? { proposedInputs: { audience: scope, members, replacementImportRef } } : {}),
      });
      if (id !== asked) return;
      scope = answer.proposedInputs?.audience ?? scope;
      members = answer.proposedInputs?.members ?? members;
      setFound(answer);
    } catch (e) {
      if (id !== asked) return;
      if (e instanceof ProvisioningFailure && e.code === ProvisioningErrorCode.IMPORT_REF_INVALID) setAccessEnded(true);
      setFailure(failureText(e));
    } finally {
      if (disposed) access.abandon();
      if (id === asked) setAsking(false);
    }
  }

  // A new revision: what was shown is no longer what would be accepted.
  createEffect(
    () => ({ runId: props.run.runId, stepId: props.step.stepId, revision: props.step.revision, code: props.step.error?.code }),
    (now, before) => {
      if (before && before.revision === now.revision && before.stepId === now.stepId) return;
      const ended = now.code === ProvisioningErrorCode.IMPORT_REF_INVALID;
      setAccessEnded(ended);
      setFound(undefined);
      if (!ended) void refresh(now.runId, now.stepId, null);
    }
  );

  async function confirm(c: ProjectStepConfirmation) {
    // The setup may use the new reference from here on, also when the answer gets lost.
    access.started();
    if (await props.onConfirm(c)) setToken('');
  }

  return (
    <void-stack gap="tight" data-confirmation={props.step.stepId}>
      <Show when={failure() !== null}>
        <span data-void-type="caption" role="alert">{failure() || 'Failed'}</span>
      </Show>
      <Show when={found()}>
        {(c) => (
          <>
            <span data-audience>{audienceText(c().audience)}</span>
            <For each={c().blockedReasons}>{(b) => <span data-void-type="caption" role="alert">{b.message}</span>}</For>
          </>
        )}
      </Show>
      <Show when={accessEnded()}>
        <void-field label="GitHub repository">
          <void-input name="repository" value={repository()} ref={listen('void-input', (e: Event) => setRepository(eventValue(e)))} />
        </void-field>
        <TokenField token={token()} onToken={setToken} />
      </Show>
      <void-actions>
        <void-button
          size="sm"
          variant="filled"
          data-action="confirm"
          disabled={props.busy || asking() || !found() || found()!.blockedReasons.length > 0}
          onClick={() => void confirm(found()!)}
        >
          Confirm
        </void-button>
        <void-button
          size="sm"
          variant="outline"
          data-action="refresh"
          disabled={props.busy || asking() || (accessEnded() && !renewal())}
          onClick={() => void refresh(props.run.runId, props.step.stepId, renewal())}
        >
          Refresh
        </void-button>
      </void-actions>
    </void-stack>
  );
}
