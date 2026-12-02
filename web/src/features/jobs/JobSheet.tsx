import { useLocation } from "@solidjs/router";
import { createEffect, createSignal, Errored, For, Loading, Show } from "solid-js";

import { api, createQuery, keys, POLL_LIST, type FileFacts, type HDRKind, type JobDetail, type StreamFacts } from "../../api";
import { appHref, appPath, useAppNavigate } from "../../lib/base";
import { formatBitrate, formatBytes, formatCount, formatDateTime, formatDuration, formatRelative, formatSizeChange, joinDot } from "../../lib/format";
import { useAppData } from "../../shell/data";
import { Button, confirm, ErrorState, LoadingState, SheetSection, SideSheet } from "../../ui";
import { cancelJobs, requeueFiles, retryJobs } from "./actions";
import { JobAttemptsSection } from "./JobAttempts";
import { JobFlowSection, type NodeCatalog } from "./JobFlow";
import { hasQuality, hasStreams, JobQualitySection, JobStreamsSection } from "./JobStreams";
import { alreadyProcessed, cancelable, channelLayout, processedByJob, publishSentence, retryable, savedLabel, stepLabel, videoResultSentence } from "./labels";
import { Copyable, copyText, JobBadge, StepProgress } from "./parts";

import "../layout/layout.css";
import "./jobs.css";

export interface JobSheetProps {
  jobId: number;
  /** The file name, when the caller knows it: the title while the job loads. */
  title?: string;
  onClose: () => void;
}

const fileName = (path: string) => path.slice(path.lastIndexOf("/") + 1);

/**
 * Everything about one job, in the SideSheet: summary, the probed file, how
 * the flow resolved, what happened to each track, the chosen quality, and
 * every attempt with its events. The Queue page and the Library page share it.
 */
export function JobSheet(props: JobSheetProps) {
  const navigate = useAppNavigate();
  const location = useLocation();
  const [activeId, setActiveId] = createSignal(props.jobId);
  // A sheet opened from the route follows it; the sheet itself can also move
  // to the job a requeue replaced the old one with.
  createEffect(
    () => props.jobId,
    (id) => {
      setActiveId(id);
    },
  );
  const detail = createQuery(
    () => keys.job(activeId()),
    () => api.jobs.get(activeId()),
    { poll: POLL_LIST },
  );
  // Asked for with the job, not after it: the map of the flow needs the node
  // catalog for its node names, and the sheet does not wait for it.
  const catalog = createQuery(
    () => keys.nodeTypes,
    async (): Promise<NodeCatalog> => new Map((await api.nodeTypes()).node_types.map((type) => [type.id, type])),
  );
  const placeholder = () => props.title ?? `Job ${activeId()}`;
  /** A forced requeue deletes the skipped job and makes another: follow it, or leave a job that is gone. */
  const forced = async (library: string, path: string) => {
    try {
      const answer = await api.jobs.list({ library, q: path, limit: 10 });
      const next = answer.jobs.find((candidate) => candidate.path === path);
      if (!next) {
        props.onClose();
        return;
      }
      setActiveId(next.id);
      if (appPath(location.pathname).startsWith("/queue/")) navigate(`/queue/${next.id}`, { replace: true });
    } catch {
      props.onClose();
    }
  };
  return (
    <Errored
      fallback={(error, reset) => (
        <SideSheet title={placeholder()} icon="file-video" size="wide" onClose={props.onClose}>
          <ErrorState title="This job could not be loaded" error={error()} onRetry={reset} />
        </SideSheet>
      )}
    >
      {/* `on`: opening another job shows the loading sheet at once instead of the previous job under a new name. */}
      <Loading
        on={activeId()}
        fallback={
          <SideSheet title={placeholder()} icon="file-video" size="wide" onClose={props.onClose}>
            <LoadingState label="Loading job" />
          </SideSheet>
        }
      >
        <LoadedSheet detail={detail()} catalog={catalog()} onClose={props.onClose} onForced={forced} />
      </Loading>
    </Errored>
  );
}

