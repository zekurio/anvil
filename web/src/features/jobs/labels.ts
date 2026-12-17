// The words the UI uses for what the daemon reports in identifiers: pipeline
// steps, job states, stream-selection reasons, and the reasons an action left
// a job alone. Anything not listed here is shown as the daemon wrote it.

import type { FileStatus, JobActionSkip, JobState, PipelineContextDetail, Progress, SkipReason, StreamDecision, StreamSelectionDecision, SubtitleFileDecision, VideoResult } from "../../api";
import { formatBitrate, formatPercent, joinDot, plural } from "../../lib/format";
import type { JobStatus } from "../../ui";

/* ---------- pipeline steps (worker.DefaultPipeline) ---------- */

const STEP_LABELS: Record<string, string> = {
  probe: "Probing",
  flow: "Resolving flow",
  "subtitle-cleanup": "Selecting subtitles",
  "crop-detect": "Detecting crop",
  "audio-cleanup": "Selecting audio",
  stage: "Staging",
  "crf-search": "Searching quality",
  encode: "Encoding",
  validate: "Validating",
  publish: "Publishing",
  cleanup: "Cleaning up",
};

/** "Encoding" for "encode"; an unknown step keeps its raw name. */
export function stepLabel(step: string): string {
  return STEP_LABELS[step] ?? step;
}

/* ---------- job states ---------- */

/** How pkg/webapi groups job states into the statuses the UI filters by. */
export const STATES_OF_STATUS: Record<Exclude<FileStatus, "none">, JobState[]> = {
  queued: ["pending", "leased", "retrying"],
  running: ["running", "validating", "replacing"],
  done: ["complete"],
  failed: ["failed"],
  skipped: ["skipped", "canceled"],
};

/** pkg/domain JobState.Cancelable: anything not terminal. */
export function cancelable(status: FileStatus): boolean {
  return status === "queued" || status === "running";
}

/**
 * What pkg/store lets a retry start from: failed, skipped, canceled, and
 * retrying. Two skips are the exception. A job the rules took off the queue:
 * a retry would go around the rules, and a scan queues it again by itself
 * once they allow the file. And a file anvil produced: a retry would skip it
 * again, and requeueing the file is what processes it anyway. `message` is
 * the job's last error, which says which.
 */
export function retryable(status: FileStatus, state?: string, message?: string): boolean {
  if (state === "skipped" && (deniedLabel(message) || alreadyProcessed(message))) return false;
  return status === "failed" || status === "skipped" || state === "retrying";
}

/**
 * "Denied by rule 2" for the message a scan records on a job it took off the
 * queue because a rule denies the file (pkg/config RuleDecision.Reason), or
 * undefined for any other message.
 */
export function deniedLabel(message: string | undefined): string | undefined {
  const rule = /^denied by rule (\d+)\b/.exec(message ?? "")?.[1];
  if (rule) return `Denied by rule ${rule}`;
  return message === "no rule allows it" ? "Denied: no rule allows it" : undefined;
}

/**
 * Whether a skipped job's message is the worker's: the input is a file anvil
 * produced (pkg/worker alreadyProcessed).
 */
export function alreadyProcessed(message: string | undefined): boolean {
  return (message ?? "").startsWith("already processed:");
}

/** The job that published the file a skipped job found already processed, when the published outputs ledger named it. */
export function processedByJob(message: string | undefined): number | undefined {
  const id = /^already processed: anvil published this file as job (\d+)$/.exec(message ?? "")?.[1];
  return id ? Number(id) : undefined;
}

/** The badge word of a completed job that kept the source video; an encode needs none. */
const VIDEO_RESULT_LABELS: Record<VideoResult, string | undefined> = {
  encoded: undefined,
  copied_by_flow: "Remuxed",
  copied_dolby_vision: "Video kept",
  copied_no_fit: "Video kept",
  copied_processed: "Subtitles added",
};

/** What a completed job did with the video, as a sentence. */
export function videoResultSentence(result: VideoResult): string {
  switch (result) {
    case "encoded":
      return "Encoded";
    case "copied_by_flow":
      return "Copied. The flow keeps the source video.";
    case "copied_dolby_vision":
      return "Copied. This Dolby Vision profile has no base layer that plays without the RPU, so a re-encode would show wrong colors.";
    case "copied_no_fit":
      return "Copied. No quality setting met the target within the size limit, so the source video was kept.";
    case "copied_processed":
      return "Copied. anvil had already processed this file, so the job only added its subtitle files.";
  }
}

