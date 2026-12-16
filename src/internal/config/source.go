package config

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const DefaultMaxSourceBytes = 4 << 20

var ErrSourceTooLarge = errors.New("template source file exceeds size limit")

// ResolveLegacySourcePath keeps absolute sources absolute and interprets both
// slash styles used by portable Windows catalogs.
func ResolveLegacySourcePath(configPath, sourcePath string) string {
	path := filepath.FromSlash(strings.ReplaceAll(strings.TrimSpace(sourcePath), "\\", "/"))
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Clean(filepath.Join(filepath.Dir(configPath), path))
}

// ReadLimitedSource applies the same bounded read to legacy and JSON editors.
// The limit is checked on bytes actually read, even if a file grows after Stat.
func ReadLimitedSource(path string, limit int) ([]byte, error) {
	if limit <= 0 {
		limit = DefaultMaxSourceBytes
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() > int64(limit) {
		return nil, ErrSourceTooLarge
	}
	raw, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > limit {
		return nil, ErrSourceTooLarge
	}
	return raw, nil
}
