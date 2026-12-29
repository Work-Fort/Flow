// SPDX-License-Identifier: Apache-2.0
// Follows a project setup on Flow's notification stream. The stream only says
// what changed and frames can be lost, so the run itself is read when the
// stream opens, after a missed event, and again and again while there is none.
import { NotificationKeepaliveSchema, ProjectProvisioningProgressEventSchema, type ProjectProvisioningRun } from '@workfort/proto';
import { getAPIBase } from '../client';
import { fortPrefix, ProvisioningFailure, type ProvisioningAPI } from '../stores/provisioning';
import { applyEvent, isFinal, newerRun } from './project-setup';
import { decodeWire, encodeWire } from './wire';

const RETRY_MS = 3000;
const STREAM = '/v1/notifications/subscribe';

interface StreamHandlers {
  /** The stream opened, or it is still down: read the run. */
  reread: () => void;
  frame: (frame: { type?: unknown }) => void;
}

/** Connects, and connects again, until the returned function is called. */
function openStream(fort: string | undefined, on: StreamHandlers): () => void {
  let socket: WebSocket | undefined;
  let timer: ReturnType<typeof setTimeout> | undefined;
  const scheme = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
  const path = fort ? `${fortPrefix(fort)}/ws/flow` : getAPIBase();
  const connect = () => {
    const ws = new WebSocket(`${scheme}//${window.location.host}${path}${STREAM}`);
    socket = ws;
    ws.onopen = () => on.reread();
    ws.onmessage = (e) => {
      try {
        const frame = JSON.parse(String(e.data));
        if (frame?.type === 'ping') ws.send(JSON.stringify(encodeWire(NotificationKeepaliveSchema, { type: 'pong' })));
        else if (frame) on.frame(frame);
      } catch {
        // A frame that can't be read: the next reading has what it said.
      }
    };
    ws.onclose = () => {
      timer = setTimeout(() => {
        on.reread();
        connect();
      }, RETRY_MS);
    };
  };
  connect();
  return () => {
    clearTimeout(timer);
    if (socket) {
      socket.onclose = null;
      socket.close();
    }
  };
}

export interface Following {
  /** Takes the answer of a call that changed the run. */
  put: (run: ProjectProvisioningRun) => void;
  refresh: () => Promise<void>;
  stop: () => void;
}

export function followRun(
  api: Pick<ProvisioningAPI, 'getRun'>,
  fort: string | undefined,
  runId: string,
  on: { run: (run: ProjectProvisioningRun) => void; failed: (e: unknown) => void }
): Following {
  const aborter = new AbortController();
  let run: ProjectProvisioningRun | undefined;
  let closeStream: (() => void) | undefined;

  const disconnect = () => {
    closeStream?.();
    closeStream = undefined;
  };
  const connect = () => {
    closeStream ??= openStream(fort, {
      reread: () => void refresh(),
      frame: (frame) => {
        if (frame.type !== 'project_provisioning' || !run) return;
        const next = applyEvent(run, decodeWire(ProjectProvisioningProgressEventSchema, frame));
        if (next === 'missed') void refresh();
        else if (next !== run) put(next);
      },
    });
  };
  const stop = () => {
    aborter.abort();
    disconnect();
  };
  const put = (next: ProjectProvisioningRun) => {
    if (aborter.signal.aborted) return;
    run = newerRun(run, next);
    on.run(run);
    if (isFinal(run)) disconnect();
    else connect();
  };
  const refresh = async () => {
    try {
      put(await api.getRun(runId, aborter.signal));
    } catch (e) {
      if (aborter.signal.aborted) return;
      on.failed(e);
      // It is gone, or no longer for this person: asking again and again won't help.
      if (e instanceof ProvisioningFailure && (e.status === 403 || e.status === 404)) disconnect();
      else connect();
    }
  };

  void refresh();
  return { put, refresh, stop };
}
