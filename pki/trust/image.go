package trust

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
)

// maxLinks is the largest number of symbolic links followed for one path, and
// maxTarget the longest target of one.
const (
	maxLinks  = 40
	maxTarget = 4096
)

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
// Certificates that crypto/x509 cannot read, and those that are not CA
// certificates, are left out and counted in [Bundle.Skipped].
//
// The roots are whatever the image says they are. Use them only for programs of
// that image: never for another image, and never to check servers yourself.
//
// The image is not trusted. Only what is a regular file when it is checked is
// opened, and at most [MaxBundleBytes] are read. Symbolic links are followed
// inside the image: an absolute target starts at fsys and ".." stops there.
// That needs an fsys that implements [fs.ReadLinkFS], as [os.DirFS], [os.Root.FS] and fstest.MapFS do;
// any other fsys resolves its links itself.
//
// The tree must not change during the call. The check of a file and its read
// are two steps, and a named pipe put in place between them blocks the read for
// ever. [os.Root.FS] guards only against links out of the directory.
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
// file behind the links, followed as [FromImage] follows them.
//
// The Anchor follows the file that Path leads to, so a Fedora image, which also
// links the Debian name to its bundle, gets the Fedora anchor. It is empty, with
// a warning, if the layout is unknown, if a part of the anchor's path that
// exists is not a plain directory, or if the file exists and is not a regular
// file. Directories that do not exist yet are left for whoever copies to create.
// It is also empty, with a warning, if the anchor is one of the system bundles
// itself, and for every overlay if fsys does not implement [fs.ReadLinkFS]: links
// cannot be seen then, so no anchor can be judged, and a Path may be a link.
//
// The image chooses where its links lead: Path can be any of its files with a
// plain name, so check it against files you put into the image yourself.
//
// The second result says what was found but cannot be used, and that nothing was
// found.
func SystemOverlays(fsys fs.FS) ([]Overlay, []string) {
	var bundles []systemBundle
	var warnings []string
	seen := map[string]bool{}
	for _, known := range []string{debianBundle, fedoraBundle} {
		resolved, info, err := resolve(fsys, known)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue
		case err != nil:
			warnings = append(warnings, fmt.Sprintf("system bundle /%s cannot be used: it does not lead to a readable file", known))
		case !info.Mode().IsRegular():
			warnings = append(warnings, fmt.Sprintf("system bundle /%s cannot be used: it is not a regular file", known))
		case !plainPath(resolved):
			warnings = append(warnings, fmt.Sprintf("system bundle /%s cannot be used: it links to a file with unusual characters in its name", known))
		case !seen[resolved]:
			seen[resolved] = true
			bundles = append(bundles, systemBundle{path: resolved, info: info})
		}
	}
	var overlays []Overlay
	// All bundles are known first: no anchor may be any of them.
	for _, b := range bundles {
		anchor, why := anchorFor(fsys, b.path, bundles)
		if why != "" {
			warnings = append(warnings, fmt.Sprintf("no anchor for system bundle /%s: %s; an update of the system bundle would drop the managed CA", b.path, why))
		}
		overlays = append(overlays, Overlay{Path: "/" + b.path, Anchor: anchor, File: FullFile})
	}
	if len(overlays) == 0 {
		warnings = append(warnings, "the image has no usable system bundle: programs that use the system store are not covered")
	}
	return overlays, warnings
}

// systemBundle is a system bundle that an overlay can replace.
type systemBundle struct {
	path string // relative to the image, as resolved
	info fs.FileInfo
}

// anchorFor returns the anchor that belongs to the resolved path of a bundle,
// or "" and the reason. bundles holds every system bundle of the image.
func anchorFor(fsys fs.FS, bundle string, bundles []systemBundle) (string, string) {
	var anchor string
	switch {
	case bundle == debianBundle:
		anchor = debianAnchor
	case strings.HasPrefix(bundle, "etc/pki/"):
		anchor = fedoraAnchor
	default:
		return "", "its layout is not known"
	}
	links, ok := fsys.(fs.ReadLinkFS)
	if !ok {
		return "", "the file system does not show links, so the anchor cannot be checked"
	}
	// Every part that exists is what it seems: nothing leads elsewhere.
	name := anchor[1:]
	for i := range len(name) + 1 {
		if i < len(name) && name[i] != '/' {
			continue
		}
		info, err := links.Lstat(name[:i])
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return anchor, ""
		case err != nil:
			return "", "/" + name[:i] + " cannot be checked"
		case i < len(name) && !info.IsDir():
			return "", "/" + name[:i] + " is not a plain directory"
		case i == len(name) && !info.Mode().IsRegular():
			return "", anchor + " is not a regular file"
		case i == len(name) && slices.ContainsFunc(bundles, func(b systemBundle) bool {
			// By name, or as a hard link where the file system can tell.
			return b.path == name || os.SameFile(b.info, info)
		}):
			return "", anchor + " is a system bundle itself"
		}
	}
	return anchor, ""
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
		if len(target) > maxTarget {
			return "", nil, errUnsafePath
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
