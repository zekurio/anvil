// The JSON contract of /api/v1, mirrored 1:1 from the Go types. Field names
// are the wire names. Times are RFC 3339 UTC strings, lists are never null,
// and durations are Go duration strings ("30m", "20s"; "" means the default).
// Each block names the Go file it mirrors; change them together.

/* ---------- pkg/flow/graph.go ---------- */

export interface Graph {
  nodes: GraphNode[];
  edges: GraphEdge[];
}

/** flow.Node. Options are keyed by Field.key; a missing key means the default. */
export interface GraphNode {
  id: string;
  /** A catalog NodeType id such as "video.encode". */
  type: string;
  /** Overrides the catalog label on the canvas; empty uses it. */
  label?: string;
  /** Canvas position in px, snapped to the 16px grid. */
  x: number;
  y: number;
  options?: Record<string, OptionValue>;
}

/** flow.Edge. */
export interface GraphEdge {
  from: string;
  /** Indexes the source node type's outputs. */
  port: number;
  to: string;
}

/** The JSON value of one node option; its shape follows the field's FieldType. */
export type OptionValue = string | number | boolean | string[] | null;

export type Severity = "error" | "warning";

/** flow.Issue. node_id is absent for problems of the graph as a whole. */
export interface Issue {
  severity: Severity;
  node_id?: string;
  field?: string;
  message: string;
}

export type Outcome = "process" | "skip";

/* ---------- pkg/flow/catalog.go ---------- */

export type NodeKind = "input" | "condition" | "video" | "audio" | "subtitles" | "container" | "output";

export interface NodeType {
  id: string;
  kind: NodeKind;
  /** Palette heading: "Input", "Inspect", "Video", "Audio", "Subtitles", "Container", or "Output". */
  group: string;
  label: string;
  description: string;
  /** Output port labels in order: [""] for one unlabeled port, ["true", "false"] for a condition, [] for a terminal node. */
  outputs: string[];
  sections: Section[];
}

export interface Section {
  title: string;
  collapsible?: boolean;
  /** Starts a collapsible section closed. */
  collapsed?: boolean;
  fields: Field[];
}

/** "duration" is a Go duration string such as "20s"; "path" an absolute folder path, stored cleaned; "library_list" a set of library names, stored sorted. */
export type FieldType = "string" | "int" | "float" | "bool" | "enum" | "enum_list" | "string_list" | "duration" | "path" | "library_list";

export interface Field {
  key: string;
  label: string;
  type: FieldType;
  hint?: string;
  default: OptionValue;
  choices?: Choice[];
  /** Renders an enum as a segmented control instead of a select. */
  segmented?: boolean;
  /** min and max bound a number, both ends included unless min_exclusive says otherwise. */
  min?: number;
  max?: number;
  /** Makes min itself invalid: the value must be greater. */
  min_exclusive?: boolean;
  /**
   * Marks a string_list of simple tokens (language tags, codec names): no
   * entry holds a comma or a space, order does not matter, repeats mean
   * nothing. The editor may end an entry at a comma, split pasted text on
   * commas and spaces, and drop repeats. Without it entries are free-form and
   * kept as typed: an entry ends at Enter only, pasted text splits on line
   * breaks only, and repeats stay.
   */
  tokens?: boolean;
  /** Marks a string_list of option/value pairs, such as ffmpeg arguments: the editor shows one pair per line and stores the flat list. */
  pairs?: boolean;
  /** Unit shown inside the input, e.g. "kb/s". */
  suffix?: string;
  mono?: boolean;
  placeholder?: string;
  /** Lets two short fields share a row. */
  half?: boolean;
  visible_when?: Visibility;
  /**
   * Overrides this field when all of a variant's conditions match. Variants
   * are tried in order and the first match wins; omitted properties inherit
   * the base field.
   */
  variants?: FieldVariant[];
}

export interface Choice {
  value: string;
  label: string;
}

