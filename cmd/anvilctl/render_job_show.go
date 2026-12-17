package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/zekurio/anvil/internal/textout"
	"github.com/zekurio/anvil/pkg/control"
	"github.com/zekurio/anvil/pkg/domain"
)

// writeJobShow renders the full recorded history of one job. It is the
// post-mortem view, so it prints unreadable records as unreadable instead of
// dropping them: an omitted decision reads as "nothing was dropped", which is a
// different and much worse answer.
func writeJobShow(out io.Writer, report control.JobShowResponse) error {
	return textout.WriteReport(out, func(w *textout.Writer) {
		job := report.Job
		w.Heading(fmt.Sprintf("Job #%d  %s", job.ID, job.Slug))
		w.Printf("  %s  ·  %s  ·  %d attempts\n", w.State(job.State), job.Library, job.AttemptCount)
		w.Printf("  Updated: %s\n", formatTime(job.UpdatedAt))
		w.Printf("  Source path: %s\n", textout.OrNone(job.SourcePath))
		w.Printf("  Asset path: %s\n", textout.OrNone(job.AssetPath))
		w.Printf("  Path: %s\n", textout.OrNone(job.Path))
		w.Printf("  Last error: %s\n", textout.OrNone(job.LastError))

		if report.Flow != nil {
			writeJobFlow(w, *report.Flow)
		}
		if report.PipelineContext != nil {
			writePipelineContext(w, *report.PipelineContext)
		}
		if report.PublishOperation != nil {
			operation := report.PublishOperation
			w.Println()
			w.Heading("Publish operation")
			w.Printf("  Kind: %s\n", operation.Kind)
			w.Printf("  Mode: %s\n", operation.Mode)
			w.Printf("  Stage: %s\n", operation.Stage)
			w.Printf("  Artifact: %s\n", operation.ArtifactPath)
			w.Printf("  Destination: %s\n", operation.DestinationPath)
			w.Printf("  Cleanup source: %s\n", textout.OrNone(operation.CleanupSourcePath))
			if len(operation.CleanupEntries) > 0 {
				w.Printf("  Cleanup entries:\n")
				for _, entry := range operation.CleanupEntries {
					w.Printf("    %s (%d bytes)\n", textout.OrNone(entry.Path), entry.SizeBytes)
				}
			}
			if len(operation.CleanupDirectories) > 0 {
				w.Printf("  Cleanup directories:\n")
				for _, directory := range operation.CleanupDirectories {
					w.Printf("    %s\n", textout.OrNone(directory))
				}
			}
			if len(operation.CleanupSubtitleFiles) > 0 {
				w.Printf("  Cleanup subtitle files:\n")
				for _, file := range operation.CleanupSubtitleFiles {
					w.Printf("    %s\n", textout.OrNone(file))
				}
			}
			w.Printf("  Backup: %s\n", textout.OrNone(operation.BackupPath))
			w.Field("Artifact size", textout.Bytes(operation.ArtifactSizeBytes))
			w.Printf("  Digest: %s\n", textout.OrNone(strings.TrimSpace(operation.DigestAlgorithm)))
			w.Printf("  Conflict: %s\n", textout.OrNone(operation.ConflictDescription))
			w.Printf("  Updated: %s\n", formatTime(operation.UpdatedAt))
		}

		if len(report.StreamSelection) > 0 {
			w.Printf("\nStream selection (attempt %d):\n", report.StreamSelection[0].AttemptNumber)
			for _, selection := range report.StreamSelection {
				if selection.Decision == nil {
					w.Printf("  unreadable: %s\n", selection.DecisionError)
					continue
				}
				writeStreamSelection(w, "  ", *selection.Decision)
			}
		}

		if len(report.Attempts) == 0 {
			w.Printf("\nAttempts: none\n")
			return
		}
		w.Println()
		w.Heading("Attempts")
		for _, attempt := range report.Attempts {
			w.Println()
			w.Heading(fmt.Sprintf("  Attempt %d  %s", attempt.Number, w.State(attempt.State)))
			w.Printf("    Worker: %s\n", textout.OrNone(attempt.WorkerID))
			w.Printf("    Started: %s\n", formatTime(attempt.StartedAt))
			w.Printf("    Finished: %s\n", formatTimePtr(attempt.FinishedAt))
			w.Printf("    Error: %s\n", textout.OrNone(attempt.Error))

			if len(attempt.Events) == 0 {
				w.Printf("    Events: none\n")
				continue
			}
			w.Printf("    Events:\n")
			for _, event := range attempt.Events {
				w.Printf("      [%d] %s type=%s name=%s message=%q\n",
					event.ID, formatTime(event.CreatedAt), event.Type, event.Name, event.Message)
				if event.PayloadError != "" {
					w.Printf("        payload_error: %s\n", event.PayloadError)
				}
				switch {
				case event.ProcessOutput != nil:
					writeProcessOutput(w, "        ", *event.ProcessOutput)
				case event.StreamSelection != nil:
					writeStreamSelection(w, "        ", *event.StreamSelection)
				case event.Payload != nil:
					w.Printf("        payload: %s\n", payloadDisplay(event.Payload))
				}
			}
		}
	})
}

