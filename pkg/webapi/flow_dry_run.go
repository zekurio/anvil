package webapi

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zekurio/anvil/pkg/audio"
	"github.com/zekurio/anvil/pkg/config"
	"github.com/zekurio/anvil/pkg/domain"
	"github.com/zekurio/anvil/pkg/ffmpeg"
	"github.com/zekurio/anvil/pkg/flow"
	"github.com/zekurio/anvil/pkg/flowstep"
	"github.com/zekurio/anvil/pkg/sidecar"
	"github.com/zekurio/anvil/pkg/subtitle"
	"github.com/zekurio/anvil/pkg/video"
)

// Placeholders the dry-run command carries for what only a real run knows.
const (
	crfPlaceholder    = "{crf}"
	outputPlaceholder = "{output}"
)

// defaultProbeTimeout bounds the probe of a dry run. A probe decodes the
// first frames of the video, which takes seconds on a slow disk, not minutes.
const defaultProbeTimeout = time.Minute

// testFlow dry-runs a draft against one real file: it probes the file,
// evaluates the graph, and builds the command the encode step would run.
// Nothing is encoded and nothing is written.
func (s *Server) testFlow(_ http.ResponseWriter, r *http.Request) (int, any, error) {
	var request FlowTestRequest
	if err := decodeBody(r, &request); err != nil {
		return fail(err)
	}
	graph := normalizeGraph(request.Graph)
	result := FlowTest{
		Check: s.flowCheck(graph), Path: []string{}, Decisions: []string{}, Plan: []string{}, Command: []string{},
		File: FileFacts{Audio: []StreamFacts{}, Subtitles: []StreamFacts{}},
	}
	target, err := s.dryRunInput(request.Path)
	if err != nil {
		return fail(err)
	}
	input := target.input
	result.File.Path = input
	// A graph with errors has no path to walk. The check says what to fix, and
	// the rest stays empty.
	if !result.Check.Valid {
		return ok(result)
	}

	timeout := s.ProbeTimeout
	if timeout <= 0 {
		timeout = defaultProbeTimeout
	}
	probeCtx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	// The probe reads the file the checks above resolved, not whatever the
	// name points at by now.
	probed, err := s.prober().Probe(probeCtx, target.resolved)
	switch {
	case r.Context().Err() != nil:
		return fail(r.Context().Err())
	case errors.Is(probeCtx.Err(), context.DeadlineExceeded):
		return fail(invalidf("path", "Probing %s took longer than %s and was stopped.", input, durationText(timeout)))
	case err != nil:
		return fail(invalidf("path", "%s", sentence(fmt.Sprintf("%s could not be probed: %v", input, err))))
	}
	probed.Path = input
	result.File = fileFacts(probed)

	// A real job asks the library's Arr connection for the original language
	// before it evaluates the flow. A dry run talks to nobody, so it evaluates
	// as a job would whose lookup found nothing.
	metadata := domain.JobMetadata{}
	// The library and the path below its root were fixed before the probe,
	// from the name the operator gave: a library edited meanwhile does not
	// change what the file is evaluated as.
	var subtitleFiles []flow.SubtitleFileFact
	if flow.ChecksSubtitleFiles(graph) {
		subtitleFiles, err = flowstep.SubtitleFileFacts(target.resolved)
		if err != nil {
			return fail(err)
		}
	}
	resolution, err := flow.Evaluate(graph, flow.Facts{
		Library: domain.LibraryName(target.library), RelativePath: target.relative, Probe: probed, Metadata: metadata, SubtitleFiles: subtitleFiles,
	})
	if err != nil {
		return fail(err)
	}
	result.Outcome = resolution.Outcome
	result.Path = resolution.Path
	result.Decisions = resolution.Decisions
	result.Plan = resolution.Plan
	if resolution.Outcome == flow.OutcomeSkip {
		return ok(result)
	}

	profile := resolution.Profile
	flowstep.DisableUnsafeStreamCleanup(profile, &metadata)
	// Set only when a kept track depends on the original language, which
	// subtitles that are all removed do not.
	if metadata.StreamCleanupDisabledReason != "" {
		result.Plan = append(result.Plan, "Original language: not looked up in a test, so every track is kept here")
	}
	// The subtitle files beside the file are read as a job reads them, each
	// by ffprobe, under a deadline of their own.
	filesCtx, cancelFiles := context.WithTimeout(r.Context(), timeout)
	defer cancelFiles()
	command, notes, err := s.dryRunCommand(filesCtx, profile, target, probed, metadata)
	if r.Context().Err() != nil {
		return fail(r.Context().Err())
	}
	if err != nil {
		// The flow is valid and resolved, but this file cannot be encoded with
		// it. That is a result of the test, not a failed request.
		result.Plan = append(result.Plan, "Encode: a job would fail here: "+err.Error())
		return ok(result)
	}
	result.Plan = append(result.Plan, notes...)
	result.Command = command
	return ok(result)
}

