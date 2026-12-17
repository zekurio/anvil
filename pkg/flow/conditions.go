package flow

import (
	"fmt"
	"slices"
	"strings"

	"github.com/zekurio/anvil/pkg/config"
	"github.com/zekurio/anvil/pkg/domain"
	"github.com/zekurio/anvil/pkg/language"
)

// conditionOutputs are the ports of every condition node: port 0 is taken
// when the test holds, port 1 when it does not.
func conditionOutputs() []string {
	return []string{"true", "false"}
}

func comparisonField(first, firstLabel, second, secondLabel string) Field {
	return Field{
		Key:       "op",
		Label:     "Compare",
		Type:      FieldEnum,
		Default:   first,
		Choices:   []Choice{{Value: first, Label: firstLabel}, {Value: second, Label: secondLabel}},
		Segmented: true,
		Half:      true,
	}
}

func checkLibraryNode() nodeDef {
	return nodeDef{
		NodeType: NodeType{
			ID:          typeCheckLibrary,
			Kind:        KindCondition,
			Group:       groupInspect,
			Label:       "Check library",
			Description: "Branches on the library the file was queued from, so one flow can treat libraries differently.",
			Outputs:     conditionOutputs(),
			Sections: []Section{{Title: "Condition", Fields: []Field{{
				Key:     "libraries",
				Label:   "Libraries",
				Type:    FieldLibraryList,
				Hint:    "True when the file comes from any of these.",
				Default: []string{},
			}}}},
		},
		// No library is valid, as a fresh node is, but sends every file down
		// the false branch.
		warn: func(o options) []optionProblem {
			return requireEntries(o, "libraries", "Choose at least one library, or every file takes the false branch.")
		},
		summary: func(o options) string {
			return "library in " + listOr(o.list("libraries"), "nothing")
		},
		test: func(o options, facts Facts) (bool, string) {
			if facts.Library == "" {
				return false, "library is unknown"
			}
			return slices.Contains(o.list("libraries"), string(facts.Library)), "library is " + string(facts.Library)
		},
	}
}

// Libraries returns the library names a check.library node tests for, and
// false for any other node or one whose options do not decode. The flow
// itself cannot know which libraries exist; the web API warns about a name
// that is not one of them.
func (n Node) Libraries() ([]string, bool) {
	if n.Type != typeCheckLibrary {
		return nil, false
	}
	decoded, problems := decodeOptions(nodeDefsByID[typeCheckLibrary], n.Options)
	if len(problems) != 0 {
		return nil, false
	}
	return decoded.list("libraries"), true
}

// RenameLibrary returns a copy of g with oldName replaced by newName in every
// check.library node, and reports whether any node changed. The resulting list
// stays sorted and deduplicated, as FieldLibraryList decodes it.
func RenameLibrary(g Graph, oldName, newName string) (Graph, bool) {
	if oldName == "" || newName == "" || oldName == newName {
		return g, false
	}
	changed := false
	nodes := make([]Node, len(g.Nodes))
	copy(nodes, g.Nodes)
	for i, node := range nodes {
		names, ok := node.Libraries()
		if !ok || !slices.Contains(names, oldName) {
			continue
		}
		updated := make([]string, 0, len(names))
		for _, name := range names {
			if name == oldName {
				updated = append(updated, newName)
			} else {
				updated = append(updated, name)
			}
		}
		slices.Sort(updated)
		updated = slices.Compact(updated)
		opts := make(map[string]any, len(node.Options))
		for k, v := range node.Options {
			opts[k] = v
		}
		opts["libraries"] = updated
		nodes[i].Options = opts
		changed = true
	}
	if !changed {
		return g, false
	}
	g.Nodes = nodes
	return g, true
}

func checkPathNode() nodeDef {
	return nodeDef{
		NodeType: NodeType{
			ID:          typeCheckPath,
			Kind:        KindCondition,
			Group:       groupInspect,
			Label:       "Check path",
			Description: "Branches on where the file lies inside its library.",
			Outputs:     conditionOutputs(),
			// Not tokens: a glob may hold a comma in braces, as in
			// "*.{mkv,mp4}".
			Sections: []Section{{Title: "Condition", Fields: []Field{{
				Key:         "globs",
				Label:       "Paths",
				Type:        FieldStringList,
				Hint:        "Globs on the path below the library root. One without a slash also matches the file name. True when any matches.",
				Default:     []string{"Anime/**"},
				Mono:        true,
				Placeholder: "**/Season 01/*",
			}}}},
		},
		check: func(o options) []optionProblem {
			if problems := requireEntries(o, "globs", "Add at least one glob."); problems != nil {
				return problems
			}
			for _, glob := range o.list("globs") {
				if message := config.GlobProblem(glob); message != "" {
					return []optionProblem{{Field: "globs", Message: sentence(message)}}
				}
			}
			return nil
		},
		summary: func(o options) string {
			return "path matches " + listOr(o.list("globs"), "nothing")
		},
		test: func(o options, facts Facts) (bool, string) {
			if facts.RelativePath == "" {
				return false, "path is unknown"
			}
			reason := "path is " + facts.RelativePath
			for _, glob := range o.list("globs") {
				// check has rejected an invalid glob, so err is never set.
				if matched, err := config.GlobMatches(strings.TrimSpace(glob), facts.RelativePath); err == nil && matched {
					return true, reason
				}
			}
			return false, reason
		},
	}
}