/** Shows a field only while the field named key holds one of in. */
export interface Visibility {
  key: string;
  in: OptionValue[];
}

/** Overrides a Field while its conditions match; see Field.variants. */
export interface FieldVariant {
  when: Visibility[];
  label?: string;
  hint?: string;
  /** An empty list is a field with no choices for the current settings. */
  choices?: Choice[];
  min?: number;
  max?: number;
  /** Replaces the field default, so it is the value in effect when the option is absent. */
  default?: OptionValue;
  placeholder?: string;
  /** Hides the control. The field is still in effect and still validated. */
  hidden?: boolean;
}

/* ---------- pkg/ffmpeg/capabilities.go, served by pkg/webapi/encoders.go ---------- */

/** Only a ready report gives conclusive availability. */
export type EncoderProbeState = "probing" | "ready" | "failed";

export interface Encoders {
  state: EncoderProbeState;
  render_device: string;
  encoders: EncoderCapability[];
  /** Why the probe failed. */
  reason?: string;
}

export interface EncoderCapability {
  /** The ffmpeg encoder name, e.g. "hevc_vaapi". */
  name: string;
  codec: string;
  backend: string;
  /** What the encoder calls its quality setting, e.g. "CRF" or "QP". */
  quality_label: string;
  available: boolean;
  bit_depths: BitDepthCapability[];
  /** Why the encoder as a whole is unavailable. */
  reason?: string;
}

export interface BitDepthCapability {
  bit_depth: number;
  available: boolean;
  reason?: string;
}

/* ---------- pkg/domain/job.go ---------- */

export type JobState =
  | "pending"
  | "leased"
  | "running"
  | "validating"
  | "replacing"
  | "complete"
  | "failed"
  | "retrying"
  | "skipped"
  | "canceled";

export type AttemptState = "running" | "succeeded" | "failed" | "canceled";

/* ---------- pkg/domain/media_info.go ---------- */

/** What an encode did with the video, and when it kept the source video, what made it. */
export type VideoResult = "encoded" | "copied_by_flow" | "copied_dolby_vision" | "copied_no_fit" | "copied_processed";

export type AttemptEventType = "block_started" | "block_finished" | "block_failed" | "artifact";

/* ---------- pkg/domain/selection.go ---------- */

export type StreamKind = "audio" | "subtitle";

export type StreamSelectionRule =
  | "no_streams"
  | "cleanup_disabled"
  | "keep_all"
  | "remove_all"
  | "bitmap_only"
  | "language_filter"
  | "fallback_keep_all"
  | "fallback_keep_first"
  | "fallback_fail_job"
  | "already_processed";

export type StreamDecisionReason =
  | "language_match"
  | "original_language"
  | "unknown_as_original"
  | "cleanup_disabled"
  | "keep_all"
  | "fallback_keep_all"
  | "fallback_keep_first"
  | "language_not_requested"
  | "commentary"
  | "forced"
  | "sdh"
  | "remove_all"
  | "bitmap"
  | "embedded_file"
  | "replaced_by_file";

export interface StreamDecision {
  index: number;
  codec?: string;
  language?: string;
  resolved_language?: string;
  title?: string;
  channels?: number;
  default?: boolean;
  forced?: boolean;
  kept: boolean;
  reason: StreamDecisionReason;
}

export interface StreamSelectionDecision {
  kind: StreamKind;
  rule: StreamSelectionRule;
  original_language?: string;
  requested_languages?: string[];
  resolved_languages?: string[];
  missing_languages?: string[];
  cleanup_disabled_reason?: string;
  streams?: StreamDecision[];
  /** The subtitle files found beside the input; a subtitle selection only. */
  files?: SubtitleFileDecision[];
}

/* ---------- pkg/domain/subtitle_file.go ---------- */

export type SubtitleFileReason = "embedded" | "already_embedded" | "language_not_requested" | "name_not_understood" | "not_utf8" | "unreadable" | "duplicate";

