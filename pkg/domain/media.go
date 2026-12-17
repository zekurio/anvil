package domain

import "time"

type SourceKind string

const (
	SourceKindFile    SourceKind = "file"
	SourceKindPackage SourceKind = "package"
)

type MediaSourceStatus string

const (
	MediaSourceActive    MediaSourceStatus = "active"
	MediaSourceProcessed MediaSourceStatus = "processed"
	MediaSourceMissing   MediaSourceStatus = "missing"
)

type MediaSource struct {
	ID           MediaSourceID
	LibraryName  LibraryName
	Kind         SourceKind
	RelativePath string
	Generation   int
	Current      bool
	Status       MediaSourceStatus
	Fingerprint  FileFingerprint
	FirstSeenAt  time.Time
	LastSeenAt   time.Time
}

type MediaAssetRole string

const (
	MediaAssetRolePrimaryVideo MediaAssetRole = "primary_video"
	MediaAssetRoleVideo        MediaAssetRole = "video"
	MediaAssetRoleSample       MediaAssetRole = "sample"
	MediaAssetRoleSubtitle     MediaAssetRole = "subtitle"
	MediaAssetRoleMetadata     MediaAssetRole = "metadata"
	MediaAssetRoleExtra        MediaAssetRole = "extra"
	MediaAssetRoleUnknown      MediaAssetRole = "unknown"
)

type MediaAssetStatus string

const (
	MediaAssetActive    MediaAssetStatus = "active"
	MediaAssetProcessed MediaAssetStatus = "processed"
	MediaAssetMissing   MediaAssetStatus = "missing"
)

type MediaAsset struct {
	ID           MediaAssetID
	SourceID     MediaSourceID
	RelativePath string
	Generation   int
	Current      bool
	Role         MediaAssetRole
	Status       MediaAssetStatus
	Fingerprint  FileFingerprint
	// SubtitleFiles is the digest (sidecar.Digest) of the subtitle files
	// beside the asset that its occurrence accounts for: the ones a scan saw
	// when it recorded the occurrence, or the ones the job that completed it
	// left behind. A scan that sees a file this does not account for queues
	// the asset again. It is empty when there are none, and while the
	// library's flow embeds no subtitle files.
	SubtitleFiles string
	FirstSeenAt   time.Time
	LastSeenAt    time.Time
}

type FileFingerprint struct {
	SizeBytes     int64
	ModTime       time.Time
	HashAlgorithm string
	HashValue     string
}