// writeJobFlow says which flow the job ran and what it made of the file. The
// path is the answer to "why was this encoded like that", and for a skipped
// job the last decision is the answer to "why was this left alone".
func writeJobFlow(w *textout.Writer, resolved control.JobFlowDetail) {
	w.Println()
	w.Heading(fmt.Sprintf("Flow (attempt %d)", resolved.AttemptNumber))
	w.Printf("  Flow: %s (revision %d)\n", textout.OrNone(resolved.FlowName), resolved.Revision)
	w.Printf("  Outcome: %s\n", textout.OrNone(resolved.Outcome))
	w.Printf("  Path: %s\n", textout.OrNone(strings.Join(resolved.Path, " → ")))
	for _, decision := range resolved.Decisions {
		w.Printf("  Decision: %s\n", decision)
	}
	for _, line := range resolved.Plan {
		w.Printf("  Plan: %s\n", line)
	}
}

func writePipelineContext(w *textout.Writer, context control.PipelineContextDetail) {
	w.Println()
	w.Heading("Saved context")
	w.Printf("  Version: %d\n", context.Version)
	if context.CropEvaluated {
		switch {
		case context.CropRejectionReason != "":
			w.Printf("  Crop candidate: %s (rejected: %s)\n", textout.OrNone(context.CropCandidateFilter), context.CropRejectionReason)
			w.Printf("  Crop applied: none\n")
		case context.CropNoOp:
			w.Printf("  Crop candidate: %s (full-frame no-op)\n", context.CropCandidateFilter)
		case context.CropFilter != "":
			w.Printf("  Crop candidate: %s (applied, %.2f%% retained area)\n", context.CropCandidateFilter, context.CropRetainedAreaPercent)
		default:
			w.Printf("  Crop: none detected\n")
		}
		if context.CropSourceWidth > 0 && context.CropSourceHeight > 0 && context.CropOutputWidth > 0 && context.CropOutputHeight > 0 {
			w.Printf("  Crop dimensions: %dx%d -> %dx%d\n", context.CropSourceWidth, context.CropSourceHeight, context.CropOutputWidth, context.CropOutputHeight)
		}
	}
	switch {
	case context.QualityMode == string(domain.VideoQualityFixed):
		// Nothing was searched or measured: the flow set this CRF. Calling it
		// a search result would claim a quality check that never ran.
		w.Printf("  Quality: fixed CRF %d (set by the flow, no search)\n", context.SearchCRF)
	case context.SearchSkipReason != "":
		w.Printf("  Search: skipped video encode (%s)\n", context.SearchSkipReason)
	case context.SearchMetric != "" || context.SearchCRF > 0:
		w.Printf("  Search: CRF %d", context.SearchCRF)
		// XPSNR scores can be zero or negative, so the metric label — not
		// the value — decides which score is shown. A missing metric means
		// the checkpoint predates XPSNR support and only VMAF can be present.
		if context.SearchMetric == string(domain.QualityMetricXPSNR) {
			w.Printf(" XPSNR %.2f", context.SearchXPSNR)
		} else if context.SearchVMAF > 0 {
			w.Printf(" VMAF %.2f", context.SearchVMAF)
		}
		w.Printf("\n")
	}
}

