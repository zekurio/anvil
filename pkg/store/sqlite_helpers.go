package store

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zekurio/anvil/pkg/config"
	"github.com/zekurio/anvil/pkg/domain"
)

// storedTimeLayout writes every fraction with nine digits. Times are compared
// and ordered as text in SQL (lease_deadline < ?, ORDER BY created_at), which
// is only chronological when every value has the same width: RFC3339Nano
// drops trailing zeros, and "…05Z" sorts after "…05.5Z". The layout is still
// valid RFC 3339, so decoding is unchanged.
const storedTimeLayout = "2006-01-02T15:04:05.000000000Z"

func encodeTime(t time.Time) string {
	return t.UTC().Format(storedTimeLayout)
}

func encodeTimePtr(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return encodeTime(t)
}

func nullableTimePtr(t *time.Time) any {
	if t == nil || t.IsZero() {
		return nil
	}
	return encodeTime(*t)
}

func nullableAssetID(id domain.MediaAssetID) any {
	if id == 0 {
		return nil
	}
	return int64(id)
}

func emptyBytesIfNil(value []byte) []byte {
	if value == nil {
		return []byte{}
	}
	return value
}

func placeholders(count int) string {
	if count <= 0 {
		return ""
	}
	parts := make([]string, count)
	for i := range parts {
		parts[i] = "?"
	}
	return strings.Join(parts, ",")
}

func parseTime(value string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}
	}
	return t
}

func parseNullTime(value sql.NullString) time.Time {
	if !value.Valid {
		return time.Time{}
	}
	return parseTime(value.String)
}

func parseNullTimePtr(value sql.NullString) *time.Time {
	if !value.Valid {
		return nil
	}
	t := parseTime(value.String)
	if t.IsZero() {
		return nil
	}
	return &t
}

func defaultNow(t time.Time) time.Time {
	if t.IsZero() {
		return time.Now().UTC()
	}
	return t.UTC()
}

func rollback(tx *sql.Tx) {
	_ = tx.Rollback() //nolint:errcheck // rollback is best-effort; callers return the primary error
}

func closeRows(rows *sql.Rows, err *error, operation string) {
	if closeErr := rows.Close(); closeErr != nil && *err == nil {
		*err = fmt.Errorf("%s: %w", operation, closeErr)
	}
}

// storeFile is the file a store path names, or ok false for an in-memory
// store, which has no file. A file: URI names its file through
// config.StoreFile, so its directory and modes are kept like a plain path's.
func storeFile(path string) (string, bool, error) {
	file, ok, err := config.StoreFile(path)
	if err != nil {
		return "", false, fmt.Errorf("resolve store file: %w", err)
	}
	return file, ok, nil
}

func ensureParentDir(path string) error {
	file, ok, err := storeFile(path)
	if err != nil || !ok {
		return err
	}
	dir := filepath.Dir(file)
	if dir == "." || dir == "" {
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create store directory %q: %w", dir, err)
	}
	return nil
}

func secureStoreFiles(path string) error {
	file, ok, err := storeFile(path)
	if err != nil || !ok {
		return err
	}
	for _, candidate := range []string{file, file + "-wal", file + "-shm"} {
		if err := os.Chmod(candidate, 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("set store file permissions on %q: %w", candidate, err)
		}
	}
	return nil
}

func readOnlyDSN(path string) string {
	if strings.HasPrefix(path, "file:") {
		parsed, err := url.Parse(path)
		if err != nil {
			return path
		}
		query := parsed.Query()
		// An in-memory database stays one: mode=ro would make SQLite look
		// for a file of that name instead.
		if strings.EqualFold(query.Get("mode"), "memory") {
			return path
		}
		query.Set("mode", "ro")
		parsed.RawQuery = query.Encode()
		return parsed.String()
	}
	uri := url.URL{
		Scheme: "file",
		Path:   path,
	}
	query := uri.Query()
	query.Set("mode", "ro")
	uri.RawQuery = query.Encode()
	return uri.String()
}
