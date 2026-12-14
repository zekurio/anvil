import { Show } from "solid-js";

import type { Job } from "../../api";
import { formatBytes, formatDateTime, formatRelative } from "../../lib/format";
import { PathCell } from "../../ui";
import { savedPercent } from "./labels";

/** A table cell for a time: "4 min ago", with the exact local time as the tooltip. */
export function TimeCell(props: { iso: string | undefined; now: number }) {
  return (
    <Show when={props.iso} fallback={<span class="av-cell-muted">—</span>}>
      {(iso) => <span title={formatDateTime(iso())}>{formatRelative(iso(), props.now)}</span>}
    </Show>
  );
}

/** Scale both sizes to the larger one. Growth extends beyond the input in warning colour. */
export function SizeCell(props: { input: number; output?: number }) {
  const comparison = () => {
    const output = props.output ?? 0;
    const saved = savedPercent(props.input, output);
    if (saved === undefined) return;
    return {
      output: formatBytes(output),
      saved,
      common: 100 * Math.min(props.input, output) / Math.max(props.input, output),
    };
  };
  return (
    <Show when={props.input > 0} fallback={<span class="av-cell-muted">—</span>}>
      <Show when={comparison()} fallback={formatBytes(props.input)}>
        {(change) => (
          <span class={["av-size", { "av-size-growth": change().saved < 0 }]}>
            <span class="av-size-input">{formatBytes(props.input)}</span>
            <span>→ {change().output}</span>
            <span class="av-size-change">{sizeDelta(change().saved)}</span>
            <span class="av-size-track" aria-hidden="true">
              <span style={{ width: `${change().common}%` }} />
            </span>
          </span>
        )}
      </Show>
    </Show>
  );
}

/** Signed change from the original size, including remuxes that barely change it. */
export function sizeDelta(saved: number): string {
  if (saved === 0) return "0%";
  const magnitude = Math.abs(saved);
  if (magnitude < 0.1) return saved > 0 ? "↓ <0.1%" : "↑ <0.1%";
  return `${saved > 0 ? "−" : "+"}${magnitude.toFixed(magnitude < 1 ? 1 : 0)}%`;
}

/** Keep the error beside its file without adding an empty column to successful jobs. */
export function JobFile(props: { job: Job }) {
  return (
    <>
      <PathCell path={props.job.path} />
      <Show when={props.job.last_error}>
        {(message) => (
          <span class={["av-job-error", props.job.status === "failed" ? "av-cell-error" : "av-cell-muted"]} title={message()}>
            {message().split("\n")[0]}
          </span>
        )}
      </Show>
    </>
  );
}