/** What happened to one subtitle file beside the input. */
export interface SubtitleFileDecision {
  name: string;
  codec?: string;
  language?: string;
  forced?: boolean;
  hearing_impaired?: boolean;
  default?: boolean;
  embedded: boolean;
  reason: SubtitleFileReason;
  /** What the reason alone does not say, such as the part of the name that was not understood. */
  detail?: string;
}

/** What the publish step did with one embedded subtitle file. The payload of the "subtitle-file-cleanup" event is a list of these. */
export interface SubtitleFileCleanup {
  name: string;
  deleted: boolean;
  reason?: string;
}

/* ---------- pkg/control/types.go ---------- */

export type PathMatchSide = "source" | "asset" | "destination" | "destination_directory";

export interface OccurrenceResponse {
  path: string;
  absolute_path?: string;
  generation: number;
  current: boolean;
  status: string;
}

export interface StreamSelectionResponse {
  attempt_id: number;
  recorded_at: string;
  /** Absent when the record could not be decoded; see decision_error. */
  decision?: StreamSelectionDecision;
  decision_error?: string;
}

export interface JobResponse {
  id: number;
  slug: string;
  library: string;
  state: JobState;
  source: OccurrenceResponse;
  asset?: OccurrenceResponse;
  attempt_count: number;
  created_at: string;
  updated_at: string;
  completed_at?: string;
  lease_owner?: string;
  lease_deadline?: string;
  heartbeat_at?: string;
  last_error?: string;
  destination_path?: string;
  publish_stage?: string;
  /** What the completed job did with the video. Absent until it completes, and for a job that completed before it was recorded. */
  video_result?: VideoResult;
  matched_on?: PathMatchSide[];
  stream_selection?: StreamSelectionResponse[];
}

/* ---------- pkg/control/types_job_detail.go ---------- */

export interface JobShowResponse {
  api_version: string;
  server_time: string;
  job: JobShowJob;
  pipeline_context?: PipelineContextDetail;
  publish_operation?: PublishOperationDetail;
  stream_selection?: AttemptStreamSelection[];
  attempts: AttemptDetail[];
}

/** control.JobDetail, renamed here because webapi.JobDetail takes the name. */
export interface JobShowJob {
  id: number;
  slug: string;
  state: JobState;
  library: string;
  attempt_count: number;
  updated_at: string;
  created_at: string;
  completed_at?: string;
  source_kind: string;
  source_path: string;
  asset_path: string;
  asset_role: string;
  path: string;
  last_error: string;
  video_result?: VideoResult;
}

export interface AttemptStreamSelection {
  attempt_id: number;
  attempt_number: number;
  recorded_at: string;
  decision?: StreamSelectionDecision;
  decision_error?: string;
}

export interface PublishOperationDetail {
  kind: string;
  mode: string;
  stage: string;
  artifact_path: string;
  destination_path: string;
  cleanup_source_path?: string;
  cleanup_entries?: CleanupEntryDetail[];
  cleanup_directories?: string[];
  /** The subtitle files the result holds as tracks, deleted once it is published. */
  cleanup_subtitle_files?: string[];
  backup_path?: string;
  artifact_size_bytes: number;
  digest_algorithm?: string;
  conflict_description?: string;
  updated_at: string;
}

export interface CleanupEntryDetail {
  path: string;
  size_bytes: number;
}

export interface AttemptDetail {
  id: number;
  number: number;
  state: AttemptState;
  worker_id: string;
  started_at: string;
  finished_at?: string;
  error: string;
  events: AttemptEventDetail[];
}

export interface AttemptEventDetail {
  id: number;
  attempt_id: number;
  created_at: string;
  type: AttemptEventType;
  name: string;
  message: string;
  payload?: EventPayload;
  process_output?: ProcessOutputDetail;
  stream_selection?: StreamSelectionDecision;
  payload_error?: string;
}