/** The badge for a file or job: the grouped status, with the exact state, the percentage, the denying rule, or what a finished job did as its word where that says more. */
export function badgeOf(status: FileStatus, state?: string, progress?: Progress, message?: string, videoResult?: VideoResult): { status: JobStatus; label?: string } {
  switch (status) {
    case "none":
      return { status: "skipped", label: "Not queued" };
    case "running":
      return { status: "running", label: progress && progress.percent >= 0 ? `Running ${formatPercent(progress.percent)}` : state === "validating" ? "Validating" : state === "replacing" ? "Publishing" : undefined };
    case "queued":
      return { status: "queued", label: state === "retrying" ? "Retrying" : state === "leased" ? "Assigned" : undefined };
    case "skipped":
      return { status: "skipped", label: state === "canceled" ? "Canceled" : alreadyProcessed(message) ? "Already processed" : deniedLabel(message) };
    case "done":
      return { status: "done", label: videoResult ? VIDEO_RESULT_LABELS[videoResult] : undefined };
    default:
      return { status };
  }
}

/** The share of the input an encode saved, or undefined when either size is unknown. */
export function savedPercent(input: number, output: number): number | undefined {
  if (!(input > 0) || !(output > 0)) return undefined;
  return ((input - output) / input) * 100;
}

/** "58% smaller" or "4% larger". */
export function savedLabel(input: number, output: number): string {
  const saved = savedPercent(input, output);
  if (saved === undefined) return "";
  return saved >= 0 ? `${formatPercent(saved)} smaller` : `${formatPercent(-saved)} larger`;
}

/* ---------- stream selection (pkg/domain/selection.go) ---------- */

const DECISION_REASONS: Record<string, string> = {
  language_match: "its language is on the keep list",
  original_language: "it is in the original language",
  unknown_as_original: "its language is unknown and counts as the original",
  cleanup_disabled: "stream cleanup was off for this job",
  keep_all: "the flow keeps every track",
  fallback_keep_all: "no track matched, so all were kept",
  fallback_keep_first: "no track matched, so the first was kept",
  language_not_requested: "its language is not on the keep list",
  commentary: "it is a commentary track",
  forced: "it is a forced track",
  sdh: "it is an SDH track",
  remove_all: "the flow removes every subtitle track",
  bitmap: "it is an image-based subtitle",
  embedded_file: "it came from a subtitle file",
  replaced_by_file: "a newer subtitle file replaces it",
};

/** Why one track was kept or dropped, in words; an unknown reason keeps its raw name. */
export function decisionReason(decision: StreamDecision): string {
  return DECISION_REASONS[decision.reason] ?? decision.reason;
}

const tracks = (kind: string) => (kind === "subtitle" ? "subtitle track" : "audio track");
const list = (languages: string[] | undefined) => (languages && languages.length > 0 ? languages.join(", ") : "the requested languages");

/** What a whole selection did and why, as one sentence. */
export function selectionSummary(decision: StreamSelectionDecision): string {
  const kind = tracks(decision.kind);
  const missing = decision.missing_languages?.length ? ` The file has no ${kind} in ${decision.missing_languages.join(", ")}.` : "";
  switch (decision.rule) {
    case "no_streams":
      // Tracks an earlier job embedded from subtitle files are listed, and are not the file's own.
      return decision.streams?.length ? "Every subtitle track came from a subtitle file." : `The file has no ${kind}s.`;
    case "cleanup_disabled":
      return `Every ${kind} was kept: ${decision.cleanup_disabled_reason || "stream cleanup was off for this job"}.`;
    case "keep_all":
      return `The flow keeps every ${kind}.`;
    case "remove_all":
      return "The flow removes every subtitle track.";
    case "bitmap_only":
      return "Every subtitle track is image-based, and the flow removes those.";
    case "language_filter":
      return `Kept the ${kind}s in ${list(decision.resolved_languages ?? decision.requested_languages)}.${missing}`;
    case "fallback_keep_all":
      return `No ${kind} is in ${list(decision.resolved_languages ?? decision.requested_languages)}, so every one was kept.`;
    case "fallback_keep_first":
      return `No ${kind} is in ${list(decision.resolved_languages ?? decision.requested_languages)}, so the first one was kept.`;
    case "fallback_fail_job":
      return `No ${kind} is in ${list(decision.resolved_languages ?? decision.requested_languages)}, and the flow fails the job in that case.`;
    case "already_processed":
      return decision.files?.some((file) => file.embedded) ? "anvil had already processed this file, so the job only added its subtitle files." : "anvil had already processed this file, and no subtitle file was left to embed.";
    default:
      return decision.rule;
  }
}

