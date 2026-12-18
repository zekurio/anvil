package config

import "time"

const (
	DefaultProfileName     = "default-av1"
	DefaultLibraryKind     = "media"
	DefaultReplacementMode = "replace"
	DefaultShutdownPolicy  = "drain"
	DefaultLogLevel        = "info"
	// DefaultPackageMode is the package mode of a legacy download library;
	// a stored library defaults to DefaultLibraryPackageMode.
	DefaultPackageMode        = "auto"
	DefaultLibraryPackageMode = "file"
	DefaultHandoffMode        = "copy"
	DefaultStreamFallback     = "keep_all"
	DefaultMetadataMode       = "preserve"
	DefaultTrackTitleMode     = "strip"

	DefaultMaxAttempts            = 3
	DefaultMinSavingsPct          = 20
	DefaultCRFMin                 = 18
	DefaultCRFMax                 = 40
	DefaultTargetVMAF             = 95
	DefaultCropFrameCount         = 300
	DefaultCropDetectLimit        = 64
	DefaultCropDetectRound        = 16
	DefaultCropDetectResetCount   = 0
	DefaultCropMinRetainedAreaPct = 70
	DefaultCropMinWidth           = 128
	DefaultCropMinHeight          = 128
	DefaultCropRequiredAlignment  = 2
)

// Upper bounds on settings that set how much work one job does. Each crop
// window and each search sample is an ffmpeg run, and cropdetect logs a line
// per frame that has to fit the process output capture.
const (
	MaxCropWindows    = 100
	MaxCropFrameCount = 10000
	MaxVideoSamples   = 100
)

const (
	DefaultScanInterval    = 30 * time.Minute
	DefaultFSDebounce      = 2 * time.Second
	DefaultSchedulerTick   = 5 * time.Second
	DefaultLeaseDuration   = 30 * time.Minute
	DefaultShutdownTimeout = 0
	DefaultStagingCleanup  = 0
	DefaultStableFor       = 5 * time.Minute
)

// DefaultIgnorableGlobs are excluded from package discovery and stability handling.
// External subtitle sidecars are intentionally preserved by default.
var DefaultIgnorableGlobs = []string{
	"**/samples/**",
	"**/sample*/**",
	"**/*sample*",
	"**/*.txt",
	"**/*.url",
	"**/*.sfv",
	"**/*.srr",
	"**/*.nzb",
	"**/__MACOSX/**",
	"**/.DS_Store",
	"**/.nfs*",
}

// DefaultWebListen keeps a fresh installation reachable from its own machine
// only, which is the one place a UI without a password is safe.
const DefaultWebListen = "127.0.0.1:8484"

// Config is what the daemon runs with. Load fills the process settings of
// anvil.toml, with defaults, and validates them. Arrs and Libraries are the
// runtime snapshot of what the store holds: flows, libraries, and Arr
// connections are created and edited in the web UI, and the daemon copies
// the latter two in here so that every loop reads one consistent value. Load
// leaves both empty. The [daemon] keys of DaemonKeys that anvil.toml does not
// set may also be saved in the web UI; WithDaemonOverrides merges those in.
type Config struct {
	Daemon DaemonConfig `toml:"daemon"`
	// DaemonSources records where the value of each DaemonKeys key comes
	// from, when not from its default: SourceFile for a key anvil.toml sets
	// (Load), SourceFlag for one an anvild option overrides, and SourceStore
	// for one saved in the web UI (WithDaemonOverrides). Read it through
	// DaemonSource. Replace the map rather than writing to it: copies of a
	// Config share it.
	DaemonSources map[string]string        `toml:"-"`
	Web           WebConfig                `toml:"web"`
	Arrs          map[string]ArrConfig     `toml:"-"`
	Libraries     map[string]LibraryConfig `toml:"-"`
	// Legacy holds the [arrs], [profiles], and [libraries] tables of
	// anvil.toml. They are read once, by the import that moves them into the
	// store, and nothing at runtime looks at them.
	Legacy LegacyConfig `toml:"-"`
}

