import { createMemo, For, Show } from "solid-js";

import { Icon, NODE_KINDS, type IconName } from "../../ui";

import "./flow-plan.css";

const ASPECT_ICONS: Record<string, IconName> = {
  Video: NODE_KINDS.video.icon,
  Audio: NODE_KINDS.audio.icon,
  Subtitles: NODE_KINDS.subtitles.icon,
  "Subtitle file": NODE_KINDS.subtitles.icon,
  Container: NODE_KINDS.container.icon,
  Output: NODE_KINDS.output.icon,
  File: "file-video",
  Encode: "triangle-alert",
  "Original language": "circle-alert",
};

interface ParsedPlan {
  aspect: string;
  primary: string;
  secondary: string[];
  monoPrimary: boolean;
  danger: boolean;
}

function parsePlanLine(line: string): ParsedPlan {
  const sep = line.indexOf(": ");
  if (sep <= 0) return { aspect: "", primary: line, secondary: [], monoPrimary: false, danger: false };
  const aspect = line.slice(0, sep);
  const clauses = line
    .slice(sep + 2)
    .split("; ")
    .filter((clause) => clause.length > 0);
  const [primary = "", ...secondary] = clauses;
  return {
    aspect,
    primary,
    secondary,
    // Container opens with its format token (e.g. "mkv"), which reads clearest in mono.
    monoPrimary: aspect === "Container" && !primary.includes(" "),
    danger: aspect === "Encode" && primary.startsWith("a job would fail here:"),
  };
}

/**
 * Renders the daemon's flow plan lines ("Video: ...", "Audio: ...", etc.) as
 * a structured table of aspects with primary actions and secondary modifiers.
 */
export function PlanList(props: { lines: string[]; label?: string }) {
  const items = createMemo(() => props.lines.map(parsePlanLine));
  return (
    <Show when={items().length > 0}>
      <ul class="av-plan" aria-label={props.label ?? "Plan"}>
        <For each={items()} keyed={false}>
          {(item) => (
            <li class={["av-plan-row", { "av-plan-row-plain": !item().aspect, "av-plan-row-danger": item().danger }]}>
              <Show when={item().aspect}>
                <span class="av-plan-aspect">
                  <Icon name={ASPECT_ICONS[item().aspect] ?? "chevron-right"} size={14} />
                  {item().aspect}
                </span>
              </Show>
              <div class="av-plan-detail">
                <div class={["av-plan-primary", { "av-mono": item().monoPrimary }]}>{item().primary}</div>
                <Show when={item().secondary.length > 0}>
                  <ul class="av-plan-clauses">
                    <For each={item().secondary} keyed={false}>
                      {(clause) => <li class="av-plan-clause">{clause()}</li>}
                    </For>
                  </ul>
                </Show>
              </div>
            </li>
          )}
        </For>
      </ul>
    </Show>
  );
}

interface ParsedDecision {
  label: string;
  result?: "true" | "false";
  reason?: string;
}

const DECISION_RE = /^(.*?) → (true|false)(?: \((.*)\))?$/;

function parseDecisionLine(line: string): ParsedDecision {
  const match = DECISION_RE.exec(line);
  if (!match) return { label: line };
  return {
    label: match[1] ?? line,
    result: match[2] === "true" ? "true" : "false",
    reason: match[3] || undefined,
  };
}

/**
 * Renders the condition evaluations along a file's path ("Is DV? → false (not Dolby Vision)")
 * with explicit branch pills and the probed fact behind each branch.
 */
export function DecisionList(props: { lines: string[]; label?: string }) {
  const items = createMemo(() => props.lines.map(parseDecisionLine));
  return (
    <Show when={items().length > 0}>
      <ol class="av-decisions" aria-label={props.label ?? "Decisions"}>
        <For each={items()} keyed={false}>
          {(item) => (
            <li class="av-decision">
              <Icon name={NODE_KINDS.condition.icon} size={14} />
              <div class="av-decision-body">
                <span class="av-decision-label">{item().label}</span>
                <Show when={item().reason}>
                  <span class="av-decision-reason">{item().reason}</span>
                </Show>
              </div>
              <Show when={item().result}>
                {(result) => <span class={["av-decision-result", result() === "true" ? "av-decision-true" : "av-decision-false"]}>{result()}</span>}
              </Show>
            </li>
          )}
        </For>
      </ol>
    </Show>
  );
}