export interface EventPayload {
  kind: string;
  size_bytes: number;
  json?: unknown;
  text?: string;
  bytes_base64?: string;
}

export interface ProcessOutputDetail {
  step: string;
  command: string[];
  exit_code: number;
  duration_ms: number;
  stdout_path: string;
  stderr_path: string;
  stdout_bytes: number;
  stderr_bytes: number;
  error: string;
}

/** The end of what one ffmpeg run of a step wrote. While the step runs, the latest run is the one still writing. */
export interface StepLog {
  step: string;
  /** How many runs of the step have a log; 0 when there is none, and then `run` is 0 and both streams are empty. */
  runs: number;
  /** The one shown, counted from 1. */
  run: number;
  stdout: LogTail;
  stderr: LogTail;
}

/** The end of one log file. */
export interface LogTail {
  size_bytes: number;
  text: string;
  /** `text` starts after the beginning of the file. */
  truncated: boolean;
}

export interface PipelineContextDetail {
  version: number;
  crop_evaluated?: boolean;
  crop_candidate_filter?: string;
  crop_filter?: string;
  crop_rejection_reason?: string;
  crop_no_op?: boolean;
  crop_source_width?: number;
  crop_source_height?: number;
  crop_output_width?: number;
  crop_output_height?: number;
  crop_retained_area_percent?: number;
  search_crf?: number;
  search_metric?: string;
  search_vmaf?: number;
  search_xpsnr?: number;
  search_skip_reason?: string;
  quality_mode?: string;
}

/* ---------- pkg/webapi/types.go ---------- */

export type ErrorCode =
  | "invalid" // 400: malformed or failing validation
  | "unauthenticated" // 401: sign in first
  | "not_found" // 404
  | "conflict" // 409: stale revision, name taken (field is "name"), or still in use
  | "invalid_flow" // 422: the graph has error issues; see issues
  | "internal" // 500
  | "unavailable"; // 503: daemon is shutting down

/** The body of every failed request. */
export interface ErrorResponse {
  error: ErrorBody;
}

/** webapi.Error. */
export interface ErrorBody {
  code: ErrorCode;
  message: string;
  /**
   * Names the request field at fault, when there is exactly one: the path of
   * the field in the request body, object keys and 0-based list indexes joined
   * by dots ("name", "flow_id", "stable_for", "rules.2.value",
   * "ignorable_globs.0"),
   * or the name of a query parameter. A taken name answers "conflict" with
   * field "name"; every other conflict carries no field.
   */
  field?: string;
  /** Graph problems when code is "invalid_flow". */
  issues?: Issue[];
}

export interface Session {
  /** False when the daemon runs without a password; the UI then never shows a sign-in screen. */
  auth_required: boolean;
  authenticated: boolean;
}

export interface LoginRequest {
  password: string;
}

export interface Status {
  version: string;
  server_time: string;
  started_at: string;
  workers: Workers;
  /** Jobs by state. Absent states are zero. */
  queue: Partial<Record<JobState, number>>;
  /** Every job whose status is "running", oldest job first, from the moment it starts. */
  running: Progress[];
  libraries: number;
  flows: number;
}

export interface Workers {
  configured: number;
  active: number;
}

/** The live state of one running job. */
export interface Progress {
  job_id: number;
  library: string;
  /** The media file relative to the library root, as LibraryFile.path. */
  path: string;
  /** The flow the running attempt took its snapshot of; empty until the attempt has started. */
  flow_name: string;
  /** The pipeline step now running, e.g. "crf-search" or "encode". Empty until the job's first report. */
  step: string;
  /** 0-100 of the current step, or -1 when unknown. */
  percent: number;
  fps: number;
  /** Relative to realtime (1.9 means 1.9x); 0 when unknown. */
  speed: number;
  /** Estimated time left in the current step, or -1. */
  eta_seconds: number;
  /** What a step that runs many commands is on, such as "window 3 of 24"; empty when the step did not say. */
  detail: string;
  updated_at: string;
}