// LegacyConfig is the part of anvil.toml that moved into the store. Profiles
// always holds the built-in default profile, whose values are also the
// defaults of the flow nodes.
type LegacyConfig struct {
	Arrs      map[string]ArrConfig           `toml:"arrs,omitempty"`
	Profiles  map[string]ProfileConfig       `toml:"profiles,omitempty"`
	Libraries map[string]LegacyLibraryConfig `toml:"libraries,omitempty"`
	// Sections names the tables the file actually contains, sorted.
	Sections []string `toml:"-"`
}

// WebConfig controls the web UI and its JSON API. The UI can replace and
// delete media files, so anything but a loopback listener needs a password.
type WebConfig struct {
	// Serve the web UI and API; false runs the daemon with anvilctl alone.
	Enabled bool `toml:"enabled"`
	// TCP address to listen on; "host:port". Changing it needs a restart.
	Listen string `toml:"listen"`
	// URL path the UI and API are served under, such as "/anvil", for a
	// reverse proxy that serves anvil beside other sites on one host. The
	// proxy passes the path on unchanged. Empty serves from the root.
	// Changing it needs a restart.
	BasePath string `toml:"base_path"`
	// File holding the single shared password (recommended over password; do
	// not set both). Trailing CR/LF is ignored. Re-read on SIGHUP.
	PasswordFile string `toml:"password_file"`
	// Literal password, redacted by check-config --show. Set this or
	// password_file; with neither, the UI asks for no sign-in.
	Password string `toml:"password"`
	// Accept a listen address other machines can reach without a password.
	// Only for a network where everyone may change and delete the media.
	AllowUnauthenticated bool `toml:"allow_unauthenticated"`
}

// DaemonConfig contains process-wide runtime settings. The keys from
// worker_count through log_level can also be changed in the web UI, unless
// this file sets them: a key written here pins it. media_roots, render_device,
// and the paths are file-only.
type DaemonConfig struct {
	// Absolute directory roots the web API may browse and assign to libraries.
	// Empty leaves filesystem browsing and library locations unrestricted.
	// Re-read on SIGHUP.
	MediaRoots []string `toml:"media_roots"`
	// Scratch directory for search samples, process logs, and staged subtitle
	// files. Encode artifacts are written on the destination filesystem as
	// <name>.mkv.job-<id>.anvil-part: beside the destination when a flow
	// replaces the file, under <destination>/.anvil-work when it moves the
	// result. Defaults to anvil inside the system temporary directory.
	TempDir string `toml:"temp_dir"`

	// Absolute DRM render node for VAAPI and QSV. Empty uses
	// /dev/dri/renderD128 for VAAPI and FFmpeg's automatic device selection
	// for QSV. File-only; re-read on SIGHUP.
	RenderDevice string `toml:"render_device"`
	// SQLite state path, on persistent storage: the store is the only copy of
	// the libraries, flows, Arr connections, and daemon settings. Defaults to
	// /var/lib/anvil/anvil.db as root, otherwise to anvil/anvil.db in
	// $XDG_STATE_HOME or ~/.local/state; set it when there is no home
	// directory. A missing directory is created 0700.
	StorePath string `toml:"store_path"`
	// Daemon Unix socket. Defaults to anvild.sock inside temp_dir; must be
	// absolute and outside the store's directory.
	ControlSocket string `toml:"control_socket"`
	// Simultaneous jobs. Defaults to the CPU count; integer >= 1.
	WorkerCount int `toml:"worker_count"`
	// Shared encode-thread budget. Defaults to the CPU count; integer >= 0.
	TotalThreads int `toml:"total_threads"`
	// Per-job thread cap. Zero shares the budget across worker slots; integer >= 0.
	MaxThreadsPerJob int `toml:"max_threads_per_job"`
	// Retries before a job stays failed; integer >= 1.
	MaxAttempts int `toml:"max_attempts"`
	// Full-library scan cadence; duration > 0.
	ScanInterval Duration `toml:"scan_interval"`
	// Coalesce filesystem events before scanning; duration >= 0.
	FSDebounce Duration `toml:"filesystem_event_debounce"`
	// Queue planning cadence; duration > 0.
	SchedulerInterval Duration `toml:"scheduler_interval"`
	// Time before an abandoned job lease is recoverable; duration > 0.
	LeaseDuration Duration `toml:"lease_duration"`
	// Let active jobs finish or cancel them; "drain" or "cancel".
	ShutdownPolicy string `toml:"shutdown_policy"`
	// Force cancellation after this graceful wait; "0s" waits indefinitely; duration >= 0.
	ShutdownTimeout Duration `toml:"shutdown_timeout"`
	// Remove abandoned staging older than this when the daemon starts, and by
	// default in anvilctl staging cleanup; "0s" disables cleanup; duration >= 0.
	StagingCleanupAge Duration `toml:"staging_cleanup_age"`
	// Keep logs useful without excessive detail; "debug", "info", "warn", or "error".
	LogLevel string `toml:"log_level"`
}