// dryRunTarget is the file a dry run reads and what a job would know of it.
type dryRunTarget struct {
	// input is the cleaned path the operator named, and resolved the path its
	// links lead to, which is the one probed.
	input, resolved string
	// library holds input, and relative is input's slash-separated place
	// below that library's root, as a job of the library sees it.
	library, relative string
}

// dryRunInput checks the file a dry run names.
// Only a regular file below a library root is accepted, with links resolved:
// the route makes the daemon open and decode what it is pointed at, and that
// must stay inside what the operator handed to Anvil. A link may lead
// elsewhere in the same library, and the file is then still known by the
// name the operator gave, as a scan knows it.
func (s *Server) dryRunInput(requested string) (dryRunTarget, error) {
	requested = strings.TrimSpace(requested)
	switch {
	case requested == "":
		return dryRunTarget{}, invalidf("path", "Choose a file to test the flow against.")
	case !filepath.IsAbs(requested):
		return dryRunTarget{}, invalidf("path", "The path must be absolute, such as /srv/media/film.mkv.")
	}
	input := filepath.Clean(requested)
	outside := invalidf("path", "%s is not inside a library. A flow can only be tested against a file of a configured library.", input)
	libraries := s.Config().Libraries
	// Asked before the filesystem is asked about the path: one outside every
	// library gets one answer whether it exists or not, so the route does not
	// tell what else is on the machine. A root may be spelled either way.
	library, relative, named := libraryNaming(libraries, input)
	if !named {
		return dryRunTarget{}, outside
	}
	resolved, err := filepath.EvalSymlinks(input)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return dryRunTarget{}, invalidf("path", "%s does not exist.", input)
	case errors.Is(err, fs.ErrPermission):
		return dryRunTarget{}, invalidf("path", "The daemon is not allowed to read %s.", input)
	case err != nil:
		return dryRunTarget{}, invalidf("path", "%s", sentence(fmt.Sprintf("%s cannot be read: %v", input, err)))
	}
	if holder, inside := libraryHolding(libraries, resolved); !inside || holder != library {
		return dryRunTarget{}, outside
	}
	info, err := os.Stat(resolved)
	switch {
	case err != nil:
		return dryRunTarget{}, invalidf("path", "%s", sentence(fmt.Sprintf("%s cannot be read: %v", input, err)))
	case !info.Mode().IsRegular():
		return dryRunTarget{}, invalidf("path", "%s is not a file.", input)
	}
	return dryRunTarget{input: input, resolved: resolved, library: library, relative: relative}, nil
}

// libraryNaming finds the library whose root a clean, unresolved path names
// a place below, and that place, slash-separated. The root may be spelled as
// configured or with its links resolved.
func libraryNaming(libraries map[string]config.LibraryConfig, input string) (name, relative string, inside bool) {
	for name, library := range libraries {
		roots := []string{filepath.Clean(library.Path)}
		if resolved, err := filepath.EvalSymlinks(library.Path); err == nil {
			roots = append(roots, resolved)
		}
		for _, root := range roots {
			if !below(root, input) {
				continue
			}
			if relative, err := filepath.Rel(root, input); err == nil {
				return name, filepath.ToSlash(relative), true
			}
		}
	}
	return "", "", false
}

// libraryHolding finds the library whose resolved root holds a resolved
// path. Library folders never nest (config.LibraryPathConflicts), so at most
// one does.
func libraryHolding(libraries map[string]config.LibraryConfig, resolved string) (name string, inside bool) {
	for name, library := range libraries {
		root, err := filepath.EvalSymlinks(library.Path)
		if err == nil && below(root, resolved) {
			return name, true
		}
	}
	return "", false
}