/** What the daemon runs with. The keys of DaemonValues can be changed with PUT /settings/daemon unless anvil.toml or an anvild option sets them. */
export interface Settings {
  version: string;
  config_path: string;
  daemon: DaemonSettings;
  web: WebSettings;
}

/** The [daemon] table as the daemon runs it: defaults filled in, values saved in the web UI merged in. */
export interface DaemonSettings extends DaemonValues {
  /** Confines GET /fs and library paths when it is not empty. Empty, never null, when the daemon sets none. */
  media_roots: string[];
  temp_dir: string;
  store_path: string;
  control_socket: string;
  /** The value each key takes when neither anvil.toml, an option, nor the web UI sets it. */
  defaults: DaemonValues;
  keys: Record<DaemonKeyName, DaemonKey>;
}

/** The [daemon] keys the web UI can change, in the order of pkg/config. Durations are Go duration strings. */
export interface DaemonValues {
  worker_count: number;
  total_threads: number;
  max_threads_per_job: number;
  max_attempts: number;
  scan_interval: string;
  filesystem_event_debounce: string;
  scheduler_interval: string;
  lease_duration: string;
  shutdown_policy: string;
  shutdown_timeout: string;
  staging_cleanup_age: string;
  log_level: string;
}

export type DaemonKeyName = keyof DaemonValues;

/** file: anvil.toml sets it. flag: an anvild command-line option sets it. store: saved in the web UI. default: nothing sets it. */
export type DaemonKeySource = "file" | "flag" | "store" | "default";

/** Where one value of DaemonValues comes from, and whether the web UI can change it. */
export interface DaemonKey {
  source: DaemonKeySource;
  /** False for "file" and "flag": only the file or the command line can change the key then. */
  editable: boolean;
  /** The daemon acts on the key only when it starts: a change takes effect at the next start. */
  at_start: boolean;
  /** The values an enumerated key accepts; empty for the others. */
  choices: string[];
}

/**
 * Replaces every [daemon] value saved in the web UI. A key that is null or
 * absent goes back to its default, so send each editable key. A value for a
 * key that is not editable is refused with that key as the error's field.
 */
export type DaemonSettingsWrite = { [K in DaemonKeyName]?: DaemonValues[K] | null };

export interface WebSettings {
  listen: string;
  auth_required: boolean;
}

/** One directory for the folder picker. Entries are sorted by name. */
export interface Directory {
  path: string;
  /** Empty at the filesystem root. */
  parent: string;
  entries: DirEntry[];
}

export interface DirEntry {
  name: string;
  path: string;
  dir: boolean;
  /** Set for files only. */
  size_bytes?: number;
}

/** The node catalog, in palette order. */
export interface NodeTypes {
  node_types: NodeType[];
}

export interface FlowList {
  flows: FlowSummary[];
}

export interface FlowSummary {
  id: number;
  name: string;
  description: string;
  revision: number;
  node_count: number;
  /** Names of the libraries this flow is assigned to. */
  libraries: string[];
  created_at: string;
  updated_at: string;
}

export interface Flow extends FlowSummary {
  graph: Graph;
  /** Validation of the stored graph: no error issues, but possibly warnings. */
  check: FlowCheck;
}

export interface FlowWrite {
  name: string;
  description: string;
  graph: Graph;
  /** Must equal the stored revision on PUT, or the write fails with "conflict". Ignored on POST. */
  revision: number;
}

export interface FlowCheckRequest {
  graph: Graph;
}

export interface FlowCheck {
  /** True when no issue has error severity. */
  valid: boolean;
  issues: Issue[];
  /** Keyed by node id; has an entry for every node in the graph. */
  nodes: Record<string, NodeCheck>;
}