func checkVideoCodecNode() nodeDef {
	return nodeDef{
		NodeType: NodeType{
			ID:          typeCheckVideoCodec,
			Kind:        KindCondition,
			Group:       groupInspect,
			Label:       "Check video codec",
			Description: "Branches on the codec of the main video stream.",
			Outputs:     conditionOutputs(),
			// The list is free-form rather than a fixed set of choices: a
			// condition has to be able to name any codec ffprobe reports, or
			// a file in a codec nobody listed here could not be told apart
			// from the ones a flow re-encodes.
			Sections: []Section{{Title: "Condition", Fields: []Field{{
				Key:         "codecs",
				Label:       "Video codecs",
				Type:        FieldStringList,
				Tokens:      true,
				Hint:        "ffprobe names, such as h264, hevc, av1 or vp9. True when the video uses any of them.",
				Default:     []string{"av1"},
				Mono:        true,
				Placeholder: "hevc",
			}}}},
		},
		check: func(o options) []optionProblem {
			if problems := requireEntries(o, "codecs", "Add at least one codec."); problems != nil {
				return problems
			}
			return blankEntries(o, "codecs")
		},
		summary: func(o options) string {
			return "video.codec in " + listOr(codecFamilies(o.list("codecs")), "nothing")
		},
		test: func(o options, facts Facts) (bool, string) {
			stream, ok := domain.PrimaryVideoStream(facts.Probe.Streams)
			if !ok {
				return false, "no video stream"
			}
			family := codecFamily(stream.Codec)
			if family == "" {
				return false, "video codec is unknown"
			}
			return slices.Contains(codecFamilies(o.list("codecs")), family), "video codec is " + family
		},
	}
}

func checkResolutionNode() nodeDef {
	tiers := make([]Choice, 0, len(resolutionTiers))
	for _, tier := range resolutionTiers {
		tiers = append(tiers, Choice{Value: tier.name, Label: tier.name})
	}
	return nodeDef{
		NodeType: NodeType{
			ID:          typeCheckResolution,
			Kind:        KindCondition,
			Group:       groupInspect,
			Label:       "Check resolution",
			Description: "Branches on the resolution class of the main video stream.",
			Outputs:     conditionOutputs(),
			Sections: []Section{{Title: "Condition", Fields: []Field{
				comparisonField("at_least", "At least", "at_most", "At most"),
				{
					Key:     "resolution",
					Label:   "Resolution",
					Type:    FieldEnum,
					Hint:    "A frame reaches a class by width or by height, so 1920x800 counts as 1080p.",
					Default: "1080p",
					Choices: tiers,
					Mono:    true,
					Half:    true,
				},
			}}},
		},
		summary: func(o options) string {
			return strings.ReplaceAll(o.text("op"), "_", " ") + " " + o.text("resolution")
		},
		test: func(o options, facts Facts) (bool, string) {
			stream, ok := domain.PrimaryVideoStream(facts.Probe.Streams)
			if !ok {
				return false, "no video stream"
			}
			if stream.Width <= 0 && stream.Height <= 0 {
				return false, "video size is unknown"
			}
			rank := resolutionRank(stream.Width, stream.Height)
			class := "below 480p"
			if rank > 0 {
				class = resolutionTiers[rank-1].name
			}
			wanted := 1 + slices.IndexFunc(resolutionTiers, func(tier resolutionTier) bool {
				return tier.name == o.text("resolution")
			})
			reason := fmt.Sprintf("video is %dx%d, %s", stream.Width, stream.Height, class)
			if o.text("op") == "at_most" {
				return rank <= wanted, reason
			}
			return rank >= wanted, reason
		},
	}
}