// below reports whether path lies strictly below root. Both are clean.
func below(root, path string) bool {
	relative, err := filepath.Rel(root, path)
	return err == nil && relative != "." && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

// dryRunCommand builds the ffmpeg argument list the encode step would run for
// the profile, the way the pipeline builds it: the audio and subtitle steps
// select tracks, then the encode step plans. What only a run can know is left
// as a placeholder, and the notes say which parts those are.
func (s *Server) dryRunCommand(ctx context.Context, profile domain.Profile, target dryRunTarget, probed domain.ProbeResult, metadata domain.JobMetadata) (command, notes []string, err error) {
	daemon := s.Config().Daemon
	source, hasVideo := domain.PrimaryVideoStream(probed.Streams)
	// The flow step refuses an encoder this host cannot run before any other
	// step starts, and so does a dry run, with the same words.
	if s.EncoderCapabilities != nil && hasVideo {
		settings := domain.EffectiveVideoProfile(profile, metadata, source.Codec)
		copyVideo, _ := ffmpeg.VideoCopyState(settings, source, nil)
		capabilities := s.EncoderCapabilities()
		if !copyVideo && capabilities.RenderDevice == daemon.RenderDevice {
			encoder := video.ResolveEncoder(settings.Codec, settings.Accelerator)
			if reason := capabilities.Unavailable(encoder, video.NormalizeBitDepth(settings.BitDepth)); reason != "" {
				return nil, nil, fmt.Errorf("encoder %s is unavailable on this host: %s", encoder, reason)
			}
		}
	}
	audioSelection, err := audio.Selector{}.Select(&probed, profile.Audio, metadata)
	if err != nil {
		return nil, nil, fmt.Errorf("audio: %w", err)
	}
	// The files are looked for beside the file the checks resolved, which
	// lies inside the library, and only regular files are read.
	var files sidecar.Selection
	if profile.Subtitles.Files.Embed {
		files, err = s.SubtitleFiles.Select(ctx, profile.Subtitles.Files, target.resolved, &probed)
		if err != nil {
			return nil, nil, fmt.Errorf("subtitle files: %w", err)
		}
	}
	subtitleSelection, err := subtitle.Selector{}.Select(&probed, profile.Subtitles, metadata, files)
	if err != nil {
		return nil, nil, fmt.Errorf("subtitles: %w", err)
	}
	for _, decision := range files.Decisions {
		notes = append(notes, fmt.Sprintf("Subtitle file: %s — %s", decision.Name, decision.Outcome()))
	}
	// The thread count is the share the scheduler gives a job when every
	// worker is busy; a job that starts on an idle daemon may get more.
	threads := daemon.MaxThreadsPerJob
	if threads <= 0 && daemon.TotalThreads > 0 {
		threads = 1 + (daemon.TotalThreads-1)/max(daemon.WorkerCount, 1)
	}
	plan, err := ffmpeg.BuildPlanFromRequest(ffmpeg.BuildPlanRequest{
		Profile:      profile,
		RenderDevice: daemon.RenderDevice,
		InputPath:    target.input,
		OutputPath:   outputPlaceholder,
		Resources:    domain.ResourceAllocation{Threads: threads},
		Audio:        &audioSelection,
		Subtitles:    &subtitleSelection,
		Metadata:     metadata,
		Probe:        &probed,
	})
	if err != nil {
		return nil, nil, err
	}
	command = ffmpeg.Args(plan)
	switch {
	case plan.VideoCopy && !profile.Video.SkipEncode:
		notes = append(notes, "Video: copied after all, because "+plan.VideoCopyReason)
	case plan.VideoCopy:
	case !hasVideo && plan.QualityMode != domain.VideoQualityFixed:
		// Audio alone, or only cover art: the quality search has nothing to
		// sample and fails the job, with these words.
		return nil, nil, errors.New("search input has no video stream; copy the video or skip files without one in the flow")
	case !hasVideo:
		notes = append(notes, "Video: the file has none, so nothing is encoded")
	default:
		if plan.QualityMode != domain.VideoQualityFixed {
			replaceQuality(command)
			notes = append(notes, fmt.Sprintf("CRF: found by the quality search when the job runs, shown as %s", crfPlaceholder))
		}
		if !profile.Crop.Disabled {
			notes = append(notes, "Crop: detected when the job runs, not shown in the command")
		}
	}
	return command, notes, nil
}

// replaceQuality swaps the value of every quality option of the video encoder
// for the placeholder. Which option carries it depends on the encoder family;
// see pkg/ffmpeg.
func replaceQuality(command []string) {
	for index := 0; index+1 < len(command); index++ {
		switch command[index] {
		case "-crf", "-global_quality", "-qp_i", "-qp_p", "-qp_b":
			command[index+1] = crfPlaceholder
			index++
		}
	}
}