const FILE_REASONS: Record<string, string> = {
  embedded: "added as a subtitle track",
  already_embedded: "the video already holds this file as a track",
  language_not_requested: "its language is not on the node's list",
  name_not_understood: "its name is not understood",
  not_utf8: "its text is not UTF-8 or UTF-16",
  unreadable: "it cannot be read as subtitles",
  duplicate: "another file has the same name",
};

/** Why a subtitle file was embedded or left alone, in words (pkg/domain SubtitleFileDecision.Outcome). */
export function fileReason(decision: SubtitleFileDecision): string {
  const reason = FILE_REASONS[decision.reason] ?? decision.reason;
  return decision.detail ? `${reason} (${decision.detail})` : reason;
}

const LAYOUTS: Record<number, string> = { 1: "1.0", 2: "2.0", 6: "5.1", 8: "7.1" };

/** "5.1" for 6 channels; an unusual count reads "4 ch". */
export function channelLayout(channels: number | undefined): string {
  if (!channels) return "";
  return LAYOUTS[channels] ?? `${channels} ch`;
}

/* ---------- attempt-event payloads ---------- */

/** pkg/domain AudioTrackPlan: how one kept audio track is written. The payload of the "audio-output" event is `{ tracks: AudioTrackPlan[] }`. */
export interface AudioTrackPlan {
  stream_index: number;
  action: "copy" | "encode";
  source_codec?: string;
  source_channels?: number;
  codec?: string;
  channels?: number;
  layout?: string;
  bitrate_kbps?: number;
  note?: string;
}

/** "copied", "encoded to eac3 5.1 at 576 kb/s", or "downmixed to opus 2.0 at 128 kb/s". */
export function audioOutput(plan: AudioTrackPlan): string {
  if (plan.action !== "encode") return joinDot("copied", plan.note);
  const downmixed = (plan.channels ?? 0) < (plan.source_channels ?? 0);
  const target = [plan.codec, channelLayout(plan.channels)].filter(Boolean).join(" ");
  const rate = plan.bitrate_kbps ? ` at ${formatBitrate(plan.bitrate_kbps)}` : "";
  return joinDot(`${downmixed ? "downmixed" : "encoded"} to ${target}${rate}`, plan.note);
}

/** pkg/search selectionPayload: the payload of the "crf-selection" event. */
export interface CrfSelection {
  mode: "search" | "fixed";
  crf: number;
  metric?: string;
  score?: number;
  trials?: number;
  /** Set when the search kept only the hardest of its samples. */
  samples?: number;
  kept_samples?: number;
  skip_reason?: string;
  forced_reason?: string;
}

export interface QualitySummary {
  /** "Fixed CRF 24", "CRF 31 · VMAF 95.2 · 6 trials · hardest 3 of 10 samples", or "Video copied, not encoded". */
  headline: string;
  /** The daemon's reason for a skipped or forced encode. */
  note?: string;
}

const metricLabel = (metric: string | undefined) => (metric ? metric.toUpperCase() : "");

export function qualityOfSelection(selection: CrfSelection): QualitySummary {
  if (selection.skip_reason) return { headline: "Video copied, not encoded", note: selection.skip_reason };
  if (selection.mode === "fixed") return { headline: `Fixed CRF ${selection.crf}` };
  const headline = joinDot(
    `CRF ${selection.crf}`,
    selection.score ? `${metricLabel(selection.metric)} ${selection.score.toFixed(1)}` : "",
    selection.trials ? plural(selection.trials, "trial") : "",
    selection.kept_samples && selection.samples ? `hardest ${selection.kept_samples} of ${selection.samples} samples` : "",
  );
  return { headline, note: selection.forced_reason };
}

/** The same summary from the job's checkpoint, for a job whose attempt events carry no crf-selection (a resumed search). */
export function qualityOfContext(context: PipelineContextDetail): QualitySummary | undefined {
  if (context.search_skip_reason) return { headline: "Video copied, not encoded", note: context.search_skip_reason };
  // CRF 0 is a real fixed quality, not an absent one.
  if (context.search_crf === undefined) return undefined;
  if (context.quality_mode === "fixed") return { headline: `Fixed CRF ${context.search_crf}` };
  const score = context.search_metric === "xpsnr" ? context.search_xpsnr : context.search_vmaf;
  return { headline: joinDot(`CRF ${context.search_crf}`, score ? `${metricLabel(context.search_metric)} ${score.toFixed(1)}` : "") };
}

