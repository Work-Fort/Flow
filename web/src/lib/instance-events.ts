// SPDX-License-Identifier: Apache-2.0
// Follows GET /v1/instances/{id}/events. The events only say that something
// happened to an item, and none is repeated: whoever follows reads what it
// shows each time the stream connects, and what an event is about when it comes.
import { InstanceItemEventSchema, type InstanceItemEvent } from '@workfort/proto';
import { getAPIBase } from '../client';
import { decodeWire } from './wire';

const RETRY_MIN_MS = 1000;
const RETRY_MAX_MS = 30_000;
/** A stream that lasted this long was a working one: the next retry is a quick one again. */
const STEADY_MS = 10_000;
/** Flow writes at least every 25 seconds: a stream silent for longer is dead. */
const SILENT_MS = 75_000;

interface Handlers {
  /** The stream connected, also again: changes from here on come as events. */
  connected: () => void;
  event: (event: InstanceItemEvent) => void;
}

/** Takes the text of a server-sent event stream in pieces, and gives the data of each event. */
export function createEventParser(onData: (data: string) => void): (chunk: string) => void {
  let rest = '';
  let data: string[] = [];
  return (chunk) => {
    const lines = (rest + chunk).split('\n');
    rest = lines.pop()!;
    for (const raw of lines) {
      const line = raw.replace(/\r$/, '');
      if (line.startsWith('data:')) data.push(line.slice(5).replace(/^ /, ''));
      else if (line === '' && data.length > 0) {
        onData(data.join('\n'));
        data = [];
      }
    }
  };
}

/** Connects, and connects again, until the returned function is called. */
export function followInstance(instanceId: string, on: Handlers): () => void {
  const url = `${getAPIBase()}/v1/instances/${encodeURIComponent(instanceId)}/events`;
  const stopped = new AbortController();
  let timer: ReturnType<typeof setTimeout> | undefined;
  let delay = RETRY_MIN_MS;

  const parse = () =>
    createEventParser((data) => {
      let event: InstanceItemEvent;
      try {
        event = decodeWire(InstanceItemEventSchema, JSON.parse(data));
      } catch {
        return; // It names no item that could be read again.
      }
      on.event(event);
    });

  /** Reads one stream to its end. False when asking again won't help. */
  async function read(): Promise<boolean> {
    const connection = new AbortController();
    const abort = () => connection.abort();
    stopped.signal.addEventListener('abort', abort);
    let silence = setTimeout(abort, SILENT_MS);
    try {
      const res = await fetch(url, { headers: { Accept: 'text/event-stream' }, credentials: 'same-origin', signal: connection.signal });
      if (!res.ok || !res.body) {
        void res.body?.cancel().catch(() => {});
        return res.status !== 403 && res.status !== 404;
      }
      if (stopped.signal.aborted) return false;
      on.connected();
      const reader = res.body.getReader();
      const decoder = new TextDecoder();
      const feed = parse();
      for (;;) {
        const { done, value } = await reader.read();
        if (done || stopped.signal.aborted) return true;
        clearTimeout(silence);
        silence = setTimeout(abort, SILENT_MS);
        feed(decoder.decode(value, { stream: true }));
      }
    } catch {
      return true; // The connection was lost.
    } finally {
      clearTimeout(silence);
      stopped.signal.removeEventListener('abort', abort);
    }
  }

  async function connect() {
    const since = Date.now();
    const again = await read();
    if (!again || stopped.signal.aborted) return;
    if (Date.now() - since >= STEADY_MS) delay = RETRY_MIN_MS;
    // Spread out, so that not every open page comes back at once after a restart.
    timer = setTimeout(() => void connect(), delay * (0.5 + Math.random() / 2));
    delay = Math.min(delay * 2, RETRY_MAX_MS);
  }

  void connect();
  return () => {
    stopped.abort();
    clearTimeout(timer);
  };
}