function LoadedSheet(props: { detail: JobDetail; catalog: NodeCatalog; onClose: () => void; onForced: (library: string, path: string) => Promise<void> }) {
  const { status, libraries } = useAppData();
  const [busy, setBusy] = createSignal<"cancel" | "retry" | "requeue" | null>(null);
  const job = () => props.detail.job;
  const library = () => libraries().find((candidate) => candidate.name === job().library);
  // The status poll is the fresher source; the detail's own figure covers the gap before it lists the job.
  const progress = () => status().running.find((running) => running.job_id === job().id) ?? props.detail.progress;
  const canCancel = () => cancelable(props.detail.status);
  const canRetry = () => retryable(props.detail.status, job().state, job().last_error);
  // A file anvil produced: a requeue makes a forced job, which processes it anyway.
  const canForce = () => props.detail.status === "skipped" && alreadyProcessed(job().last_error) && !!library() && !library()!.disabled;

  const cancel = async () => {
    if (props.detail.status === "running" && !(await confirm({ title: "Cancel this job?", description: "The encode stops and its progress is lost. The source file is not changed.", confirmLabel: "Cancel job", cancelLabel: "Keep running", danger: true }))) return;
    setBusy("cancel");
    await cancelJobs([job().id]);
    setBusy(null);
  };

  const retry = async () => {
    setBusy("retry");
    await retryJobs([job().id]);
    setBusy(null);
  };

  const force = async () => {
    const target = library();
    if (!target) return;
    setBusy("requeue");
    const path = job().path;
    const result = await requeueFiles(target.id, [path]);
    setBusy(null);
    if (result?.changed) await props.onForced(target.name, path);
  };

  return (
    <SideSheet
      title={fileName(job().path)}
      subtitle={`Job ${job().id}`}
      icon="file-video"
      size="wide"
      onClose={props.onClose}
      footer={
        canCancel() || canRetry() || canForce() ? (
          <>
            <Show when={canCancel()}>
              <Button size="sm" variant="danger" icon="square" busy={busy() === "cancel"} disabled={busy() !== null} onClick={cancel}>
                Cancel job
              </Button>
            </Show>
            <span class="av-spacer" />
            <Show when={canRetry()}>
              <Button size="sm" icon="rotate-ccw" busy={busy() === "retry"} disabled={busy() !== null} onClick={retry}>
                Retry job
              </Button>
            </Show>
            <Show when={canForce()}>
              <Button size="sm" icon="play" busy={busy() === "requeue"} disabled={busy() !== null} onClick={force}>
                Process anyway
              </Button>
            </Show>
          </>
        ) : undefined
      }
    >
      <div class="av-jobhead">
        <JobBadge status={props.detail.status} state={job().state} progress={progress()} message={job().last_error} videoResult={job().video_result} />
        <span class="av-muted">in</span>
        <Show when={library()} fallback={<span>{job().library}</span>}>
          {(found) => (
            <a class="av-link" href={appHref(`/libraries/${found().id}`)}>
              {found().name}
            </a>
          )}
        </Show>
      </div>
      <Show when={props.detail.status === "running" ? progress() : undefined}>
        {(live) => (
          <div class="av-jobprogress">
            <div class="av-jobprogress-step">{stepLabel(live().step)}</div>
            <StepProgress progress={live()} label={fileName(job().path)} />
          </div>
        )}
      </Show>
      <SheetSection title="Summary">
        <Summary detail={props.detail} />
      </SheetSection>
      <Show when={props.detail.file}>
        {(file) => (
          <SheetSection title="Source file" collapsible>
            <Facts file={file()} />
          </SheetSection>
        )}
      </Show>
      <Show when={props.detail.flow}>
        {(flow) => (
          <SheetSection title="Flow" collapsible>
            <JobFlowSection flow={flow()} catalog={props.catalog} />
          </SheetSection>
        )}
      </Show>
      <Show when={hasStreams(props.detail)}>
        <SheetSection title="Streams" collapsible>
          <JobStreamsSection detail={props.detail} />
        </SheetSection>
      </Show>
      <Show when={hasQuality(props.detail)}>
        <SheetSection title="Quality" collapsible>
          <JobQualitySection detail={props.detail} />
        </SheetSection>
      </Show>
      <SheetSection title={`Attempts (${formatCount(props.detail.attempts.length)})`} collapsible>
        <Show when={props.detail.attempts.length > 0} fallback={<p class="av-note">{props.detail.status === "queued" ? `The first one starts when a worker is free${job().state === "pending" ? " and the library is not paused" : ""}.` : "No attempts. The job ended before it started."}</p>}>
          <JobAttemptsSection jobId={job().id} attempts={props.detail.attempts} />
        </Show>
      </SheetSection>
    </SideSheet>
  );
}

function Time(props: { iso: string; now: number }) {
  return (
    <>
      <span class="av-mono">{formatDateTime(props.iso)}</span> <span class="av-muted">· {formatRelative(props.iso, props.now)}</span>
    </>
  );
}