// ProfileConfig groups encode settings that libraries can reference. Custom
// profiles need only the values that differ from the defaults.
type ProfileConfig struct {
	Name string `toml:"-"`
	// Output container; only "mkv".
	Container   string           `toml:"container"`
	Video       VideoConfig      `toml:"video"`
	Crop        CropConfig       `toml:"crop"`
	Audio       AudioConfig      `toml:"audio"`
	Subtitles   SubtitleConfig   `toml:"subtitles"`
	Validation  ValidationConfig `toml:"validation"`
	Metadata    MetadataConfig   `toml:"metadata"`
	Attachments ModeConfig       `toml:"attachments"`
	Chapters    ModeConfig       `toml:"chapters"`
}

// CropConfig controls crop sampling and the safety policy applied to candidates.
type CropConfig struct {
	// Sample crop candidates at these input offsets; an empty list spreads
	// windows across the input instead; empty or 2 through 100 non-negative
	// Go duration strings.
	SeekOffsets []Duration `toml:"seek_offsets"`
	// Crop windows spread across the input, one per sample slice; 0 uses one
	// per 3 minutes of runtime, clamped to 4-24 windows; 0 or integer from 2
	// through 100.
	Samples int `toml:"samples"`
	// Frames analyzed at each seek offset; integer from 1 through 10000.
	FrameCount int `toml:"frame_count"`
	// ffmpeg cropdetect black threshold; integer from 1 through 255.
	Limit int `toml:"limit"`
	// Round crop width and height to this multiple during detection; integer >= 1.
	Round int `toml:"round"`
	// Reset cropdetect's largest-area history after this many frames; 0
	// disables reset; integer >= 0.
	ResetCount int `toml:"reset_count"`
	// Reject candidates retaining less source area and continue without
	// cropping; finite number > 0 through 100.
	MinRetainedAreaPct float64 `toml:"min_retained_area_percent"`
	// Reject a crop narrower than this encoder safety floor; integer >= 1.
	MinWidth int `toml:"min_width"`
	// Reject a crop shorter than this encoder safety floor; integer >= 1.
	MinHeight int `toml:"min_height"`
	// Require crop dimensions and offsets to be divisible by this encoder
	// alignment; integer >= 1.
	RequiredAlignment int `toml:"required_alignment"`
}