func checkHDRNode() nodeDef {
	return nodeDef{
		NodeType: NodeType{
			ID:          typeCheckHDR,
			Kind:        KindCondition,
			Group:       groupInspect,
			Label:       "Check HDR",
			Description: "Branches on whether the main video stream is HDR, and which kind.",
			Outputs:     conditionOutputs(),
			Sections: []Section{{Title: "Condition", Fields: []Field{{
				Key:     "kinds",
				Label:   "HDR formats",
				Type:    FieldEnumList,
				Hint:    "True when the video is any of these. Dolby Vision on an HDR10 or HLG base layer counts as both.",
				Default: []string{"hdr10", "hlg", "dolby_vision"},
				Choices: []Choice{
					{Value: "hdr10", Label: "HDR10"},
					{Value: "hlg", Label: "HLG"},
					{Value: "dolby_vision", Label: "Dolby Vision"},
				},
			}}}},
		},
		check: func(o options) []optionProblem {
			return requireEntries(o, "kinds", "Choose at least one HDR format.")
		},
		summary: func(o options) string {
			return "video.hdr in " + listOr(o.list("kinds"), "nothing")
		},
		test: func(o options, facts Facts) (bool, string) {
			stream, ok := domain.PrimaryVideoStream(facts.Probe.Streams)
			if !ok {
				return false, "no video stream"
			}
			kinds := hdrKinds(stream)
			if len(kinds) == 0 {
				return false, "video is sdr"
			}
			wanted := o.list("kinds")
			matched := slices.ContainsFunc(kinds, func(kind string) bool { return slices.Contains(wanted, kind) })
			return matched, "video is " + strings.Join(kinds, ", ")
		},
	}
}

func checkBitrateNode() nodeDef {
	return nodeDef{
		NodeType: NodeType{
			ID:          typeCheckBitrate,
			Kind:        KindCondition,
			Group:       groupInspect,
			Label:       "Check bitrate",
			Description: "Branches on the overall bitrate of the file.",
			Outputs:     conditionOutputs(),
			Sections: []Section{{Title: "Condition", Fields: []Field{
				comparisonField("above", "Above", "below", "Below"),
				{
					Key:     "kbps",
					Label:   "Bitrate",
					Type:    FieldInt,
					Hint:    "All streams together. False when the duration is unknown.",
					Default: 8000,
					Min:     bound(1),
					Suffix:  "kb/s",
					Mono:    true,
					Half:    true,
				},
			}}},
		},
		summary: func(o options) string {
			return fmt.Sprintf("%s %d kb/s", o.text("op"), o.whole("kbps"))
		},
		test: func(o options, facts Facts) (bool, string) {
			kbps, known := overallBitrateKbps(facts.Probe)
			switch {
			case facts.Probe.DurationSeconds <= 0:
				return false, "duration is unknown"
			case !known:
				return false, "file size is unknown"
			}
			reason := fmt.Sprintf("overall bitrate is %d kb/s", kbps)
			if o.text("op") == "below" {
				return kbps < int64(o.whole("kbps")), reason
			}
			return kbps > int64(o.whole("kbps")), reason
		},
	}
}

func checkFileSizeNode() nodeDef {
	const mebibyte = 1 << 20
	// 16 TiB is larger than any media file, and keeps megabytes * mebibyte
	// far from overflowing an int64.
	const maxMegabytes = 1 << 24
	return nodeDef{
		NodeType: NodeType{
			ID:          typeCheckFileSize,
			Kind:        KindCondition,
			Group:       groupInspect,
			Label:       "Check file size",
			Description: "Branches on the size of the file.",
			Outputs:     conditionOutputs(),
			Sections: []Section{{Title: "Condition", Fields: []Field{
				comparisonField("above", "Above", "below", "Below"),
				{
					Key:     "megabytes",
					Label:   "Size",
					Type:    FieldInt,
					Default: 1024,
					Min:     bound(1),
					Max:     bound(maxMegabytes),
					Suffix:  "MiB",
					Mono:    true,
					Half:    true,
				},
			}}},
		},
		summary: func(o options) string {
			return fmt.Sprintf("%s %d MiB", o.text("op"), o.whole("megabytes"))
		},
		test: func(o options, facts Facts) (bool, string) {
			size := facts.Probe.SizeBytes
			if size <= 0 {
				return false, "file size is unknown"
			}
			limit := int64(o.whole("megabytes")) * mebibyte
			reason := fmt.Sprintf("file is %.0f MiB", float64(size)/mebibyte)
			if o.text("op") == "below" {
				return size < limit, reason
			}
			return size > limit, reason
		},
	}
}

