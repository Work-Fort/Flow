// SPDX-License-Identifier: Apache-2.0
import { createSignal } from 'solid-js';
import { flowAPI } from '../client';
import type { PatchProjectBody, Project } from '../stores/projects';
import { listen } from '../lib/events';

interface Props {
  project: Project;
  onUpdated: (p: Project) => void;
}

const RETENTION_OPTIONS = [
  { label: 'Permanent', value: '' },
  { label: '30 days', value: '30' },
  { label: '90 days', value: '90' },
  { label: '180 days', value: '180' },
  { label: '365 days', value: '365' },
];

export function RetentionControls(props: Props) {
  const [saving, setSaving] = createSignal(false);

  function selectVal(e: Event): string {
    return (e as CustomEvent<{ value?: string }>).detail?.value ?? (e.target as HTMLSelectElement).value;
  }

  async function handleChange(e: Event) {
    const val = selectVal(e);
    setSaving(true);
    try {
      const body: PatchProjectBody = val
        ? { retention_days: parseInt(val, 10) }
        : { clear_retention_days: true };
      const updated = await flowAPI.patch<Project>(`/v1/projects/${props.project.id}`, body);
      props.onUpdated(updated);
    } finally {
      setSaving(false);
    }
  }

  const currentValue = () =>
    props.project.retention_days != null ? String(props.project.retention_days) : '';

  return (
    <div style="margin-top: 1rem;">
      <void-banner color="info">
        <void-banner-title>Retention is recorded but not yet enforced</void-banner-title>
        <void-banner-description>
          Events are stored permanently. A future release will add scheduled purging.
        </void-banner-description>
      </void-banner>
      <div style="margin-top: 0.75rem;">
        <void-field label="Audit retention">
          <void-select value={currentValue()} ref={listen('void-change', handleChange)}>
            <select value={currentValue()} disabled={saving()} onChange={handleChange}>
              {RETENTION_OPTIONS.map((o) => <option value={o.value}>{o.label}</option>)}
            </select>
          </void-select>
        </void-field>
      </div>
    </div>
  );
}