// VideoConfig contains the initial video settings shape for AV1 search work.
type VideoConfig struct {
	// Output video codec; "av1", "hevc"/"h265", or "h264"/"avc".
	Codec string `toml:"codec"`
	// Encoder backend; "software", "qsv", "vaapi", or "amf".
	Accelerator string `toml:"accelerator"`
	// Speed setting supported by the selected encoder. Empty uses its default.
	Preset string `toml:"preset"`
	// Preserve more tonal detail when the encoder supports it; 8 or 10.
	BitDepth int `toml:"bit_depth"`
	// Lowest search CRF; integer no greater than crf_max.
	CRFMin int `toml:"crf_min"`
	// Highest search CRF; integer no lower than crf_min.
	CRFMax int `toml:"crf_max"`
	// Search sample count; 0 uses one per 12 minutes, rounded up; integer
	// from 0 through 100. Short inputs use one whole-file sample.
	Samples int `toml:"samples"`
	// Samples the search keeps after its first CRF scores them all, the
	// lowest scorers; 0 keeps every sample; integer from 0 through 100, no
	// more than samples when samples is set.
	HardestSamples int `toml:"hardest_samples"`
	// Length of each search sample; positive Go duration, default "20s".
	SampleDuration Duration `toml:"sample_duration"`
	// Quality metric measured by FFmpeg; "vmaf" or "xpsnr".
	Metric string `toml:"metric"`
	// Minimum score for metric; number from 0 through 100. Required when
	// metric is "xpsnr" (typical XPSNR target: 35-50).
	Target float64 `toml:"target"`
	// Minimum estimated video-only savings from sample sizes, including
	// container overhead; number from 0 through 100.
	MinSavingsPercent float64 `toml:"min_savings_percent"`
	// On no fit, use the best measured quality within the size limit, or
	// the best measured quality overall if no candidate fits the size limit.
	ForceEncodeOnNoFit bool `toml:"force_encode_on_no_fit"`
	// Copy video instead of searching and encoding when policy requires it.
	SkipEncode bool `toml:"skip_encode"`
	// Encoder parameter bundles of allow-listed value-only keys and value-only
	// tuning option/value pairs shared by search and final encoding. Files,
	// URLs, devices, filters, mapping, timing, and rate control are not
	// accepted.
	FFmpegArgs []string `toml:"ffmpeg_args"`
	// Per-source-codec adjustments; see VideoOverrideConfig.
	Overrides map[string]VideoOverrideConfig `toml:"overrides"`
}

// VideoOverrideConfig adjusts video settings for canonical source codec
// family keys (hevc, h264, av1, ...). Absent fields inherit base video
// settings; ffmpeg_args append to the base args.
type VideoOverrideConfig struct {
	// Override output codec for matching sources; omit to inherit.
	Codec *string `toml:"codec"`
	// Override encoder backend for matching sources; omit to inherit.
	Accelerator *string `toml:"accelerator"`
	// Override encoder preset for matching sources; omit to inherit.
	Preset *string `toml:"preset"`
	// Override output bit depth for matching sources; omit to inherit.
	BitDepth *int `toml:"bit_depth"`
	// Override lowest CRF for matching sources; omit to inherit.
	CRFMin *int `toml:"crf_min"`
	// Override highest CRF for matching sources; omit to inherit.
	CRFMax *int `toml:"crf_max"`
	// Override search metric for matching sources; omit to inherit. Changing
	// the metric requires setting target too.
	Metric *string `toml:"metric"`
	// Override the metric target for matching sources; omit to inherit.
	Target *float64 `toml:"target"`
	// Override the savings floor for matching sources; omit to inherit.
	MinSavingsPercent *float64 `toml:"min_savings_percent"`
	// Override no-fit behavior for matching sources; omit to inherit.
	ForceEncodeOnNoFit *bool `toml:"force_encode_on_no_fit"`
	// Copy matching video instead of encoding only when explicitly needed;
	// omit to inherit.
	SkipEncode *bool `toml:"skip_encode"`
	// Append source-specific ffmpeg arguments.
	FFmpegArgs []string `toml:"ffmpeg_args"`
}

