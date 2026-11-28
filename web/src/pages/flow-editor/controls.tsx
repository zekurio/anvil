// One control per FieldType of pkg/flow/catalog.go. The form knows no node
// type: which control a field gets, its bounds, choices, unit and hint all
// come from the catalog.

import type { Component } from "solid-js";
import { createEffect, createSignal, For } from "solid-js";

import type { Field as CatalogField, FieldType, OptionValue } from "../../api";
import { useAppData } from "../../shell/data";
import { Button, Checkbox, FolderPicker, Input, NumberInput, Segmented, Select, Switch, Textarea, TokenInput } from "../../ui";

export interface ControlProps {
  field: CatalogField;
  /** The stored option, or the field's default when the node has none. */
  value: OptionValue;
  /** id of the element a label points at and focus goes to. */
  id: string;
  invalid: boolean;
  /** Whether the field shares its row with another. */
  half: boolean;
  onChange: (value: OptionValue) => void;
}

const text = (value: OptionValue) => (typeof value === "string" ? value : "");
const list = (value: OptionValue) => (Array.isArray(value) ? value : []);

function TextControl(props: ControlProps) {
  return (
    <Input
      id={props.id}
      mono={props.field.mono || props.field.type === "duration"}
      placeholder={props.field.placeholder}
      suffix={props.field.suffix}
      invalid={props.invalid}
      autocomplete="off"
      spellcheck={false}
      value={text(props.value)}
      onInput={(event) => props.onChange(event.currentTarget.value)}
    />
  );
}

/** An absolute folder on the daemon's machine: typed, or chosen through GET /fs. */
function PathControl(props: ControlProps) {
  const [browsing, setBrowsing] = createSignal(false);
  return (
    <div class="av-row av-row-nowrap">
      <Input id={props.id} mono placeholder={props.field.placeholder} invalid={props.invalid} autocomplete="off" spellcheck={false} value={text(props.value)} onInput={(event) => props.onChange(event.currentTarget.value)} />
      <Button icon="folder" onClick={() => setBrowsing(true)}>
        Browse
      </Button>
      <FolderPicker
        open={browsing()}
        onClose={() => setBrowsing(false)}
        initialPath={text(props.value) || undefined}
        onPick={(path) => {
          props.onChange(path);
          setBrowsing(false);
        }}
      />
    </div>
  );
}

function NumberControl(props: ControlProps) {
  // An emptied field is stored as null, which the daemon answers with what a valid value is.
  return (
    <NumberInput
      id={props.id}
      value={typeof props.value === "number" ? props.value : null}
      min={props.field.min}
      max={props.field.max}
      integer={props.field.type === "int"}
      suffix={props.field.suffix}
      placeholder={props.field.placeholder}
      invalid={props.invalid}
      onChange={(value) => props.onChange(value)}
      onCommit={(value) => props.onChange(value)}
    />
  );
}

function BoolControl(props: ControlProps) {
  return <Switch id={props.id} label={props.field.label} checked={props.value === true} onChange={(next) => props.onChange(next)} />;
}

/** Roughly the px a segmented control needs: 13px medium text, 8px padding either side of each label. */
function segmentedWidth(labels: string[]): number {
  return labels.reduce((width, label) => width + label.length * 7.5 + 18, 6);
}

function EnumControl(props: ControlProps) {
  const choices = () => props.field.choices ?? [];
  // The sheet is 400px wide: 368px for a field on its own row, 178px for one of a pair.
  const segmented = () => props.field.segmented && segmentedWidth(choices().map((choice) => choice.label)) <= (props.half ? 178 : 368);
  return (
    <>
      {segmented() ? (
        <Segmented id={props.id} label={props.field.label} options={choices()} value={text(props.value)} onChange={(value) => props.onChange(value)} />
      ) : (
        <Select id={props.id} class={{ "av-mono": props.field.mono }} options={choices()} value={text(props.value)} invalid={props.invalid} onChange={(event) => props.onChange(event.currentTarget.value)} />
      )}
    </>
  );
}

function EnumListControl(props: ControlProps) {
  const chosen = () => list(props.value);
  // Stored in catalog order whatever order the boxes were ticked in, as the daemon reads the list.
  const toggle = (value: string) => props.onChange((props.field.choices ?? []).map((choice) => choice.value).filter((candidate) => (candidate === value ? !chosen().includes(value) : chosen().includes(candidate))));
  return (
    <div id={props.id} class={["fe-checks", { "fe-checks-invalid": props.invalid }]} role="group" aria-label={props.field.label}>
      <For each={props.field.choices ?? []} keyed={(choice) => choice.value}>
        {(choice) => (
          <label class="fe-check">
            <Checkbox checked={chosen().includes(choice().value)} onChange={() => toggle(choice().value)} />
            <span class="fe-check-label">{choice().label}</span>
            {/* The id the daemon and ffprobe use, when the label is a friendlier name for it. */}
            {props.field.mono && choice().label.toLowerCase() !== choice().value ? <span class="fe-check-id">{choice().value}</span> : null}
          </label>
        )}
      </For>
    </div>
  );
}