func checkAudioLanguageNode() nodeDef {
	return nodeDef{
		NodeType: NodeType{
			ID:          typeCheckAudioLanguage,
			Kind:        KindCondition,
			Group:       groupInspect,
			Label:       "Check audio language",
			Description: "Branches on the languages of the audio tracks.",
			Outputs:     conditionOutputs(),
			Sections: []Section{{Title: "Condition", Fields: []Field{{
				Key:         "languages",
				Label:       "Languages",
				Type:        FieldStringList,
				Tokens:      true,
				Hint:        "Tags such as eng or jpn, or orig for the original language. True when any track matches.",
				Default:     []string{"eng"},
				Mono:        true,
				Placeholder: "eng",
			}}}},
		},
		check: func(o options) []optionProblem {
			if problems := requireEntries(o, "languages", "Add at least one language."); problems != nil {
				return problems
			}
			return blankEntries(o, "languages")
		},
		summary: func(o options) string {
			return "audio.language in " + listOr(cleanList(o.list("languages")), "nothing")
		},
		test: func(o options, facts Facts) (bool, string) {
			tracks := streamsOfType(facts.Probe, "audio")
			if len(tracks) == 0 {
				return false, "no audio tracks"
			}
			original := language.Normalize(facts.Metadata.OriginalLanguage)
			originalMissing := false
			var wanted []string
			for _, token := range cleanList(o.list("languages")) {
				switch {
				case token != originalLanguageToken:
					wanted = append(wanted, language.Normalize(token))
				case original == "":
					originalMissing = true
				default:
					wanted = append(wanted, original)
				}
			}
			matched := false
			var found []string
			for _, track := range tracks {
				tag := language.Normalize(track.Language)
				// An untagged track normalizes to "", which no wanted
				// language is, so it never matches.
				matched = matched || (tag != "" && slices.Contains(wanted, tag))
				if tag == "" {
					tag = "und"
				}
				if !slices.Contains(found, tag) {
					found = append(found, tag)
				}
			}
			reason := "audio languages are " + strings.Join(found, ", ")
			if len(found) == 1 {
				reason = "audio language is " + found[0]
			}
			if originalMissing {
				reason += "; original language is unknown"
			}
			return matched, reason
		},
	}
}

func checkAudioCodecNode() nodeDef {
	return nodeDef{
		NodeType: NodeType{
			ID:          typeCheckAudioCodec,
			Kind:        KindCondition,
			Group:       groupInspect,
			Label:       "Check audio codec",
			Description: "Branches on the codecs of the audio tracks.",
			Outputs:     conditionOutputs(),
			Sections: []Section{{Title: "Condition", Fields: []Field{{
				Key:         "codecs",
				Label:       "Audio codecs",
				Type:        FieldStringList,
				Tokens:      true,
				Hint:        "ffprobe names, such as truehd, dts, eac3 or aac. True when any track matches.",
				Default:     []string{"truehd", "dts"},
				Mono:        true,
				Placeholder: "truehd",
			}}}},
		},
		check: func(o options) []optionProblem {
			if problems := requireEntries(o, "codecs", "Add at least one codec."); problems != nil {
				return problems
			}
			return blankEntries(o, "codecs")
		},
		summary: func(o options) string {
			return "audio.codec in " + listOr(cleanList(o.list("codecs")), "nothing")
		},
		test: func(o options, facts Facts) (bool, string) {
			tracks := streamsOfType(facts.Probe, "audio")
			if len(tracks) == 0 {
				return false, "no audio tracks"
			}
			wanted := cleanList(o.list("codecs"))
			matched := false
			var found []string
			for _, track := range tracks {
				codec := strings.ToLower(strings.TrimSpace(track.Codec))
				matched = matched || slices.Contains(wanted, codec)
				if codec == "" {
					codec = "unknown"
				}
				if !slices.Contains(found, codec) {
					found = append(found, codec)
				}
			}
			reason := "audio codecs are " + strings.Join(found, ", ")
			if len(found) == 1 {
				reason = "audio codec is " + found[0]
			}
			return matched, reason
		},
	}
}