// AudioConfig declares track retention intent. It is conservative by default.
type AudioConfig struct {
	// Retain original language plus chosen tags; language tags and "orig".
	LanguagesToKeep []string `toml:"languages_to_keep"`
	// Keep commentary audio tracks.
	KeepCommentary bool `toml:"keep_commentary"`
	// Keep something when no requested audio matches; "keep_all",
	// "keep_first", or "fail_job".
	Fallback string `toml:"fallback"`
	// Treat unlabeled streams as original when metadata supplies one.
	UnknownAsOriginal bool `toml:"unknown_as_original"`
}

// SubtitleConfig declares subtitle retention intent.
type SubtitleConfig struct {
	// Retain original language plus chosen tags; language tags and "orig".
	LanguagesToKeep []string `toml:"languages_to_keep"`
	// Retain forced subtitles even when filtering.
	KeepForced bool `toml:"keep_forced"`
	// Retain SDH subtitles for accessibility.
	KeepSDH bool `toml:"keep_sdh"`
	// Keep commentary subtitle tracks.
	KeepCommentary bool `toml:"keep_commentary"`
	// Keep something when no requested subtitle matches; "keep_all",
	// "keep_first", or "fail_job".
	Fallback string `toml:"fallback"`
	// Treat unlabeled subtitles as original when metadata supplies one.
	UnknownAsOriginal bool `toml:"unknown_as_original"`
}

// ValidationConfig declares post-encode safety gates.
type ValidationConfig struct {
	// Flag duration drift beyond this tolerance without failing the job;
	// number >= 0.
	DurationToleranceSeconds float64 `toml:"duration_tolerance_seconds"`
}

// MetadataConfig declares output metadata policy.
type MetadataConfig struct {
	// Preserve or strip container metadata; "preserve" or "strip".
	Mode string `toml:"mode"`
	// Preserve, clear, or standardize stream titles; "preserve", "strip", or
	// "standardize".
	TrackTitles string `toml:"track_titles"`
}

// ModeConfig declares a preserve-or-strip policy for attachments and chapters,
// which have no per-track titles to manage.
type ModeConfig struct {
	// Preserve or strip; "preserve" or "strip".
	Mode string `toml:"mode"`
}

// LibraryConfig describes one library as the daemon runs it. Libraries live
// in the store and are edited in the web UI; this is their in-memory shape.
type LibraryConfig struct {
	// ID is the store's stable identifier for the library. Only the store sets
	// it; it is not a setting.
	ID   int64
	Name string
	// CreatedAt is when the store created the library. Together with ID it
	// identifies the stored row: a library deleted and created again gets a
	// new one, so work planned from the old row (a scan, a requeue) is told
	// apart from work meant for the new one. Only the store sets it; it is not
	// a setting.
	CreatedAt time.Time
	// Absolute root scanned for source files.
	Path string
	// FlowID is the flow every file of the library runs through.
	FlowID int64
	// Paused keeps scanning and queueing but starts no new job.
	Paused bool
	// Disabled turns off filesystem watching, scheduled and manual scanning,
	// queueing, and job execution while keeping the library and its history.
	Disabled bool
	// Override the daemon scan cadence; zero uses daemon.scan_interval.
	ScanInterval Duration
	// Prefer higher-priority libraries when work competes.
	Priority int
	// Cap active jobs from this library; 0 means no per-library cap.
	ConcurrencyLimit int
	// Arr connection used for original-language lookup; empty disables it.
	Arr string
	// Rules run top to bottom and the first match decides whether a file is
	// queued; RuleFallback ("allow" or "deny") decides when none match.
	Rules        []Rule
	RuleFallback string
	// Quiet period a file must go without changes before it is queued, when
	// no completion event (close-write, moved-in) was observed; 0 queues at
	// once.
	StableFor Duration
	// Treat each top-level entry as a package or each file on its own;
	// "auto", "directory", or "file".
	PackageMode string
	// Residue excluded from discovery and stability handling, and removable
	// when a move prunes the folders its source leaves empty. Empty uses
	// DefaultIgnorableGlobs; doublestar glob patterns.
	IgnorableGlobs []string
	// EmbedsSubtitleFiles says the library's flow holds a node that embeds
	// the subtitle files beside a video (flow.EmbedsSubtitleFiles). A scan
	// then watches those files too. It is not a setting: the daemon derives
	// it from the flow when it builds its runtime snapshot, and nothing
	// stores it.
	EmbedsSubtitleFiles bool
}

