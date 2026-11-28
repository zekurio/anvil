import { createEffect, createSignal, Errored, Loading, Show } from "solid-js";

import { api, createQuery, keys, POLL_STATUS, type LogTail } from "../../api";
import { formatBytes, joinDot } from "../../lib/format";
import { Button, Dialog, ErrorState, LoadingState, Tabs } from "../../ui";
import { stepLabel } from "./labels";

/** Which log to open: a step of an attempt, and one of its runs or, without `run`, the latest. */
export interface StepLogTarget {
  jobId: number;
  attempt: number;
  step: string;
  run?: number;
  /** The step is still running: the log grows, and the latest run changes. */
  live: boolean;
}

type Stream = "stderr" | "stdout";

/** What ffmpeg wrote during one step, one run at a time. The log of a running step follows it. */
export function StepLogDialog(props: { target: StepLogTarget | null; onClose: () => void }) {
  return (
    <Show when={props.target} keyed>
      {(target) => <Viewer target={target} onClose={props.onClose} />}
    </Show>
  );
}

function Viewer(props: { target: StepLogTarget; onClose: () => void }) {
  const target = props.target;
  /** 0 follows the latest run. */
  const [run, setRun] = createSignal(target.run ?? 0);
  const [stream, setStream] = createSignal<Stream>("stderr");
  const log = createQuery(
    () => keys.jobLog(target.jobId, target.attempt, target.step, run()),
    () => api.jobs.log(target.jobId, target.attempt, target.step, run() || undefined),
    { poll: target.live ? POLL_STATUS : undefined, deferred: true },
  );
  return (
    <Dialog open size="xl" title={`${stepLabel(target.step)} output`} onClose={props.onClose}>
      <Errored fallback={(error, reset) => <ErrorState title="The log could not be loaded" error={error()} onRetry={reset} />}>
        <Loading fallback={<LoadingState label="Loading log" />}>
          <Show when={log().runs > 0} fallback={<p class="av-note">{target.live ? "This step has not started a command yet." : "This step wrote no log, or its log was cleaned up."}</p>}>
            <div class="av-log-bar">
              <Tabs
                label="Stream"
                value={stream()}
                onChange={(id) => setStream(id as Stream)}
                tabs={[
                  { id: "stderr", label: "Log", count: formatBytes(log().stderr.size_bytes) },
                  { id: "stdout", label: "Output", count: formatBytes(log().stdout.size_bytes) },
                ]}
              />
              <div class="av-log-runs">
                <span class="av-log-run">{joinDot(`Command ${log().run} of ${log().runs}`, target.live && run() === 0 && "following")}</span>
                <Button size="sm" variant="ghost" icon="chevron-left" label="Previous command" disabled={log().run <= 1} onClick={() => setRun(log().run - 1)} />
                <Button size="sm" variant="ghost" icon="chevron-right" label="Next command" disabled={log().run >= log().runs} onClick={() => setRun(log().run + 1)} />
                <Show when={target.live && run() !== 0}>
                  <Button size="sm" onClick={() => setRun(0)}>
                    Follow latest
                  </Button>
                </Show>
              </div>
            </div>
            <Tail tail={log()[stream()]} />
          </Show>
        </Loading>
      </Errored>
    </Dialog>
  );
}

/** The end of one stream. It stays at the bottom while new lines arrive, unless the reader scrolled up. */
function Tail(props: { tail: LogTail }) {
  let box: HTMLPreElement | undefined;
  let pinned = true;
  // ffmpeg redraws its status line with a carriage return; each redraw is a line here.
  const text = () => props.tail.text.replace(/\r\n?/g, "\n");
  createEffect(text, () => {
    if (box && pinned) box.scrollTop = box.scrollHeight;
  });
  return (
    <>
      <Show when={props.tail.truncated}>
        <p class="av-note">Only the end of this file is shown.</p>
      </Show>
      <Show when={text()} fallback={<p class="av-note">Nothing was written here.</p>}>
        <pre
          class="av-pre av-log"
          ref={(el) => (box = el)}
          tabindex="0"
          onScroll={(event) => {
            const el = event.currentTarget;
            pinned = el.scrollHeight - el.scrollTop - el.clientHeight < 24;
          }}
        >
          {text()}
        </pre>
      </Show>
    </>
  );
}