function Summary(props: { detail: JobDetail }) {
  const job = () => props.detail.job;
  const now = () => Date.parse(props.detail.server_time);
  // The job records its input size when it finishes; until then the probe knows it.
  const input = () => props.detail.input_size_bytes || (props.detail.file?.size_bytes ?? 0);
  const output = () => props.detail.output_size_bytes;
  const publish = () => props.detail.publish_operation;
  const source = () => props.detail.input_path || job().path;
  // Before a publish the destination is only planned. It is worth showing while the job can still get there.
  const planned = () => (!publish() && props.detail.destination_path && (cancelable(props.detail.status) || props.detail.status === "failed") ? props.detail.destination_path : undefined);
  return (
    <>
      {/* The badge above names the state and the Attempts section counts them; the summary says the rest, each time once. */}
      <dl class="av-dl av-dl-sheet">
        <dt>Created</dt>
        <dd>
          <Time iso={job().created_at} now={now()} />
        </dd>
        <Show when={job().updated_at !== job().completed_at && job().updated_at !== job().created_at}>
          <dt>Updated</dt>
          <dd>
            <Time iso={job().updated_at} now={now()} />
          </dd>
        </Show>
        <Show when={job().completed_at}>
          {(completed) => (
            <>
              <dt>Completed</dt>
              <dd>
                <Time iso={completed()} now={now()} />
              </dd>
            </>
          )}
        </Show>
        <Show when={job().video_result}>
          {(result) => (
            <>
              <dt>Video result</dt>
              <dd>{videoResultSentence(result())}</dd>
            </>
          )}
        </Show>
        <Show when={input() > 0}>
          <dt>Size</dt>
          <dd class="av-mono">{output() > 0 ? joinDot(formatSizeChange(input(), output()), savedLabel(input(), output())) : formatBytes(input())}</dd>
        </Show>
        <dt>Source</dt>
        <dd>
          <Copyable text={source()} label="source path" />
        </dd>
        <Show when={planned()}>
          {(destination) => (
            <>
              <dt>Destination</dt>
              {/* A replace in place plans the source's own path; printing it twice would hide that. */}
              <Show
                when={destination() !== source()}
                fallback={
                  <dd>
                    <span class="av-dl-note">The source, replaced when the job publishes.</span>
                  </dd>
                }
              >
                <dd>
                  <Copyable text={destination()} label="destination path" />
                  <span class="av-dl-note">Planned. Nothing is written there until the job publishes.</span>
                </dd>
              </Show>
            </>
          )}
        </Show>
        <Show when={publish()}>
          {(operation) => (
            <>
              <dt>Destination</dt>
              <dd>
                <Copyable text={props.detail.destination_path || operation().destination_path} label="destination path" />
                <span class="av-dl-note">{publishSentence(operation().kind, operation().mode, operation().stage)}</span>
                <Show when={operation().conflict_description}>
                  <span class="av-dl-note av-danger">{operation().conflict_description}</span>
                </Show>
              </dd>
            </>
          )}
        </Show>
      </dl>
      <Show when={props.detail.status === "skipped" && alreadyProcessed(job().last_error)}>
        <p class="av-note">
          anvil produced this file, so it was not processed again.
          <Show when={processedByJob(job().last_error)}>
            {(id) => (
              <>
                {" "}
                <a class="av-link" href={appHref(`/queue/${id()}`)}>
                  Open job {id()}
                </a>
              </>
            )}
          </Show>
        </p>
      </Show>
      <Show when={job().last_error}>
        <div class="av-sub">
          <h4 class="av-sub-title">{props.detail.status === "failed" ? "Last error" : "Last message"}</h4>
          <pre class={["av-pre", { "av-pre-danger": props.detail.status === "failed" }]}>{job().last_error}</pre>
          <div class="av-row">
            <Button size="sm" icon="copy" onClick={() => copyText(job().last_error, props.detail.status === "failed" ? "error text" : "message")}>
              {props.detail.status === "failed" ? "Copy error text" : "Copy message"}
            </Button>
          </div>
        </div>
      </Show>
    </>
  );
}

const HDR_LABELS: Record<HDRKind, string> = { "": "SDR", hdr10: "HDR10", hlg: "HLG", dolby_vision: "Dolby Vision" };

function Facts(props: { file: FileFacts }) {
  return (
    <>
      <dl class="av-dl av-dl-sheet">
        <dt>Container</dt>
        <dd class="av-mono">{props.file.container || "unknown"}</dd>
        <dt>Video</dt>
        <dd class="av-mono">{props.file.video_codec || "unknown"}</dd>
        <dt>Resolution</dt>
        <dd class="av-mono">{props.file.width > 0 ? `${props.file.width}×${props.file.height}` : "unknown"}</dd>
        <dt>Dynamic range</dt>
        <dd>{HDR_LABELS[props.file.hdr] ?? props.file.hdr}</dd>
        <dt>Bitrate</dt>
        <dd class="av-mono">{props.file.bitrate_kbps > 0 ? formatBitrate(props.file.bitrate_kbps) : "unknown"}</dd>
        <dt>Duration</dt>
        <dd class="av-mono">{props.file.duration_seconds > 0 ? formatDuration(props.file.duration_seconds) : "unknown"}</dd>
      </dl>
      <Tracks title="Audio tracks" tracks={props.file.audio} none="No audio tracks." />
      <Tracks title="Subtitle tracks" tracks={props.file.subtitles} none="No subtitle tracks." />
    </>
  );
}

function Tracks(props: { title: string; tracks: StreamFacts[]; none: string }) {
  return (
    <div class="av-sub">
      <h4 class="av-sub-title">{props.title}</h4>
      <Show when={props.tracks.length > 0} fallback={<p class="av-note">{props.none}</p>}>
        <ul class="av-lines av-lines-mono">
          <For each={props.tracks} keyed={(track) => track.index}>
            {(track) => (
              <li>
                {[track().index, track().codec, channelLayout(track().channels), track().language || "und", track().default && "default", track().forced && "forced"].filter((part) => part !== "" && part !== false).join(" ")}
                <Show when={track().title}>
                  <span class="av-stream-title">{track().title}</span>
                </Show>
              </li>
            )}
          </For>
        </ul>
      </Show>
    </div>
  );
}