// LegacyLibraryConfig is a [libraries.NAME] table of anvil.toml. It is
// import-only: see LegacyConfig.
type LegacyLibraryConfig struct {
	Name string `toml:"-"`
	// Replace media in place or process downloader output; "media" or "download".
	Kind string `toml:"kind"`
	// Root scanned for source files; non-empty path.
	Path string `toml:"path"`
	// Named encoding policy; existing profile name.
	Profile string `toml:"profile"`
	// Override daemon scan cadence for this library; omit to use
	// daemon.scan_interval; duration > 0 when set.
	ScanInterval Duration `toml:"scan_interval"`
	// Prefer higher-priority libraries when work competes; integer.
	Priority int `toml:"priority"`
	// Limit candidates to matching paths; empty matches all; doublestar glob
	// patterns.
	Include []string `toml:"include"`
	// Skip paths before candidate discovery; doublestar glob patterns.
	Exclude []string `toml:"exclude"`
	// Record matching media as ignored; valid Go regular expressions.
	IgnoreRegex []string `toml:"ignore_regex"`
	// Cap active jobs from this library; 0 means no per-library cap;
	// integer >= 0.
	ConcurrencyLimit int `toml:"concurrency_limit"`
	// Use this Arr instance for metadata; omit to disable lookup; existing
	// arr name.
	Arr      string                `toml:"arr"`
	Media    MediaLibraryConfig    `toml:"media"`
	Download DownloadLibraryConfig `toml:"download"`
}

// ArrConfig controls external metadata lookup through an Arr instance.
type ArrConfig struct {
	Name string `toml:"-"`
	// Metadata provider kind; "radarr" or "sonarr".
	Type string `toml:"type"`
	// Provider URL used for original-language lookup; non-empty URL.
	BaseURL string `toml:"base_url"`
	// Literal credential, redacted by check-config --show. Set this or
	// api_key_file.
	APIKey string `toml:"api_key"`
	// Secret-file credential, preferred over api_key. Set this or api_key.
	APIKeyFile string `toml:"api_key_file"`
}

// MediaLibraryConfig controls in-place media-library completion behavior.
type MediaLibraryConfig struct {
	// Replace source files or publish a copy beside them; "replace" or "copy".
	ReplacementMode string `toml:"replacement_mode"`
}

// DownloadLibraryConfig controls intake and handoff behavior for completed downloads.
type DownloadLibraryConfig struct {
	// Destination watched by the importer; non-empty path for download
	// libraries.
	HandoffPath string `toml:"handoff_path"`
	// Fallback quiet period when no completion event is observed; close-write
	// and moved-in transfers enqueue after debounce; duration >= 0.
	StableFor Duration `toml:"stable_for"`
	// Treat a download as a file or directory; "auto", "directory", or "file".
	PackageMode string `toml:"package_mode"`
	// Copy for safety or move when the downloader no longer needs it; "move"
	// or "copy".
	HandoffMode string `toml:"handoff_mode"`
	// Keep the package-relative directory structure below handoff_path.
	PreserveRelativePath bool `toml:"preserve_relative_path"`
	// Delete source media only after a successful handoff.
	CleanupSourceMedia bool `toml:"cleanup_source_media"`
	// Remove empty release directories only with source cleanup.
	PruneEmptyDirs bool `toml:"prune_empty_dirs"`
	// Excluded from download-package discovery and stability handling. During
	// successful handoff source cleanup, matching paths may be deleted when
	// cleanup_source_media and prune_empty_dirs are enabled. A non-empty list
	// replaces the built-in default; doublestar glob patterns.
	IgnorableGlobs []string `toml:"ignorable_globs"`
}
