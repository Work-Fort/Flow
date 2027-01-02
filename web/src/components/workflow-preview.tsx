// SPDX-License-Identifier: Apache-2.0
/**
 * The example screens of a workflow. Everything here is a picture made of text:
 * there is no control, link, image or form in it, and it loads nothing. The
 * same drawing as in Armory and in the App Store (Scope).
 */
import { For, Show, createSignal, untrack, type Component } from 'solid-js';
import type { JSX } from '@solidjs/web';
import { adoptStyles } from '../lib/adopt-styles';
import type { WorkflowBundle, WorkflowContentBlock, WorkflowPreviewExample, WorkflowPreviewField, WorkflowPreviewScreen } from '@workfort/proto';

const CSS = `
.flow-preview__thumbs {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: var(--void-space-4);
  margin-block-start: var(--void-space-5);
}
.flow-preview__thumb {
  display: grid;
  gap: var(--void-space-3);
  align-content: start;
  padding: 0;
  border: 0;
  background: none;
  color: var(--void-color-text-secondary);
  font: inherit;
  text-align: start;
  cursor: pointer;
}
.flow-preview__thumb:hover,
.flow-preview__thumb[aria-pressed='true'] {
  color: var(--void-color-text);
}
.flow-preview__thumb:focus-visible {
  outline: none;
}
.flow-preview__thumb:focus-visible .flow-preview__picture {
  outline: var(--void-focus-ring-width) solid var(--void-focus-ring-color);
  outline-offset: var(--void-focus-ring-offset);
}
.flow-preview__name {
  overflow-wrap: anywhere;
}
.flow-preview__frame,
.flow-preview__picture {
  display: block;
  container-type: inline-size;
  overflow: hidden;
  border: 1px solid var(--void-color-border-strong);
  border-radius: var(--void-radius-lg);
  background: var(--void-color-bg);
  color: var(--void-color-text);
}
.flow-preview__picture {
  aspect-ratio: 16 / 10;
}
.flow-preview__thumb[aria-pressed='true'] .flow-preview__picture {
  border-color: var(--void-color-accent);
  box-shadow: 0 0 0 1px var(--void-color-accent);
}
/* All sizes in a screen are in em, which follows its width: the small ones and a phone's show the same picture. */
.flow-screen {
  display: grid;
  align-content: start;
  gap: 1.4em;
  padding: 1.6em 1.9em;
  font-size: 1.45cqw;
  line-height: 1.45;
  cursor: default;
  overflow-wrap: anywhere;
}
.flow-preview__frame .flow-screen {
  min-height: 50cqw;
}
.flow-screen__head,
.flow-screen__row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 1em;
}
.flow-screen__bar {
  padding-block-end: 1.2em;
  border-block-end: 1px solid var(--void-color-border);
}
.flow-screen__title {
  font-size: 1.5em;
  font-weight: var(--void-weight-semibold);
  line-height: 1.25;
}
.flow-screen__muted {
  color: var(--void-color-text-secondary);
}
.flow-screen__text {
  white-space: pre-wrap;
}
.flow-screen__row {
  padding-block: 1em;
  border-block-end: 1px solid var(--void-color-border);
}
.flow-screen__stack,
.flow-screen__card,
.flow-screen__column,
.flow-screen__parts {
  display: grid;
  align-content: start;
  gap: 0.5em;
  min-width: 0;
}
.flow-screen__state {
  flex: none;
  padding: 0.15em 0.7em;
  border: 1px solid var(--void-color-border-strong);
  border-radius: 99em;
}
.flow-screen__chips {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 0.5em 0.9em;
}
.flow-screen__chip {
  padding: 0.05em 0.6em;
  border-radius: 99em;
  background: var(--void-color-bg-active);
}
.flow-screen__chip--tag {
  background: var(--void-color-success-subtle);
  color: var(--void-color-success);
}
.flow-screen__chip--strong {
  background: var(--void-color-warning-subtle);
  color: var(--void-color-warning);
}
.flow-screen__board {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(11em, 1fr));
  gap: 1em;
}
.flow-screen__column {
  gap: 0.8em;
  padding: 0.9em;
  border-radius: 0.6em;
  background: var(--void-color-bg-aside);
}
.flow-screen__card {
  padding: 0.9em;
  border: 1px solid var(--void-color-border);
  border-radius: 0.6em;
  background: var(--void-color-bg);
}
.flow-screen__parts {
  gap: 1.3em;
}
.flow-screen__parts--form {
  max-width: 44em;
}
.flow-screen__facts {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(12em, 1fr));
  gap: 1em;
}
.flow-screen__field {
  min-height: 2.65em;
  padding: 0.6em 0.9em;
  border: 1px solid var(--void-color-border-strong);
  border-radius: 0.5em;
}
.flow-screen__check {
  display: flex;
  align-items: center;
  gap: 0.7em;
}
.flow-screen__tick {
  flex: none;
  width: 1em;
  height: 1em;
  border: 1px solid var(--void-color-border-strong);
  border-radius: 0.25em;
}
.flow-screen__progress {
  display: block;
  height: 0.7em;
  overflow: hidden;
  border-radius: 99em;
  background: var(--void-color-bg-active);
}
.flow-screen__progress > span {
  display: block;
  height: 100%;
  background: var(--void-color-success);
}
@media (max-width: 47.99rem) {
  .flow-preview__thumbs {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
}
`;