export interface NodeCheck {
  /** Generated from the node's options, e.g. "libsvtav1 · vmaf 95 · preset 6". */
  summary: string;
  invalid: boolean;
}

export interface FlowTestRequest {
  graph: Graph;
  /** Absolute path of a media file inside a configured library. */
  path: string;
}

export interface FlowTest {
  check: FlowCheck;
  outcome: Outcome;
  /** Ids of the nodes the file passed through, in order. */
  path: string[];
  decisions: string[];
  file: FileFacts;
  plan: string[];
  /** ffmpeg arguments with "{crf}" and "{output}" placeholders. Empty when outcome is "skip". */
  command: string[];
}

export type HDRKind = "" | "hdr10" | "hlg" | "dolby_vision";

export interface FileFacts {
  path: string;
  size_bytes: number;
  duration_seconds: number;
  container: string;
  video_codec: string;
  width: number;
  height: number;
  hdr: HDRKind;
  /** Overall bitrate; 0 when unknown. */
  bitrate_kbps: number;
  audio: StreamFacts[];
  subtitles: StreamFacts[];
}

export interface StreamFacts {
  index: number;
  codec: string;
  language: string;
  title: string;
  /** Audio tracks only. */
  channels?: number;
  default: boolean;
  forced: boolean;
}

export interface LibraryList {
  libraries: Library[];
}

export type RuleAction = "allow" | "deny";
/** "directory" and "auto" make each top-level folder one package, a loose file its own; "file" makes every file its own package. */
export type PackageMode = "auto" | "directory" | "file";

/** How a library is published is not a library setting: the output node its flow ends at decides. */
export interface LibraryWrite {
  /** 1-80 printable characters, trimmed of surrounding whitespace. Unique case-insensitively and freely renamable. */
  name: string;
  /** Absolute root that is scanned. */
  path: string;
  flow_id: number;
  /** Keeps scanning and queueing but starts no new job. */
  paused: boolean;
  /** Turns off watching, scanning, queueing, and processing. */
  disabled: boolean;
  /** Higher runs first when work competes. */
  priority: number;
  /** Caps simultaneously running jobs; 0 means no cap. */
  concurrency_limit: number;
  /** Overrides the daemon's scan cadence; "" uses it. */
  scan_interval: string;
  /** Arr connection used for original-language lookup; "" disables it. */
  arr: string;
  /** Run top to bottom; the first match decides. */
  rules: Rule[];
  rule_fallback: RuleAction;
  /** Quiet period before a file is queued when no completion event was seen. "" means the default of 5m, "0s" queues at once. */
  stable_for: string;
  /** "file" by default. */
  package_mode: PackageMode;
  /** Residue patterns excluded from discovery and removable when a move prunes emptied folders. Empty means the built-in list; responses carry the effective list. */
  ignorable_globs: string[];
}

export interface Library extends LibraryWrite {
  id: number;
  flow_name: string;
  stats: LibraryStats;
  last_scan_at?: string;
  created_at: string;
  updated_at: string;
}

export type RuleField = "path" | "extension" | "size";
export type RuleOp = "matches" | "regex" | "is" | "is_not" | "gt" | "lt";

/**
 * Allows or denies files at scan time. Fields and operators:
 *   path       matches (doublestar glob on the library-relative path), regex
 *   extension  is, is_not (comma-separated list without dots: "mkv, mp4")
 *   size       gt, lt (a size with unit: "200 MB", "1.5 GB")
 */
export interface Rule {
  action: RuleAction;
  field: RuleField;
  op: RuleOp;
  value: string;
}

export interface LibraryStats {
  files: number;
  total_bytes: number;
  pending: number;
  running: number;
  done: number;
  failed: number;
  skipped: number;
  /** Input minus output size summed over completed jobs. */
  saved_bytes: number;
  /** Input total for the jobs included in saved_bytes. */
  measured_input_bytes: number;
}