/** Lines of "option value" to the flat list the daemon stores. A line without a value adds the option alone, which the check reports. */
const parsePairs = (text: string): string[] =>
  text.split("\n").flatMap((line) => {
    const trimmed = line.trim();
    if (trimmed === "") return [];
    const at = trimmed.search(/\s/);
    return at < 0 ? [trimmed] : [trimmed.slice(0, at), trimmed.slice(at).trim()];
  });

const formatPairs = (entries: string[]): string => {
  const lines: string[] = [];
  for (let index = 0; index < entries.length; index += 2) lines.push(entries.slice(index, index + 2).join(" "));
  return lines.join("\n");
};

const sameList = (a: string[], b: string[]) => a.length === b.length && a.every((entry, index) => entry === b[index]);

/** Field.pairs: ffmpeg arguments, one option and its value per line. */
function PairsControl(props: ControlProps) {
  // The text as typed, so a trailing space or an empty line survives until the next keystroke.
  const [text, setText] = createSignal(formatPairs(list(props.value)));
  // An outside change (undo, reset) rewrites the text; the echo of typing does not.
  createEffect(
    () => list(props.value),
    (value) => {
      if (!sameList(value, parsePairs(text()))) setText(formatPairs(value));
    },
  );
  return (
    <Textarea
      id={props.id}
      mono
      rows={Math.max(3, Math.ceil(list(props.value).length / 2) + 1)}
      placeholder={props.field.placeholder ? `${props.field.placeholder} …` : undefined}
      invalid={props.invalid}
      autocomplete="off"
      spellcheck={false}
      value={text()}
      onInput={(event) => {
        const next = event.currentTarget.value;
        setText(next);
        const parsed = parsePairs(next);
        if (!sameList(parsed, list(props.value))) props.onChange(parsed);
      }}
    />
  );
}

function StringListControl(props: ControlProps) {
  if (props.field.pairs) return <PairsControl {...props} />;
  // Field.tokens: simple tokens end at a comma and form a set. Anything else is free-form (an ffmpeg argument may hold a comma) and is kept as typed.
  return (
    <TokenInput
      id={props.id}
      mono={props.field.mono}
      placeholder={props.field.placeholder}
      invalid={props.invalid}
      separators={props.field.tokens ? [","] : []}
      repeats={!props.field.tokens}
      value={list(props.value)}
      onChange={(next) => props.onChange(next)}
    />
  );
}

/** A set of library names: one box per stored library, and one for each name the node keeps that no library has any more. */
function LibraryListControl(props: ControlProps) {
  const { libraries } = useAppData();
  const chosen = () => list(props.value);
  const names = () => [...new Set([...libraries().map((library) => library.name), ...chosen()])].sort();
  const exists = (name: string) => libraries().some((library) => library.name === name);
  // Stored sorted, as the daemon decodes the set.
  const toggle = (name: string) => props.onChange(chosen().includes(name) ? chosen().filter((other) => other !== name) : [...chosen(), name].sort());
  return (
    <div id={props.id} class={["fe-checks", { "fe-checks-invalid": props.invalid }]} role="group" aria-label={props.field.label}>
      <For each={names()} fallback={<span class="fe-check-id">No libraries yet.</span>}>
        {(name) => (
          <label class="fe-check">
            <Checkbox checked={chosen().includes(name)} onChange={() => toggle(name)} />
            <span class="fe-check-label">{name}</span>
            {exists(name) ? null : <span class="fe-check-id">missing</span>}
          </label>
        )}
      </For>
    </div>
  );
}

export const CONTROLS: Record<FieldType, Component<ControlProps>> = {
  string: TextControl,
  int: NumberControl,
  float: NumberControl,
  bool: BoolControl,
  enum: EnumControl,
  enum_list: EnumListControl,
  string_list: StringListControl,
  // A Go duration is typed as text; the form checks its shape and the daemon its range.
  duration: TextControl,
  // The daemon stores the path cleaned; a save checks it against library folders, temp_dir and media_roots.
  path: PathControl,
  library_list: LibraryListControl,
};