function valueText({ value }: WorkflowPreviewField): string {
  switch (value.case) {
    case 'textList':
      return value.value.items.join(', ');
    case 'boolean':
      return value.value ? 'Yes' : 'No';
    case undefined:
      return '';
    default:
      return value.value;
  }
}

const fieldOf = (item: WorkflowPreviewExample, key: string) => item.fields.find((field) => field.key === key);
const labelOf = (bundle: WorkflowBundle, key: string) => bundle.uiConfig?.fieldHints.find((hint) => hint.key === key)?.label || key;
const stepOf = (bundle: WorkflowBundle, key: string) => bundle.steps.find((step) => step.key === key)?.name ?? key;

interface ItemProps {
  bundle: WorkflowBundle;
  item: WorkflowPreviewExample;
}

const Chips: Component<{ item: WorkflowPreviewExample; children?: JSX.Element }> = (props) => (
  <span class="flow-screen__chips">
    <Show when={props.item.priority}>
      <span class={['flow-screen__chip', { 'flow-screen__chip--strong': ['high', 'critical'].includes(props.item.priority) }]}>{props.item.priority}</span>
    </Show>
    <For each={props.item.tags}>{(tag) => <span class="flow-screen__chip flow-screen__chip--tag">{tag}</span>}</For>
    {props.children}
  </span>
);

/** An item in a list or on a board, with the details that its cards show. */
const Summary: Component<ItemProps> = (props) => {
  const details = () => {
    const shown = (props.bundle.uiConfig?.cardFields ?? []).filter((key) => key !== 'priority');
    return props.item.fields.filter(({ key, value }) => value.case !== 'textList' && (!shown.length || shown.includes(key))).slice(0, 3);
  };
  return (
    <>
      <strong>{props.item.title}</strong>
      <Chips item={props.item}>
        <For each={details()}>{(field) => <span class="flow-screen__muted">{labelOf(props.bundle, field.key)}: {valueText(field)}</span>}</For>
      </Chips>
    </>
  );
};

const Pair: Component<{ label: string; value: string }> = (props) => (
  <div class="flow-screen__stack">
    <span class="flow-screen__muted">{props.label}</span>
    <span class="flow-screen__text">{props.value}</span>
  </div>
);

const Entry: Component<{ label: string; value: string }> = (props) => (
  <div class="flow-screen__stack">
    <span class="flow-screen__muted">{props.label}</span>
    <span class="flow-screen__field flow-screen__text">{props.value}</span>
  </div>
);

const Block: Component<ItemProps & { block: WorkflowContentBlock }> = (props) => {
  // A bundle never changes while it is shown.
  const { bundle, item, block } = untrack(() => ({ bundle: props.bundle, item: props.item, block: props.block }));
  const field = fieldOf(item, block.field);
  const value = field ? valueText(field) : '';
  const titled = (content: JSX.Element) => (
    <div class="flow-screen__stack">
      <Show when={block.label || block.field}><strong>{block.label || labelOf(bundle, block.field)}</strong></Show>
      {content}
    </div>
  );
  switch (block.type) {
    case 'facts':
      return (
        <div class="flow-screen__facts">
          <For each={block.fields.flatMap((name) => fieldOf(item, name) ?? [])}>{(found) => <Pair label={labelOf(bundle, found.key)} value={valueText(found)} />}</For>
        </div>
      );
    case 'text':
      return block.text || value ? titled(<span class="flow-screen__text">{block.text || value}</span>) : null;
    case 'checklist':
      return field?.value.case === 'textList'
        ? titled(<For each={field.value.value.items}>{(entry) => <span class="flow-screen__check"><span class="flow-screen__tick" />{entry}</span>}</For>)
        : null;
    case 'progress': {
      const percent = Math.min(100, Math.max(0, Number(value) || 0));
      return value
        ? titled(<><span class="flow-screen__progress"><span style={{ width: `${percent}%` }} /></span><span class="flow-screen__muted">{value}%</span></>)
        : null;
    }
    case 'links':
      return titled(<For each={block.links}>{(link) => <span>{link.label} <span class="flow-screen__muted">{URL.canParse(link.url) ? new URL(link.url).host : ''}</span></span>}</For>);
    case 'response':
      return titled(<span class="flow-screen__field flow-screen__text">{value}</span>);
    default:
      return null;
  }
};