export interface ScanResult {
  sources: number;
  assets: number;
  /** New jobs, and jobs put back on the queue because the rules allow their files again (see denied_jobs). */
  enqueued_jobs: number;
  existing_jobs: number;
  /**
   * Media files the scan saw and left out: those the rules deny, samples,
   * download residue, and anvil's own outputs. Files below a directory a path
   * rule denies are not looked at, and not counted.
   */
  skipped_ignored: number;
  skipped_unstable: number;
  /** Queued jobs the scan skipped because the rules now deny their files. Only a job that had not started is skipped. */
  denied_jobs: number;
}

/**
 * How the UI groups job states:
 *   none     seen by a scan, no job
 *   queued   pending, leased, retrying
 *   running  running, validating, replacing
 *   done     complete
 *   failed
 *   skipped  skipped or canceled
 */
export type FileStatus = "none" | "queued" | "running" | "done" | "failed" | "skipped";

export interface FileList {
  /** Every file matching the filter, across all pages. */
  total: number;
  files: LibraryFile[];
}

/** webapi.File, renamed so it does not shadow the DOM File. */
export interface LibraryFile {
  source_id: number;
  asset_id?: number;
  /** Relative to the library root. */
  path: string;
  absolute_path: string;
  /**
   * The file as the last scan found it. Once a job replaced the file in
   * place that is the job's output, and input_size_bytes has what the file
   * was before.
   */
  size_bytes: number;
  status: FileStatus;
  job_id?: number;
  /** The exact job state behind status. */
  job_state?: JobState;
  last_error?: string;
  /** As JobResponse.video_result. */
  video_result?: VideoResult;
  /** From the job's last probe; empty until one has run. */
  container: string;
  video_codec: string;
  /** A label such as "1080p". */
  resolution: string;
  /** The first track, e.g. "eac3 5.1". */
  audio: string;
  /** What the job read and what it wrote. Both are set once the job completed. */
  input_size_bytes?: number;
  output_size_bytes?: number;
  progress?: Progress;
  updated_at: string;
}

export interface RequeueRequest {
  /** Relative to the library root. */
  paths: string[];
}

export interface JobList {
  total: number;
  jobs: Job[];
}

/** One queue row: control.JobResponse flattened with the web fields. */
export interface Job extends JobResponse {
  status: FileStatus;
  /**
   * The media file relative to the library root, as LibraryFile.path. For a
   * file inside a download package it joins the package directory
   * (source.path) and the file below it (asset.path).
   */
  path: string;
  input_size_bytes: number;
  output_size_bytes: number;
  /** When the latest attempt started. Absent for a job that never started. */
  started_at?: string;
  /** When the latest attempt ended. Absent while it runs, and for a job that never started. */
  finished_at?: string;
  progress?: Progress;
}

/** Everything known about one job: control.JobShowResponse flattened with the web fields. */
export interface JobDetail extends JobShowResponse {
  status: FileStatus;
  /** The absolute path of the media file the job reads. Empty when the job's library is gone. */
  input_path: string;
  /** 0 until the job has looked at its file. */
  input_size_bytes: number;
  /** 0 until the result is published. */
  output_size_bytes: number;
  /** Where the result is or would be published: the journaled path, or the planned one before a publish. Empty when it cannot be planned. */
  destination_path: string;
  progress?: Progress;
  /** How the flow resolved on the latest attempt that evaluated it. */
  flow?: JobFlow;
  /** The latest probe of the input, when one has run. */
  file?: FileFacts;
}

export interface JobFlow {
  flow_id: number;
  flow_name: string;
  revision: number;
  graph: Graph;
  /** Generated one-line summary per node id, from flow.Summaries. */
  summaries?: Record<string, string>;
  outcome: Outcome;
  path: string[];
  decisions: string[];
  plan: string[];
}

