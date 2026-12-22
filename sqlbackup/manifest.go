package sqlbackup

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
)

const (
	// FormatVersion is the manifest format this package writes and reads.
	FormatVersion = 1
	// ManifestSuffix is added to a backup's path to name its manifest.
	ManifestSuffix = ".manifest.json"

	// maxManifest bounds how much of a manifest or bundle index is read.
	maxManifest = 1 << 20
)

// ManifestPath returns the path of the manifest of the backup at path.
func ManifestPath(path string) string { return path + ManifestSuffix }

// Manifest describes one backup. It is stored as JSON next to the copy.
type Manifest struct {
	// FormatVersion is the manifest format, [FormatVersion].
	FormatVersion int `json:"format_version"`
	// CreatedAt is when the backup was made, in Unix milliseconds.
	CreatedAt int64 `json:"created_at"`
	// SchemaVersion is the highest applied migration version in the backup,
	// or 0 without a migrations table ([WithMigrationsTable]).
	SchemaVersion int64 `json:"schema_version"`
	// Size is the size of the database copy in bytes.
	Size int64 `json:"size"`
	// SHA256 is the lower-case hex SHA-256 of the database copy.
	SHA256 string `json:"sha256"`
	// Metadata holds what the application passed when creating the backup.
	Metadata map[string]string `json:"metadata,omitempty"`
}

// ReadManifest reads the manifest of the backup at path. It does not check
// the backup itself; [Manager.Verify] does. It returns an error wrapping
// [ErrManifest] when the manifest is missing or invalid. Local file I/O only,
// so it takes no context.
func ReadManifest(path string) (Manifest, error) {
	f, err := os.Open(ManifestPath(path))
	if err != nil {
		return Manifest{}, fmt.Errorf("%w: %w", ErrManifest, err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxManifest+1))
	if err != nil {
		return Manifest{}, fmt.Errorf("%w: %w", ErrManifest, err)
	}
	return parseManifest(data)
}

func parseManifest(data []byte) (Manifest, error) {
	if len(data) > maxManifest {
		return Manifest{}, fmt.Errorf("%w: larger than %d bytes", ErrManifest, maxManifest)
	}
	var man Manifest
	if err := json.Unmarshal(data, &man); err != nil {
		return Manifest{}, fmt.Errorf("%w: %w", ErrManifest, err)
	}
	switch {
	case man.FormatVersion != FormatVersion:
		return Manifest{}, fmt.Errorf("%w: format version %d, want %d", ErrManifest, man.FormatVersion, FormatVersion)
	case man.Size <= 0:
		return Manifest{}, fmt.Errorf("%w: size %d", ErrManifest, man.Size)
	case len(man.SHA256) != hex.EncodedLen(sha256.Size):
		return Manifest{}, fmt.Errorf("%w: sha256 has length %d", ErrManifest, len(man.SHA256))
	}
	return man, nil
}

func encodeManifest(man Manifest) ([]byte, error) {
	data, err := json.MarshalIndent(man, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("sqlbackup: encode manifest: %w", err)
	}
	if len(data) >= maxManifest {
		return nil, fmt.Errorf("%w: metadata makes the manifest larger than %d bytes", ErrInvalidOption, maxManifest)
	}
	return append(data, '\n'), nil
}
