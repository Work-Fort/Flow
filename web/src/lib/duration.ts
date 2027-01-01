// SPDX-License-Identifier: Apache-2.0

const UNITS: [number, string][] = [[3600, 'hour'], [60, 'minute'], [1, 'second']];

/** Seconds in words, such as "1 hour 30 minutes". */
export function formatDuration(seconds: number): string {
  let rest = seconds;
  return UNITS.flatMap(([size, name]) => {
    const n = Math.floor(rest / size);
    rest %= size;
    return n ? [`${n} ${name}${n === 1 ? '' : 's'}`] : [];
  }).join(' ');
}