func writeStreamSelection(w *textout.Writer, indent string, decision domain.StreamSelectionDecision) {
	w.Printf("%s%s streams: rule=%s\n", indent, textout.OrNone(string(decision.Kind)), textout.OrNone(string(decision.Rule)))
	w.Printf("%s  original language: %s\n", indent, textout.OrNone(decision.OriginalLanguage))
	w.Printf("%s  requested: %s\n", indent, formatLanguages(decision.RequestedLanguages))
	w.Printf("%s  resolved: %s\n", indent, formatLanguages(decision.ResolvedLanguages))
	if len(decision.MissingLanguages) > 0 {
		w.Printf("%s  missing from source: %s\n", indent, formatLanguages(decision.MissingLanguages))
	}
	if decision.CleanupDisabledReason != "" {
		w.Printf("%s  cleanup disabled: %s\n", indent, decision.CleanupDisabledReason)
	}
	w.Printf("%s  kept: %s\n", indent, formatIndexes(decision.KeptIndexes()))
	w.Printf("%s  dropped: %s\n", indent, formatIndexes(decision.DroppedIndexes()))
	for _, stream := range decision.Streams {
		state := "dropped"
		if stream.Kept {
			state = "kept"
		}
		w.Printf("%s  [%d] %s %s %s %s (%s)\n",
			indent, stream.Index, textout.OrNone(stream.Language), textout.OrNone(stream.Codec),
			strconv.Quote(stream.Title), state, stream.Reason)
	}
	for _, file := range decision.Files {
		w.Printf("%s  file %s %s: %s\n", indent, strconv.Quote(file.Name), textout.OrNone(file.Language), file.Outcome())
	}
}

func formatLanguages(values []string) string {
	if len(values) == 0 {
		return "<none>"
	}
	return strings.Join(values, ", ")
}

func formatIndexes(values []int) string {
	if len(values) == 0 {
		return "<none>"
	}
	formatted := make([]string, 0, len(values))
	for _, value := range values {
		formatted = append(formatted, strconv.Itoa(value))
	}
	return strings.Join(formatted, ", ")
}

func writeProcessOutput(w *textout.Writer, indent string, output control.ProcessOutputDetail) {
	w.Printf("%sprocess output:\n", indent)
	w.Printf("%s  step: %s\n", indent, textout.OrNone(output.Step))
	w.Printf("%s  command: %s\n", indent, formatCommand(output.Command))
	w.Printf("%s  exit_code: %d\n", indent, output.ExitCode)
	w.Printf("%s  duration: %s\n", indent, formatDurationMillis(output.DurationMillis))
	w.Printf("%s  stdout: %s\n", indent, formatLogPath(output.StdoutPath, output.StdoutBytes))
	w.Printf("%s  stderr: %s\n", indent, formatLogPath(output.StderrPath, output.StderrBytes))
	if output.Error != "" {
		w.Printf("%s  error: %s\n", indent, output.Error)
	}
}

func payloadDisplay(payload *control.EventPayload) string {
	if payload == nil {
		return "<none>"
	}
	switch payload.Kind {
	case "json":
		return string(payload.JSON)
	case "text":
		return strconv.QuoteToASCII(payload.Text)
	case "bytes":
		return "base64:" + payload.BytesBase64
	default:
		return fmt.Sprintf("<%s payload: %d bytes>", payload.Kind, payload.SizeBytes)
	}
}

func formatCommand(command []string) string {
	if len(command) == 0 {
		return "[]"
	}
	data, err := json.Marshal(command)
	if err != nil {
		return fmt.Sprintf("%q", command)
	}
	return string(data)
}

func formatDurationMillis(ms int64) string {
	if ms == 0 {
		return "0ms"
	}
	return fmt.Sprintf("%s (%dms)", time.Duration(ms)*time.Millisecond, ms)
}

func formatLogPath(path string, byteCount int) string {
	return fmt.Sprintf("%s (%d bytes)", textout.OrNone(path), byteCount)
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return "<none>"
	}
	return t.Format(time.RFC3339Nano)
}

func formatTimePtr(t *time.Time) string {
	if t == nil {
		return "<none>"
	}
	return formatTime(*t)
}