const List: Component<{ bundle: WorkflowBundle; items: WorkflowPreviewExample[] }> = (props) => (
  <div>
    <For each={props.items}>
      {(item) => (
        <div class="flow-screen__row">
          <div class="flow-screen__stack"><Summary bundle={props.bundle} item={item} /></div>
          <span class="flow-screen__state">{stepOf(props.bundle, item.step)}</span>
        </div>
      )}
    </For>
  </div>
);

const Board: Component<{ bundle: WorkflowBundle; items: WorkflowPreviewExample[] }> = (props) => (
  <div class="flow-screen__board">
    <For each={props.bundle.steps}>
      {(step) => {
        const here = () => props.items.filter((item) => item.step === step.key);
        return (
          <div class="flow-screen__column">
            <span class="flow-screen__head"><span>{step.name}</span><span class="flow-screen__muted">{here().length}</span></span>
            <For each={here()}>{(item) => <div class="flow-screen__card"><Summary bundle={props.bundle} item={item} /></div>}</For>
          </div>
        );
      }}
    </For>
  </div>
);

const Item: Component<ItemProps> = (props) => {
  const blocks = () => props.bundle.uiConfig?.contentBlocks ?? [];
  const others = () => {
    const placed = new Set(blocks().flatMap(({ field, fields }) => [field, ...fields]));
    return props.item.fields.filter(({ key }) => !placed.has(key));
  };
  return (
    <div class="flow-screen__parts">
      <span class="flow-screen__title">{props.item.title}</span>
      <span class="flow-screen__chips"><span class="flow-screen__state">{stepOf(props.bundle, props.item.step)}</span><Chips item={props.item} /></span>
      <Show when={props.item.description}><span class="flow-screen__text">{props.item.description}</span></Show>
      <Show when={others().length > 0}>
        <div class="flow-screen__facts">
          <For each={others()}>{(field) => <Pair label={labelOf(props.bundle, field.key)} value={valueText(field)} />}</For>
        </div>
      </Show>
      <For each={blocks()}>{(block) => <Block bundle={props.bundle} item={props.item} block={block} />}</For>
    </div>
  );
};

const Form: Component<ItemProps> = (props) => (
  <div class="flow-screen__parts flow-screen__parts--form">
    <Entry label="Title" value={props.item.title} />
    <Show when={props.item.description}><Entry label="Description" value={props.item.description} /></Show>
    <For each={props.bundle.uiConfig?.fieldHints ?? []}>
      {({ key, label }) => {
        const value = () => { const field = fieldOf(props.item, key); return field ? valueText(field) : ''; };
        return <Entry label={label || key} value={value()} />;
      }}
    </For>
  </div>
);

/** One screen, as large as its place. Nothing in it can be used, also not with a keyboard. */
const Screen: Component<{ bundle: WorkflowBundle; screen: WorkflowPreviewScreen }> = (props) => (
  <span class="flow-screen" inert>
    <span class="flow-screen__head flow-screen__bar">
      <span class="flow-screen__title">{props.bundle.name}</span>
      <span class="flow-screen__muted">{props.screen.name}</span>
    </span>
    <Show when={props.screen.kind === 'list'}><List bundle={props.bundle} items={props.screen.items} /></Show>
    <Show when={props.screen.kind === 'board'}><Board bundle={props.bundle} items={props.screen.items} /></Show>
    <Show when={props.screen.kind === 'item' && props.screen.items[0]}>{(item) => <Item bundle={props.bundle} item={item()} />}</Show>
    <Show when={props.screen.kind === 'form' && props.screen.items[0]}>{(item) => <Form bundle={props.bundle} item={item()} />}</Show>
  </span>
);

/** The chosen screen, and below it all of them to choose from. */
export const WorkflowPreview: Component<{ bundle: WorkflowBundle }> = (props) => {
  adoptStyles(CSS);
  const [selected, setSelected] = createSignal(0);
  const screens = () => props.bundle.previewScreens;
  return (
    <Show when={screens()[selected()] ?? screens()[0]}>
      {(screen) => (
        <div data-workflow-preview>
          <div class="flow-preview__frame" role="img" aria-label={screen().name} data-screen={screen().name}>
            <Screen bundle={props.bundle} screen={screen()} />
          </div>
          <Show when={screens().length > 1}>
            <div class="flow-preview__thumbs">
              <For each={screens()}>
                {(item, i) => (
                  <button type="button" class="flow-preview__thumb" aria-pressed={screen() === item ? 'true' : 'false'} onClick={() => setSelected(i())}>
                    <span class="flow-preview__picture" aria-hidden="true"><Screen bundle={props.bundle} screen={item} /></span>
                    <span class="flow-preview__name">{item.name}</span>
                  </button>
                )}
              </For>
            </div>
          </Show>
        </div>
      )}
    </Show>
  );
};