/* ---------- reasons an action left a job or a file alone (webapi Skip constants) ---------- */

type SkipSentence = (count: number, noun: "job" | "file") => string;

const is = (count: number) => (count === 1 ? "is" : "are");

// One sentence per reason of the contract's vocabulary. Each names how many
// jobs or files it is about, so several can follow each other in one toast.
const SKIP_SENTENCES: Record<Exclude<SkipReason, "error">, SkipSentence> = {
  not_found: (count, noun) => `${plural(count, noun)} no longer ${count === 1 ? "exists" : "exist"}.`,
  finished: (count) => `${plural(count, "job")} had already finished.`,
  publishing: (count) => `${plural(count, "job")} ${is(count)} publishing, which cannot be interrupted.`,
  state_changed: (count) => `${plural(count, "job")} changed state in the meantime.`,
  not_retryable: (count) => `${plural(count, "job")} cannot be retried. Only failed, skipped and canceled jobs can.`,
  input_changed: (count) => `${plural(count, "job")} ${count === 1 ? "has a changed or missing file" : "have changed or missing files"}. Queue ${count === 1 ? "it" : "them"} again from the library.`,
  active: (count) => `${plural(count, "file")} already ${count === 1 ? "has" : "have"} a queued or running job.`,
  denied: (count, noun) => `${plural(count, noun)} ${is(count)} denied by the library's rules.`,
  ignored: (count) => `${plural(count, "file")} ${is(count)} always ignored: samples, download residue or anvil's own output.`,
  unstable: (count) => `${plural(count, "file")} ${is(count)} still being written.`,
  invalid: (count) => `${plural(count, "path")} ${count === 1 ? "does" : "do"} not name a file of the library.`,
};

/**
 * Why an action left jobs or files alone: one sentence per reason, the most
 * frequent first. A failure of the daemon and a reason this build does not
 * know are told in the daemon's own words. `noun` is what the action named:
 * a requeue names files, a cancel and a retry name jobs.
 */
export function skipSummary(skipped: JobActionSkip[], noun: "job" | "file"): string {
  const counts = new Map<string, number>();
  const others: string[] = [];
  for (const skip of skipped) {
    if (skip.reason in SKIP_SENTENCES) counts.set(skip.reason, (counts.get(skip.reason) ?? 0) + 1);
    else others.push(skip.detail ?? `${skip.path ?? `Job ${skip.id ?? ""}`}: ${skip.reason}.`);
  }
  const worded = [...counts].sort((a, b) => b[1] - a[1]).map(([reason, count]) => SKIP_SENTENCES[reason as Exclude<SkipReason, "error">](count, noun));
  // Every failure has its own text; a few say enough, and the daemon's log has them all.
  const shown = others.slice(0, 3);
  const more = others.length - shown.length;
  return [...worded, ...shown, more > 0 ? `${plural(more, "more failure")} in the daemon's log.` : ""].filter(Boolean).join(" ");
}

/* ---------- publication (pkg/replace: the publish journal) ---------- */

const PUBLISH_STAGES: Record<string, string> = {
  prepared: "Publishing: written, not in place yet.",
  published: "Publishing: in place, source not cleaned up yet.",
  source_cleaned: "Publishing: in place, source cleaned up.",
  conflict: "Not published: something else is at the destination.",
};

/**
 * Where a job's publication stands, as a sentence. `kind` is "replacement" or
 * "handoff", and `mode` follows the output node the flow ended at: "replace"
 * for a replacement (Replace file), "move" or "copy" for a handoff (Move file,
 * "copy" when it keeps the source). A replacement journal from before flows
 * decided this may still say "copy": published beside the original. `stage`
 * is the journal stage; an unknown one keeps its raw name.
 */
export function publishSentence(kind: string, mode: string, stage: string): string {
  if (stage !== "committed") return PUBLISH_STAGES[stage] ?? `Publishing: stage ${stage}.`;
  if (kind === "handoff") return mode === "copy" ? "Copied to its destination folder." : "Moved to its destination folder.";
  return mode === "copy" ? "Published beside the original." : "Published in place of the original.";
}

