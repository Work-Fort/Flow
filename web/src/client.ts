// SPDX-License-Identifier: Apache-2.0
// Auth is handled by Scope's reverse proxy via session cookie — no explicit Bearer header needed.

let apiBase = '';

export function setAPIBase(base: string): void {
  apiBase = base ? base.replace(/\/+$/, '') : '';
}

export function getAPIBase(): string {
  return apiBase;
}

async function request<T>(method: string, path: string, body?: unknown): Promise<T> {
  // FormData goes as multipart (the browser writes the boundary header).
  const form = typeof FormData !== 'undefined' && body instanceof FormData;
  const headers: Record<string, string> = form ? {} : { 'Content-Type': 'application/json' };
  const res = await fetch(apiBase + path, {
    method,
    headers,
    credentials: 'same-origin',
    body: body === undefined ? undefined : form ? (body as FormData) : JSON.stringify(body),
  });
  if (!res.ok) {
    const text = await res.text().catch(() => '');
    throw new FlowAPIError(res.status, text || res.statusText);
  }
  if (res.status === 204) return undefined as T;
  return (await res.json()) as T;
}

export class FlowAPIError extends Error {
  constructor(public status: number, message: string) { super(message); }
}

export const flowAPI = {
  get: <T>(path: string) => request<T>('GET', path),
  post: <T>(path: string, body?: unknown) => request<T>('POST', path, body),
  put: <T>(path: string, body?: unknown) => request<T>('PUT', path, body),
  patch: <T>(path: string, body?: unknown) => request<T>('PATCH', path, body),
  delete: <T>(path: string) => request<T>('DELETE', path),
};
