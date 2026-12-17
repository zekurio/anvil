package control

import (
	"encoding/json"
	"time"

	"github.com/zekurio/anvil/pkg/domain"
)

// JobShowRequest names one job by id or slug. It is deliberately a single
// reference: the detail report is the "what exactly happened to this file"
// view, and a multi-job variant of it is a listing, which job.list already is.
type JobShowRequest struct {
	Reference string `json:"reference"`
}

// JobShowResponse is the full recorded history of a job. Its JSON shape is the
// contract `anvilctl show --json` publishes.
type JobShowResponse struct {
	APIVersion       string                  `json:"api_version"`
	ServerTime       time.Time               `json:"server_time"`
	Job              JobDetail               `json:"job"`
	PipelineContext  *PipelineContextDetail  `json:"pipeline_context,omitempty"`
	PublishOperation *PublishOperationDetail `json:"publish_operation,omitempty"`
	// Flow is absent until an attempt has evaluated the library's flow.
	Flow            *JobFlowDetail           `json:"flow,omitempty"`
	StreamSelection []AttemptStreamSelection `json:"stream_selection,omitempty"`
	Attempts        []AttemptDetail          `json:"attempts"`
}

type JobDetail struct {
	ID           int64      `json:"id"`
	Slug         string     `json:"slug"`
	State        string     `json:"state"`
	Library      string     `json:"library"`
	AttemptCount int        `json:"attempt_count"`
	UpdatedAt    time.Time  `json:"updated_at"`
	CreatedAt    time.Time  `json:"created_at"`
	CompletedAt  *time.Time `json:"completed_at,omitempty"`
	SourceKind   string     `json:"source_kind"`
	SourcePath   string     `json:"source_path"`
	AssetPath    string     `json:"asset_path"`
	AssetRole    string     `json:"asset_role"`
	Path         string     `json:"path"`
	LastError    string     `json:"last_error"`
	// VideoResult is as JobResponse.VideoResult.
	VideoResult string `json:"video_result,omitempty"`
}

// AttemptStreamSelection reports one stream-selection decision together with
// the attempt that produced it. It is the record that answers "did Anvil drop
// that track" after the source file is gone.
type AttemptStreamSelection struct {
	AttemptID     int64     `json:"attempt_id"`
	AttemptNumber int       `json:"attempt_number"`
	RecordedAt    time.Time `json:"recorded_at"`
	// Decision is absent when the record could not be decoded, so a reader can
	// never mistake an unreadable decision for one that dropped nothing.
	Decision      *domain.StreamSelectionDecision `json:"decision,omitempty"`
	DecisionError string                          `json:"decision_error,omitempty"`
}

type PublishOperationDetail struct {
	Kind               string               `json:"kind"`
	Mode               string               `json:"mode"`
	Stage              string               `json:"stage"`
	ArtifactPath       string               `json:"artifact_path"`
	DestinationPath    string               `json:"destination_path"`
	CleanupSourcePath  string               `json:"cleanup_source_path,omitempty"`
	CleanupEntries     []CleanupEntryDetail `json:"cleanup_entries,omitempty"`
	CleanupDirectories []string             `json:"cleanup_directories,omitempty"`
	// CleanupSubtitleFiles lists the subtitle files the result holds as
	// tracks, which the operation deletes once the result is published.
	CleanupSubtitleFiles []string  `json:"cleanup_subtitle_files,omitempty"`
	BackupPath           string    `json:"backup_path,omitempty"`
	ArtifactSizeBytes    int64     `json:"artifact_size_bytes"`
	DigestAlgorithm      string    `json:"digest_algorithm,omitempty"`
	ConflictDescription  string    `json:"conflict_description,omitempty"`
	UpdatedAt            time.Time `json:"updated_at"`
}

// CleanupEntryDetail identifies package residue the publish journal will
// remove after publication.
type CleanupEntryDetail struct {
	Path      string `json:"path"`
	SizeBytes int64  `json:"size_bytes"`
}

type AttemptDetail struct {
	ID         int64                `json:"id"`
	Number     int                  `json:"number"`
	State      string               `json:"state"`
	WorkerID   string               `json:"worker_id"`
	StartedAt  time.Time            `json:"started_at"`
	FinishedAt *time.Time           `json:"finished_at,omitempty"`
	Error      string               `json:"error"`
	Events     []AttemptEventDetail `json:"events"`
}

type AttemptEventDetail struct {
	ID              int64                           `json:"id"`
	AttemptID       int64                           `json:"attempt_id"`
	CreatedAt       time.Time                       `json:"created_at"`
	Type            string                          `json:"type"`
	Name            string                          `json:"name"`
	Message         string                          `json:"message"`
	Payload         *EventPayload                   `json:"payload,omitempty"`
	ProcessOutput   *ProcessOutputDetail            `json:"process_output,omitempty"`
	StreamSelection *domain.StreamSelectionDecision `json:"stream_selection,omitempty"`
	PayloadError    string                          `json:"payload_error,omitempty"`
}

type EventPayload struct {
	Kind        string          `json:"kind"`
	SizeBytes   int             `json:"size_bytes"`
	JSON        json.RawMessage `json:"json,omitempty"`
	Text        string          `json:"text,omitempty"`
	BytesBase64 string          `json:"bytes_base64,omitempty"`
}

type ProcessOutputDetail struct {
	Step           string   `json:"step"`
	Command        []string `json:"command"`
	ExitCode       int      `json:"exit_code"`
	DurationMillis int64    `json:"duration_ms"`
	StdoutPath     string   `json:"stdout_path"`
	StderrPath     string   `json:"stderr_path"`
	StdoutBytes    int      `json:"stdout_bytes"`
	StderrBytes    int      `json:"stderr_bytes"`
	Error          string   `json:"error"`
}

type PipelineContextDetail struct {
	Version                 int     `json:"version"`
	CropEvaluated           bool    `json:"crop_evaluated,omitempty"`
	CropCandidateFilter     string  `json:"crop_candidate_filter,omitempty"`
	CropFilter              string  `json:"crop_filter,omitempty"`
	CropRejectionReason     string  `json:"crop_rejection_reason,omitempty"`
	CropNoOp                bool    `json:"crop_no_op,omitempty"`
	CropSourceWidth         int     `json:"crop_source_width,omitempty"`
	CropSourceHeight        int     `json:"crop_source_height,omitempty"`
	CropOutputWidth         int     `json:"crop_output_width,omitempty"`
	CropOutputHeight        int     `json:"crop_output_height,omitempty"`
	CropRetainedAreaPercent float64 `json:"crop_retained_area_percent,omitempty"`
	// QualityMode is "fixed" when the flow set the CRF and nothing was
	// measured; SearchCRF is then that CRF and the scores are absent. It is
	// empty when the CRF came from a quality search.
	QualityMode      string  `json:"quality_mode,omitempty"`
	SearchCRF        int     `json:"search_crf,omitempty"`
	SearchMetric     string  `json:"search_metric,omitempty"`
	SearchVMAF       float64 `json:"search_vmaf,omitempty"`
	SearchXPSNR      float64 `json:"search_xpsnr,omitempty"`
	SearchSkipReason string  `json:"search_skip_reason,omitempty"`
}
