package domain

import (
	"fmt"
	"slices"
	"time"
)

type JobState string

const (
	JobStatePending    JobState = "pending"
	JobStateLeased     JobState = "leased"
	JobStateRunning    JobState = "running"
	JobStateValidating JobState = "validating"
	JobStateReplacing  JobState = "replacing"
	JobStateComplete   JobState = "complete"
	JobStateFailed     JobState = "failed"
	JobStateRetrying   JobState = "retrying"
	JobStateSkipped    JobState = "skipped"
	JobStateCanceled   JobState = "canceled"
)

// jobStates lists every persisted job state in lifecycle order.
var jobStates = []JobState{
	JobStatePending, JobStateLeased, JobStateRunning, JobStateValidating,
	JobStateReplacing, JobStateComplete, JobStateFailed, JobStateRetrying,
	JobStateSkipped, JobStateCanceled,
}

// JobStates lists every persisted job state in lifecycle order.
func JobStates() []JobState {
	return slices.Clone(jobStates)
}

func ValidJobState(state JobState) bool {
	return slices.Contains(jobStates, state)
}

type Job struct {
	ID              JobID
	Slug            string
	SourceID        MediaSourceID
	AssetID         MediaAssetID
	LibraryName     LibraryName
	Priority        int
	State           JobState
	LeaseOwner      string
	LeaseDeadline   *time.Time
	HeartbeatAt     *time.Time
	AttemptCount    int
	LastError       string
	InputSizeBytes  int64
	OutputSizeBytes int64
	CreatedAt       time.Time
	UpdatedAt       time.Time
	CompletedAt     *time.Time
	// Forced is set on a job an operator asked for by requeueing the file.
	// It runs even when the input is a file anvil already produced, which
	// every other job skips.
	Forced bool
	// VideoResult is what the completed job did with the video, empty until
	// it completes and for a job that completed before it was recorded.
	VideoResult VideoResult
}

func (j Job) Label() string {
	if j.Slug != "" {
		return j.Slug
	}
	return fmt.Sprintf("job-%d", j.ID)
}

// JobPipelineContextVersion invalidates checkpoints whose shape or meaning
// changed. Version 6 added Dolby Vision and HDR10 static metadata to probe
// results; an older probe checkpoint would hide a profile 5 source. Version 7
// added the per-track output plan to audio selections, the keep_all rule for
// profiles without languages, and the fixed-CRF and crop-disabled results; an
// older audio checkpoint would copy tracks the profile re-encodes. Version 8
// came with flows: the profile is no longer known before the pipeline runs, so
// the checkpoint is keyed on what the library's flow means (FlowFingerprint)
// and ResolvedProfileJSON turned from part of that key into the record of the
// profile the audio, crop, and search results were computed under.
const JobPipelineContextVersion = 8

type JobPipelineContext struct {
	Version             int             `json:"version"`
	InputPath           string          `json:"input_path"`
	SourceFingerprint   FileFingerprint `json:"source_fingerprint"`
	AssetFingerprint    FileFingerprint `json:"asset_fingerprint"`
	InitialMetadata     JobMetadata     `json:"initial_metadata"`
	ResolvedLibraryJSON string          `json:"resolved_library_json"`
	// FlowFingerprint is the SHA-256 of the canonical form of the flow the
	// checkpoint was built under.
	FlowFingerprint string `json:"flow_fingerprint"`
	// ResolvedProfileJSON is the effective profile, without its name, that
	// Audio, Crop, and Search were computed under. It is empty until the flow
	// step has run.
	ResolvedProfileJSON string          `json:"resolved_profile_json"`
	Metadata            JobMetadata     `json:"metadata"`
	Probe               *ProbeResult    `json:"probe,omitempty"`
	Audio               *AudioSelection `json:"audio,omitempty"`
	Crop                *CropResult     `json:"crop,omitempty"`
	Search              *SearchResult   `json:"search,omitempty"`
}

func (s JobState) Terminal() bool {
	switch s {
	case JobStateComplete, JobStateFailed, JobStateSkipped, JobStateCanceled:
		return true
	default:
		return false
	}
}

// Cancelable reports whether an operator cancel request still has work to do.
// Terminal states are not cancelable so that cancellation stays idempotent.
func (s JobState) Cancelable() bool {
	return ValidJobState(s) && !s.Terminal()
}

// jobTransitions lists every state reachable from a given state. States absent
// from the map are terminal: nothing but re-asserting themselves is allowed.
var jobTransitions = map[JobState][]JobState{
	JobStatePending:    {JobStateLeased, JobStateSkipped, JobStateCanceled},
	JobStateLeased:     {JobStateRunning, JobStateFailed, JobStateRetrying, JobStateSkipped, JobStateCanceled},
	JobStateRunning:    {JobStateValidating, JobStateFailed, JobStateRetrying, JobStateSkipped, JobStateCanceled},
	JobStateValidating: {JobStateReplacing, JobStateComplete, JobStateFailed, JobStateRetrying, JobStateSkipped, JobStateCanceled},
	JobStateReplacing:  {JobStateComplete, JobStateFailed, JobStateRetrying, JobStateSkipped, JobStateCanceled},
	JobStateFailed:     {JobStateRetrying},
	JobStateRetrying:   {JobStatePending, JobStateFailed, JobStateSkipped, JobStateCanceled},
}

func CanTransitionJob(from, to JobState) bool {
	if from == to {
		return true
	}
	return slices.Contains(jobTransitions[from], to)
}

type AttemptState string

const (
	AttemptStateRunning   AttemptState = "running"
	AttemptStateSucceeded AttemptState = "succeeded"
	AttemptStateFailed    AttemptState = "failed"
	AttemptStateCanceled  AttemptState = "canceled"
)

type Attempt struct {
	ID              AttemptID
	JobID           JobID
	Number          int
	WorkerID        string
	State           AttemptState
	ResolvedLibrary []byte
	ResolvedFlow    []byte
	ResolvedProfile []byte
	StartedAt       time.Time
	FinishedAt      *time.Time
	Error           string
}

type ResourceAllocation struct {
	WorkerID string
	Threads  int
}

type AttemptEventType string

const (
	AttemptEventBlockStarted  AttemptEventType = "block_started"
	AttemptEventBlockFinished AttemptEventType = "block_finished"
	AttemptEventBlockFailed   AttemptEventType = "block_failed"
	AttemptEventArtifact      AttemptEventType = "artifact"
)

type AttemptEvent struct {
	ID        AttemptEventID
	AttemptID AttemptID
	Type      AttemptEventType
	Name      string
	Message   string
	Payload   []byte
	CreatedAt time.Time
}
