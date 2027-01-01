// Package manifest is the document that describes a directory of built
// binaries.
package manifest

// File is the name of the manifest in a directory of binaries.
const File = "manifest.json"

// MaxBytes bounds the manifest, and MaxBinaryBytes each binary.
const (
	MaxBytes       = 64 << 10
	MaxBinaryBytes = 128 << 20
)

// Manifest lists the binaries of one build.
type Manifest struct {
	Version  string   `json:"version"`
	Protocol int      `json:"protocol"`
	Binaries []Binary `json:"binaries"`
}

// Binary is one file.
type Binary struct {
	OS     string `json:"os"`
	Arch   string `json:"arch"`
	File   string `json:"file"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"` // lowercase hexadecimal
}
