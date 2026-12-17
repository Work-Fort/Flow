// SPDX-License-Identifier: Apache-2.0
// Minimal async-fetch primitive with the 1.x `createResource` surface this
// app relies on (`.loading`, `.error`, `mutate`, `refetch`). Solid 2 removed
// `createResource` in favour of async memos + <Loading>/<Errored>; the views
// here render their own skeletons and inline error banners, so a small
// signal-backed helper keeps that behaviour without suspense boundaries.
import { createEffect, createSignal, onCleanup } from 'solid-js';

export interface Resource<T> {
  (): T | undefined;
  /** True while a fetch is in flight. */
  readonly loading: boolean;
  /** The last fetch error, cleared by the next successful fetch. */
  readonly error: unknown;
}

export interface ResourceActions<T> {
  /** Replaces the current value locally. */
  mutate: (next: T | undefined | ((prev: T | undefined) => T | undefined)) => void;
  /** Re-runs the fetcher with the last source value. */
  refetch: () => Promise<T | undefined>;
}

export interface ResourceOptions<T> {
  initialValue?: T;
}

type Source<S> = S | false | null | undefined;

export function createResource<T>(
  fetcher: () => Promise<T>,
  options?: ResourceOptions<T>
): [Resource<T>, ResourceActions<T>];
export function createResource<T, S>(
  source: () => Source<S>,
  fetcher: (src: S) => Promise<T>,
  options?: ResourceOptions<T>
): [Resource<T>, ResourceActions<T>];
export function createResource<T, S>(
  a: (() => Source<S>) | (() => Promise<T>),
  b?: ((src: S) => Promise<T>) | ResourceOptions<T>,
  c?: ResourceOptions<T>
): [Resource<T>, ResourceActions<T>] {
  const hasSource = typeof b === 'function';
  const source = (hasSource ? a : () => true) as () => Source<S>;
  const fetcher = (hasSource ? b : a) as (src: S) => Promise<T>;
  const options = (hasSource ? c : b) as ResourceOptions<T> | undefined;

  // Internal state is written from the source effect, so opt into owned writes.
  const [value, setValue] = createSignal<T | undefined>(options?.initialValue as Exclude<T | undefined, Function>, { ownedWrite: true });
  // Loading until the first source evaluation decides whether to fetch.
  const [loading, setLoading] = createSignal(true, { ownedWrite: true });
  const [error, setError] = createSignal<unknown>(undefined, { ownedWrite: true });

  let current: Source<S> = undefined;
  let seq = 0;

  async function load(src: Source<S>): Promise<T | undefined> {
    const id = ++seq;
    if (src === undefined || src === null || src === false) {
      setLoading(false);
      return undefined;
    }
    setLoading(true);
    try {
      const next = await fetcher(src as S);
      if (id === seq) {
        setValue(() => next);
        setError(undefined);
      }
      return next;
    } catch (err) {
      if (id === seq) setError(() => err);
      return undefined;
    } finally {
      if (id === seq) setLoading(false);
    }
  }

  // Invalidate in-flight fetches on unmount so they cannot write afterwards.
  onCleanup(() => {
    seq++;
  });

  createEffect(source, (src) => {
    current = src;
    void load(src);
  });

  const resource = (() => value()) as Resource<T>;
  Object.defineProperties(resource, {
    loading: { get: () => loading() },
    error: { get: () => error() },
  });

  return [
    resource,
    {
      mutate: (next) => setValue((prev) => (typeof next === 'function' ? (next as (p: T | undefined) => T | undefined)(prev) : next)),
      refetch: () => load(current),
    },
  ];
}