/**
 * ids wins; otherwise library and states select. At least one must be set. A
 * retry without ids and without states retries failed jobs. Neither action
 * fails as a whole because of one job: what it does not apply to is left
 * alone and listed in JobActionResult.skipped.
 */
export interface JobActionRequest {
  ids?: number[];
  library?: string;
  states?: JobState[];
}

/** The answer to a cancel, a retry, or a requeue. */
export interface JobActionResult {
  /** The jobs, or for a requeue the paths, the request named. */
  matched: number;
  changed: number;
  skipped: JobActionSkip[];
}

/**
 * Why an action left a job or a file alone. Cancel, retry and requeue share
 * the one vocabulary:
 *   not_found      the job no longer exists (cancel, retry); no media file at the path (requeue)
 *   finished       the job already reached a final state (cancel)
 *   publishing     its publish is under way and has to complete (cancel)
 *   state_changed  the job left the selected states before the action reached it (cancel by states)
 *   not_retryable  the job is queued, running or complete (retry)
 *   input_changed  the file changed or went away after the job was created (retry)
 *   active         the file has a queued or running job (requeue)
 *   denied         the library's rules deny the file (requeue), or took the job off the queue before it started (retry)
 *   ignored        the scanner leaves the file out: a sample, download residue, one of anvil's outputs (requeue)
 *   unstable       the download is still being written (requeue)
 *   invalid        the path cannot name one file to queue (requeue)
 *   error          the daemon failed on this one job or file; detail says how
 */
export type SkipReason = "not_found" | "finished" | "publishing" | "state_changed" | "not_retryable" | "input_changed" | "active" | "denied" | "ignored" | "unstable" | "invalid" | "error";

/** One job or file an action left alone. */
export interface JobActionSkip {
  /** The job. A requeue names files, not jobs, and leaves it out. */
  id?: number;
  /** The file relative to the library root, set by a requeue. */
  path?: string;
  reason: SkipReason;
  /** The daemon's own sentence about this one refusal, for "error" and for a reason the UI has no words for. */
  detail?: string;
}

export interface ArrList {
  arrs: Arr[];
}

/** One Radarr or Sonarr connection. The key itself is never returned. */
export interface Arr {
  name: string;
  type: "radarr" | "sonarr";
  base_url: string;
  api_key_file: string;
  /** Whether a literal key is stored. */
  api_key_set: boolean;
  /** Names of the libraries using this connection. */
  libraries: string[];
}

export interface ArrWrite {
  name: string;
  type: "radarr" | "sonarr";
  base_url: string;
  /** Replaces the stored key when a string; null keeps it and "" clears it. */
  api_key: string | null;
}

/* ---------- query parameters (route table in pkg/webapi/types.go) ---------- */

/**
 * The keys GET /libraries/{id}/files sorts by. "status" orders by how much
 * attention a status needs: running, queued, failed, done, skipped, none.
 * The probe columns (container, video codec, resolution, audio) do not sort.
 */
export type FileSort = "path" | "size" | "status" | "updated_at";

/** GET /libraries/{id}/files. An offset at or past total answers an empty page with the real total. */
export interface FileQuery {
  status?: FileStatus;
  /** Keeps files whose library-relative path contains it, ignoring case. */
  q?: string;
  sort?: FileSort;
  dir?: "asc" | "desc";
  /** 100 by default, 500 at most. */
  limit?: number;
  offset?: number;
}

/** The status groups GET /jobs filters by: every FileStatus but "none". */
export type JobStatusFilter = Exclude<FileStatus, "none">;

/**
 * GET /jobs. A job is listed when it matches any status or state named; with
 * neither, every job is. An offset at or past total answers an empty page with
 * the real total.
 */
export interface JobQuery {
  /** An unknown library answers "not_found". */
  library?: string;
  status?: JobStatusFilter | JobStatusFilter[];
  state?: JobState | JobState[];
  q?: string;
  /** 100 by default, 500 at most. */
  limit?: number;
  offset?: number;
}