func checkAudioChannelsNode() nodeDef {
	return nodeDef{
		NodeType: NodeType{
			ID:          typeCheckAudioChannels,
			Kind:        KindCondition,
			Group:       groupInspect,
			Label:       "Check audio channels",
			Description: "Branches on how many channels the audio tracks have.",
			Outputs:     conditionOutputs(),
			Sections: []Section{{Title: "Condition", Fields: []Field{{
				Key:       "more_than",
				Label:     "More channels than",
				Type:      FieldEnum,
				Default:   "2",
				Choices:   []Choice{{Value: "2", Label: "Stereo"}, {Value: "6", Label: "5.1"}},
				Segmented: true,
			}}}},
		},
		summary: func(o options) string {
			return "audio.channels above " + o.text("more_than")
		},
		test: func(o options, facts Facts) (bool, string) {
			tracks := streamsOfType(facts.Probe, "audio")
			if len(tracks) == 0 {
				return false, "no audio tracks"
			}
			most := 0
			for _, track := range tracks {
				most = max(most, track.Channels)
			}
			return most > channelCount(o.text("more_than")), fmt.Sprintf("largest audio track has %d channels", most)
		},
	}
}

func checkSubtitleFilesNode() nodeDef {
	return nodeDef{
		NodeType: NodeType{
			ID:          typeCheckSubtitleFiles,
			Kind:        KindCondition,
			Group:       groupInspect,
			Label:       "Check subtitle files",
			Description: "Branches on whether supported subtitle files sit beside the video.",
			Outputs:     conditionOutputs(),
			Sections: []Section{{Title: "Condition", Fields: []Field{{
				Key:         "languages",
				Label:       "Languages",
				Type:        FieldStringList,
				Tokens:      true,
				Hint:        "Tags such as eng or deu, matched against the language in the file name. Empty matches any valid subtitle file.",
				Default:     []string{},
				Mono:        true,
				Placeholder: "eng",
			}}}},
		},
		check: checkSubtitleFileLanguages,
		warn:  warnSubtitleFileLanguages,
		summary: func(o options) string {
			languages := cleanList(o.list("languages"))
			if len(languages) == 0 {
				return "has subtitle files"
			}
			return "subtitle files in " + strings.Join(languages, ", ")
		},
		test: func(o options, facts Facts) (bool, string) {
			if len(facts.SubtitleFiles) == 0 {
				return false, "no subtitle files beside the video"
			}
			var valid []SubtitleFileFact
			var invalidNames []string
			for _, file := range facts.SubtitleFiles {
				if file.Valid {
					valid = append(valid, file)
				} else {
					invalidNames = append(invalidNames, file.Name)
				}
			}
			if len(valid) == 0 {
				if len(invalidNames) == 1 {
					return false, "subtitle file name is not recognized: " + invalidNames[0]
				}
				return false, "subtitle file names are not recognized: " + strings.Join(invalidNames, ", ")
			}
			wantedList := cleanList(o.list("languages"))
			if len(wantedList) == 0 {
				names := make([]string, 0, len(valid))
				for _, file := range valid {
					names = append(names, file.Name)
				}
				if len(names) == 1 {
					return true, "subtitle file is " + names[0]
				}
				return true, "subtitle files are " + strings.Join(names, ", ")
			}
			wanted := make([]string, 0, len(wantedList))
			for _, entry := range wantedList {
				if code := language.Normalize(entry); code != "" {
					wanted = append(wanted, code)
				}
			}
			matched := false
			var found []string
			for _, file := range valid {
				tag := language.Normalize(file.Language)
				matched = matched || (tag != "" && slices.Contains(wanted, tag))
				if tag == "" {
					tag = "und"
				}
				if !slices.Contains(found, tag) {
					found = append(found, tag)
				}
			}
			reason := "subtitle file languages are " + strings.Join(found, ", ")
			if len(found) == 1 {
				reason = "subtitle file language is " + found[0]
			}
			return matched, reason
		},
	}
}

func checkSubtitleFileLanguages(o options) []optionProblem {
	if problems := blankEntries(o, "languages"); problems != nil {
		return problems
	}
	// A file says its language in its name. The original language
	// of the film is a fact about the film, which no name carries.
	if slices.Contains(cleanList(o.list("languages")), originalLanguageToken) {
		return []optionProblem{{Field: "languages", Message: "Subtitle files are chosen by the language in their name, so orig is not available here. Enter tags such as eng or deu."}}
	}
	return nil
}

func warnSubtitleFileLanguages(o options) []optionProblem {
	for _, entry := range cleanList(o.list("languages")) {
		if _, known := language.Code(entry); !known {
			return []optionProblem{{Field: "languages", Message: fmt.Sprintf("%q is not a language anvil knows, so no file matches it. Enter a tag such as eng or deu.", entry)}}
		}
	}
	return nil
}

// channelCount reads a channel-layout choice. The only layouts offered are
// stereo ("2") and 5.1 ("6").
func channelCount(value string) int {
	if value == "2" {
		return 2
	}
	return 6
}

func layoutName(channels int) string {
	if channels == 2 {
		return "stereo"
	}
	return "5.1"
}
