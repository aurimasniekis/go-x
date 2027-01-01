package trust

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"strings"
)

// maxLinks is the largest number of symbolic links followed for one path.
const maxLinks = 40

// ErrNoBundle reports an image without a system bundle at a known path.
var ErrNoBundle = errors.New("trust: image has no system bundle")

var (
	errUnsafePath = errors.New("trust: path leads nowhere usable")
	errNotRegular = errors.New("trust: not a regular file")
)

// Where systems keep the bundle of their public roots, in the order tried.
const (
	debianBundle = "etc/ssl/certs/ca-certificates.crt" // Debian, Ubuntu, Alpine, distroless
	fedoraBundle = "etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem"
)

func imagePaths() []string {
	return []string{
		debianBundle,
		fedoraBundle,
		"etc/pki/tls/certs/ca-bundle.crt",
		"etc/ssl/ca-bundle.pem", // openSUSE
		"etc/ssl/cert.pem",      // Alpine without the link above
	}
}

// Anchors: the files that the systems' update commands add to their bundles.
const (
	debianAnchor = "/usr/local/share/ca-certificates/managed-ca.crt"
	fedoraAnchor = "/etc/pki/ca-trust/source/anchors/managed-ca.crt"
)

// FromImage reads the public roots of an image from its system bundle, and
// returns them with the absolute path in the image of the file it read. fsys is
// the root directory of the image.
//
// It tries, in this order, /etc/ssl/certs/ca-certificates.crt,
// /etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem,
// /etc/pki/tls/certs/ca-bundle.crt, /etc/ssl/ca-bundle.pem and
// /etc/ssl/cert.pem, and reads the first that is a regular file with content.
// Certificates that crypto/x509 cannot read are left out and counted in
// [Bundle.Skipped].
//
// The image is not trusted. Nothing but a regular file is opened and at most
// [MaxBundleBytes] are read. Symbolic links are followed inside the image: an
// absolute target starts at fsys and ".." stops there. That needs an fsys that
// implements [fs.ReadLinkFS], as [os.DirFS], [os.Root.FS] and fstest.MapFS do;
// any other fsys resolves its links itself. The check of a file and its read
// are two steps: for a directory tree that changes meanwhile, use
// [os.Root.FS], which has its own guard against links out of the directory.
//
// It returns [ErrNoBundle] if no path holds a bundle, [ErrPrivateKey],
// [ErrNoCertificates], [ErrTooLarge], or an error of fsys.
func FromImage(fsys fs.FS) (Bundle, string, error) {
	for _, candidate := range imagePaths() {
		resolved, info, err := resolve(fsys, candidate)
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errUnsafePath) {
			continue
		}
		if err != nil {
			return Bundle{}, "", fmt.Errorf("trust: read image /%s: %w", candidate, err)
		}
		if !info.Mode().IsRegular() || info.Size() == 0 {
			continue
		}
		data, err := readLimited(fsys, resolved)
		if err != nil {
			return Bundle{}, "", fmt.Errorf("trust: read image /%s: %w", candidate, err)
		}
		b, err := parsePEM(data, true)
		if err != nil {
			return Bundle{}, "", fmt.Errorf("trust: image /%s: %w", candidate, err)
		}
		return b, "/" + resolved, nil
	}
	return Bundle{}, "", ErrNoBundle
}

// SystemOverlays finds the system bundles of an image that programs read
// without any setting: the Debian one (also Ubuntu, Alpine and distroless) and
// the Fedora one. Each overlay names [FullFile]. The Path of an overlay is the
// file behind the links, followed as [FromImage] follows them. The second
// result says what was found but cannot be used, and that nothing was found.
func SystemOverlays(fsys fs.FS) ([]Overlay, []string) {
	var overlays []Overlay
	var warnings []string
	seen := map[string]bool{}
	for _, known := range []struct{ path, anchor string }{
		{debianBundle, debianAnchor},
		{fedoraBundle, fedoraAnchor},
	} {
		resolved, info, err := resolve(fsys, known.path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue
		case err != nil:
			warnings = append(warnings, fmt.Sprintf("system bundle /%s cannot be used: it does not lead to a readable file", known.path))
		case !info.Mode().IsRegular():
			warnings = append(warnings, fmt.Sprintf("system bundle /%s cannot be used: it is not a regular file", known.path))
		case !plainPath(resolved):
			warnings = append(warnings, fmt.Sprintf("system bundle /%s cannot be used: it links to a file with unusual characters in its name", known.path))
		case !seen[resolved]:
			seen[resolved] = true
			overlays = append(overlays, Overlay{Path: "/" + resolved, Anchor: known.anchor, File: FullFile})
		}
	}
	if len(overlays) == 0 {
		warnings = append(warnings, "the image has no usable system bundle: programs that use the system store are not covered")
	}
	return overlays, warnings
}

// plainPath reports whether p is safe to put into a mount specification.
func plainPath(p string) bool {
	return strings.IndexFunc(p, func(r rune) bool {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return false
		default:
			return !strings.ContainsRune("._-+/", r)
		}
	}) < 0
}

// resolve follows the links of name within fsys and returns the path it leads
// to, which is relative to fsys and free of links, with its file information.
func resolve(fsys fs.FS, name string) (string, fs.FileInfo, error) {
	links, ok := fsys.(fs.ReadLinkFS)
	if !ok {
		info, err := fs.Stat(fsys, name)
		if err != nil {
			return "", nil, fmt.Errorf("stat: %w", err)
		}
		return name, info, nil
	}
	var done []string
	var info fs.FileInfo
	todo := strings.Split(name, "/")
	for followed := 0; len(todo) > 0; {
		part := todo[0]
		todo = todo[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			if len(done) > 0 {
				done = done[:len(done)-1]
			}
			info = nil
			continue
		}
		next := path.Join(path.Join(done...), part)
		if !fs.ValidPath(next) {
			return "", nil, errUnsafePath
		}
		var err error
		if info, err = links.Lstat(next); err != nil {
			return "", nil, fmt.Errorf("lstat: %w", err)
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			if len(todo) > 0 && !info.IsDir() {
				return "", nil, errUnsafePath
			}
			done = append(done, part)
			continue
		}
		if followed++; followed > maxLinks {
			return "", nil, errUnsafePath
		}
		target, err := links.ReadLink(next)
		if err != nil {
			return "", nil, fmt.Errorf("read link: %w", err)
		}
		if path.IsAbs(target) {
			done = done[:0]
		}
		todo = append(strings.Split(target, "/"), todo...)
		info = nil
	}
	if info == nil { // the path ended in "..", "." or "/": a directory
		return "", nil, errUnsafePath
	}
	return path.Join(done...), info, nil
}

// readLimited reads a regular file of at most MaxBundleBytes.
func readLimited(fsys fs.FS, name string) ([]byte, error) {
	f, err := fsys.Open(name)
	if err != nil {
		return nil, fmt.Errorf("open: %w", err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, errNotRegular
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxBundleBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read: %w", err)
	}
	if len(data) > MaxBundleBytes {
		return nil, fmt.Errorf("%w: over %d bytes", ErrTooLarge, MaxBundleBytes)
	}
	return data, nil
}
