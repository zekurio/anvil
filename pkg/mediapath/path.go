package mediapath

import (
	"path"
	"path/filepath"
	"strings"

	"github.com/zekurio/anvil/pkg/domain"
)

// IsVideo reports whether a path has one of the extensions anvil treats as
// a video to process. It looks at the name only.
func IsVideo(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".mkv", ".mp4", ".m4v", ".mov", ".avi", ".webm", ".ts", ".m2ts":
		return true
	default:
		return false
	}
}

func Relative(source domain.MediaSource, asset domain.MediaAsset) string {
	if source.Kind == domain.SourceKindPackage && asset.RelativePath != "" {
		return filepath.Join(filepath.FromSlash(source.RelativePath), filepath.FromSlash(asset.RelativePath))
	}
	return filepath.FromSlash(source.RelativePath)
}

func Input(root string, source domain.MediaSource, asset domain.MediaAsset) string {
	return filepath.Join(root, Relative(source, asset))
}
