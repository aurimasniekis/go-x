package trust_test

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/aurimasniekis/go-x/pki/trust"
)

const (
	debian = "etc/ssl/certs/ca-certificates.crt"
	fedora = "etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem"
)

func file(data []byte) *fstest.MapFile { return &fstest.MapFile{Data: data, Mode: 0o644} }

func link(target string) *fstest.MapFile {
	return &fstest.MapFile{Data: []byte(target), Mode: fs.ModeSymlink | 0o777}
}

func TestFromImage(t *testing.T) {
	t.Parallel()
	root := newBundle(t, newCA(t, "a", far).cert).PEM()
	other := newBundle(t, newCA(t, "b", far).cert).PEM()
	garbage := []byte("-----BEGIN CERTIFICATE-----\nAQID\n-----END CERTIFICATE-----\n")
	trusted := []byte("-----BEGIN TRUSTED CERTIFICATE-----\nAQID\n-----END TRUSTED CERTIFICATE-----\n")
	broken := []byte("-----BEGIN CERTIFICATE-----\n!!\n")
	tests := []struct {
		name    string
		fsys    fstest.MapFS
		path    string
		skipped int
		err     error
	}{
		{name: "debian", fsys: fstest.MapFS{debian: file(root)}, path: "/" + debian},
		{name: "fedora", fsys: fstest.MapFS{fedora: file(root)}, path: "/" + fedora},
		{name: "alpine cert.pem", fsys: fstest.MapFS{"etc/ssl/cert.pem": file(root)}, path: "/etc/ssl/cert.pem"},
		{name: "empty file is passed over", fsys: fstest.MapFS{debian: file(nil), fedora: file(root)}, path: "/" + fedora},
		{name: "directory is passed over", fsys: fstest.MapFS{debian + "/x": file(root), fedora: file(root)}, path: "/" + fedora},
		{name: "unreadable certificates are counted", fsys: fstest.MapFS{debian: file(slices.Concat(broken, root, garbage, trusted))}, path: "/" + debian, skipped: 3},
		{
			name: "relative link",
			fsys: fstest.MapFS{debian: link("../../../usr/share/b.pem"), "usr/share/b.pem": file(root)},
			path: "/usr/share/b.pem",
		},
		{
			name: "absolute link stays in the image",
			fsys: fstest.MapFS{debian: link("/usr/share/b.pem"), "usr/share/b.pem": file(root)},
			path: "/usr/share/b.pem",
		},
		{
			name: "dot dot stops at the image root",
			fsys: fstest.MapFS{debian: link(strings.Repeat("../", 20) + "b.pem"), "b.pem": file(root)},
			path: "/b.pem",
		},
		{
			name: "linked directory",
			fsys: fstest.MapFS{"etc/ssl": link("/usr/ssl"), "usr/ssl/certs/ca-certificates.crt": file(root)},
			path: "/usr/ssl/certs/ca-certificates.crt",
		},
		{name: "nothing", fsys: fstest.MapFS{}, err: trust.ErrNoBundle},
		{name: "link to itself", fsys: fstest.MapFS{debian: link("ca-certificates.crt")}, err: trust.ErrNoBundle},
		{name: "link loop through directories", fsys: fstest.MapFS{"etc": link("/usr"), "usr": link("/etc")}, err: trust.ErrNoBundle},
		{name: "growing link", fsys: fstest.MapFS{debian: link("ca-certificates.crt/x/ca-certificates.crt")}, err: trust.ErrNoBundle},
		{name: "link to a directory", fsys: fstest.MapFS{debian: link("/etc")}, err: trust.ErrNoBundle},
		{name: "link to the root", fsys: fstest.MapFS{debian: link("/")}, err: trust.ErrNoBundle},
		{name: "link upwards", fsys: fstest.MapFS{debian: link("..")}, err: trust.ErrNoBundle},
		{name: "link target too long", fsys: fstest.MapFS{debian: link("/" + strings.Repeat("./", 3000) + "b"), "b": file(root)}, err: trust.ErrNoBundle},
		{name: "order: debian before fedora", fsys: fstest.MapFS{debian: file(root), fedora: file(root)}, path: "/" + debian},
		{name: "ca-bundle.crt", fsys: fstest.MapFS{"etc/pki/tls/certs/ca-bundle.crt": file(root)}, path: "/etc/pki/tls/certs/ca-bundle.crt"},
		{name: "ca-bundle.pem", fsys: fstest.MapFS{"etc/ssl/ca-bundle.pem": file(root)}, path: "/etc/ssl/ca-bundle.pem"},
		{name: "joined blocks are counted", fsys: fstest.MapFS{debian: file(slices.Concat(bytes.TrimSuffix(other, []byte("\n")), other, root))}, path: "/" + debian, skipped: 2},
		{name: "not a CA", fsys: fstest.MapFS{debian: file(slices.Concat(root, leafPEM(t)))}, path: "/" + debian, skipped: 1},
		{name: "dangling link", fsys: fstest.MapFS{debian: link("/missing")}, err: trust.ErrNoBundle},
		{name: "link through a file", fsys: fstest.MapFS{debian: link("/f/x"), "f": file(root)}, err: trust.ErrNoBundle},
		{name: "device", fsys: fstest.MapFS{debian: {Data: root, Mode: fs.ModeDevice | 0o644}}, err: trust.ErrNoBundle},
		{name: "named pipe", fsys: fstest.MapFS{debian: {Data: root, Mode: fs.ModeNamedPipe | 0o644}}, err: trust.ErrNoBundle},
		{name: "private key", fsys: fstest.MapFS{debian: file(slices.Concat(root, keyPEM(t, "PRIVATE KEY")))}, err: trust.ErrPrivateKey},
		{name: "no certificate", fsys: fstest.MapFS{debian: file([]byte("# nothing\n"))}, err: trust.ErrNoCertificates},
		{name: "too large", fsys: fstest.MapFS{debian: file(make([]byte, trust.MaxBundleBytes+1))}, err: trust.ErrTooLarge},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b, path, err := trust.FromImage(tc.fsys)
			if !errors.Is(err, tc.err) {
				t.Fatalf("error = %v, want %v", err, tc.err)
			}
			if path != tc.path || b.Skipped() != tc.skipped {
				t.Fatalf("path, skipped = %q, %d; want %q, %d", path, b.Skipped(), tc.path, tc.skipped)
			}
			if tc.err == nil && b.Len() != 1 {
				t.Fatalf("Len = %d", b.Len())
			}
		})
	}
}

// plainFS hides that a file system can tell links apart.
type plainFS struct{ fsys fstest.MapFS }

func (p plainFS) Open(name string) (fs.File, error) { return p.fsys.Open(name) }

// endless claims to be a small regular file and never ends.
type endless struct{ fstest.MapFS }

func (e endless) Open(name string) (fs.File, error) {
	f, err := e.MapFS.Open(name)
	return endlessFile{f}, err
}

type endlessFile struct{ fs.File }

func (endlessFile) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// failing fails to read every file.
type failing struct{ fstest.MapFS }

func (f failing) Open(name string) (fs.File, error) {
	return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrPermission}
}

func TestFromImageOtherFileSystems(t *testing.T) {
	t.Parallel()
	root := newBundle(t, newCA(t, "a", far).cert).PEM()
	image := fstest.MapFS{debian: file(root)}

	if _, path, err := trust.FromImage(plainFS{image}); err != nil || path != "/"+debian {
		t.Fatalf("without ReadLinkFS: %q, %v", path, err)
	}
	if _, _, err := trust.FromImage(endless{image}); !errors.Is(err, trust.ErrTooLarge) {
		t.Fatalf("endless file: %v", err)
	}
	if _, _, err := trust.FromImage(failing{image}); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("failing file system: %v", err)
	}
}

// changed is what Open finds after the check said regular file: a named pipe
// with a good bundle in it.
type changed struct{ fstest.MapFS }

func (c changed) Open(name string) (fs.File, error) {
	pipe := &fstest.MapFile{Data: c.MapFS[name].Data, Mode: fs.ModeNamedPipe | 0o644}
	return fstest.MapFS{name: pipe}.Open(name)
}

func TestFromImageChecksTheOpenedFile(t *testing.T) {
	t.Parallel()
	image := fstest.MapFS{debian: file(newBundle(t, newCA(t, "a", far).cert).PEM())}
	if _, _, err := trust.FromImage(changed{image}); err == nil {
		t.Fatal("a named pipe was read")
	}
}

// On a real directory no link reaches a file outside it.
func TestFromImageDirectory(t *testing.T) {
	t.Parallel()
	outside := t.TempDir()
	secret := filepath.Join(outside, "outside.pem")
	write(t, secret, newBundle(t, newCA(t, "outside", far).cert).PEM())
	image := t.TempDir()
	if err := os.MkdirAll(filepath.Join(image, filepath.Dir(debian)), 0o700); err != nil {
		t.Fatal(err)
	}
	up := strings.Repeat("../", 30) + strings.TrimPrefix(secret, "/")
	opened, err := os.OpenRoot(image)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = opened.Close() })

	for _, target := range []string{secret, up} {
		name := filepath.Join(image, debian)
		_ = os.Remove(name)
		if err := os.Symlink(target, name); err != nil {
			t.Skipf("no symbolic links: %v", err)
		}
		for kind, fsys := range map[string]fs.FS{"DirFS": os.DirFS(image), "Root": opened.FS()} {
			if _, _, err := trust.FromImage(fsys); !errors.Is(err, trust.ErrNoBundle) {
				t.Fatalf("%s, link to %s: %v", kind, target, err)
			}
		}
	}

	// The same link target, inside the image, is followed.
	inside := filepath.Join(image, strings.TrimPrefix(secret, "/"))
	if err := os.MkdirAll(filepath.Dir(inside), 0o700); err != nil {
		t.Fatal(err)
	}
	own := newBundle(t, newCA(t, "inside", far).cert)
	write(t, inside, own.PEM())
	b, _, err := trust.FromImage(opened.FS())
	if err != nil || b.Digest() != own.Digest() {
		t.Fatalf("FromImage did not read the file in the image: %v", err)
	}
}

func write(t *testing.T, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(name, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSystemOverlays(t *testing.T) {
	t.Parallel()
	data := []byte("x")
	debianOverlay := trust.Overlay{Path: "/" + debian, Anchor: "/usr/local/share/ca-certificates/managed-ca.crt", File: trust.FullFile}
	fedoraOverlay := trust.Overlay{Path: "/" + fedora, Anchor: "/etc/pki/ca-trust/source/anchors/managed-ca.crt", File: trust.FullFile}
	noAnchor := []trust.Overlay{{Path: "/" + debian, File: trust.FullFile}}
	tests := []struct {
		name     string
		fsys     fstest.MapFS
		want     []trust.Overlay
		warnings int
	}{
		{name: "debian", fsys: fstest.MapFS{debian: file(data)}, want: []trust.Overlay{debianOverlay}},
		{name: "fedora", fsys: fstest.MapFS{fedora: file(data)}, want: []trust.Overlay{fedoraOverlay}},
		{name: "both", fsys: fstest.MapFS{debian: file(data), fedora: file(data)}, want: []trust.Overlay{debianOverlay, fedoraOverlay}},
		// The layout of Fedora's own images.
		{name: "fedora with the debian name", fsys: fstest.MapFS{
			"etc/ssl/certs":                         link("/etc/pki/tls/certs"),
			"etc/pki/tls/certs/ca-certificates.crt": link("../../ca-trust/extracted/pem/tls-ca-bundle.pem"),
			fedora:                                  file(data),
		}, want: []trust.Overlay{fedoraOverlay}},
		{name: "unknown layout", fsys: fstest.MapFS{debian: link("/usr/share/b"), "usr/share/b": file(data)}, want: []trust.Overlay{
			{Path: "/usr/share/b", File: trust.FullFile},
		}, warnings: 1},
		{name: "anchor directory is a link", fsys: fstest.MapFS{
			debian:                            file(data),
			"usr/local/share/ca-certificates": link("/../../../../etc/cron.d"),
		}, want: noAnchor, warnings: 1},
		{name: "directory above the anchor is a link", fsys: fstest.MapFS{debian: file(data), "usr/local": link("/tmp")}, want: noAnchor, warnings: 1},
		{name: "anchor is a link", fsys: fstest.MapFS{
			debian: file(data),
			"usr/local/share/ca-certificates/managed-ca.crt": link("/etc/passwd"),
		}, want: noAnchor, warnings: 1},
		{name: "anchor is a directory", fsys: fstest.MapFS{debian: file(data), "usr/local/share/ca-certificates/managed-ca.crt/x": file(data)}, want: noAnchor, warnings: 1},
		{name: "anchor directory is a file", fsys: fstest.MapFS{debian: file(data), "usr/local/share": file(data)}, want: noAnchor, warnings: 1},
		{name: "anchor exists", fsys: fstest.MapFS{debian: file(data), "usr/local/share/ca-certificates/managed-ca.crt": file(data)}, want: []trust.Overlay{debianOverlay}},
		{name: "none", fsys: fstest.MapFS{}, warnings: 1},
		{name: "directory", fsys: fstest.MapFS{debian + "/x": file(data)}, warnings: 2},
		{name: "loop", fsys: fstest.MapFS{debian: link("ca-certificates.crt")}, warnings: 2},
		{name: "dangling", fsys: fstest.MapFS{debian: link("/missing")}, warnings: 1},
		{name: "odd target", fsys: fstest.MapFS{debian: link("/a:b"), "a:b": file(data)}, warnings: 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, warnings := trust.SystemOverlays(tc.fsys)
			if !slices.Equal(got, tc.want) || len(warnings) != tc.warnings {
				t.Fatalf("SystemOverlays = %+v, %q", got, warnings)
			}
		})
	}
}

// Without ReadLinkFS a link cannot be told from a file, so no anchor is given.
func TestSystemOverlaysWithoutReadLinkFS(t *testing.T) {
	t.Parallel()
	data := []byte("x")
	tests := []struct {
		name string
		fsys fstest.MapFS
	}{
		{name: "anchor free", fsys: fstest.MapFS{debian: file(data)}},
		{name: "anchor exists", fsys: fstest.MapFS{debian: file(data), "usr/local/share/ca-certificates/managed-ca.crt": file(data)}},
		{name: "anchor directory is a link", fsys: fstest.MapFS{debian: file(data), "usr/local": link("/tmp")}},
		{name: "unseen link to another layout", fsys: fstest.MapFS{debian: link("../../../usr/share/b"), "usr/share/b": file(data)}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, warnings := trust.SystemOverlays(plainFS{tc.fsys})
			want := []trust.Overlay{{Path: "/" + debian, File: trust.FullFile}}
			if !slices.Equal(got, want) || len(warnings) != 1 || !strings.Contains(warnings[0], "does not show links") {
				t.Fatalf("SystemOverlays = %+v, %q", got, warnings)
			}
		})
	}
}

// A copy to an anchor that is a bundle would leave that bundle with the managed
// CA alone.
func TestSystemOverlaysAnchorIsABundle(t *testing.T) {
	t.Parallel()
	const anchor = "etc/pki/ca-trust/source/anchors/managed-ca.crt"
	data := []byte("x")
	tests := []struct {
		name string
		fsys fstest.MapFS
		want []string // paths of the overlays
	}{
		{name: "bundle is its own anchor", fsys: fstest.MapFS{debian: link("/" + anchor), anchor: file(data)}, want: []string{"/" + anchor}},
		{
			name: "bundle is the anchor of the other",
			fsys: fstest.MapFS{debian: link("/" + anchor), anchor: file(data), fedora: file(data)},
			want: []string{"/" + anchor, "/" + fedora},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, warnings := trust.SystemOverlays(tc.fsys)
			var paths []string
			for _, o := range got {
				if o.Anchor != "" {
					t.Errorf("anchor of %s = %s", o.Path, o.Anchor)
				}
				paths = append(paths, o.Path)
			}
			if !slices.Equal(paths, tc.want) || len(warnings) != len(tc.want) {
				t.Fatalf("SystemOverlays = %+v, %q", got, warnings)
			}
		})
	}
}

// The anchor can also be the bundle under a second name.
func TestSystemOverlaysAnchorHardLink(t *testing.T) {
	t.Parallel()
	image := t.TempDir()
	bundle := filepath.Join(image, fedora)
	anchor := filepath.Join(image, filepath.FromSlash("etc/pki/ca-trust/source/anchors/managed-ca.crt"))
	for _, dir := range []string{filepath.Dir(bundle), filepath.Dir(anchor)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write(t, bundle, []byte("x"))
	if err := os.Link(bundle, anchor); err != nil {
		t.Skipf("no hard links: %v", err)
	}
	root, err := os.OpenRoot(image)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	for kind, fsys := range map[string]fs.FS{"DirFS": os.DirFS(image), "Root": root.FS()} {
		got, warnings := trust.SystemOverlays(fsys)
		if len(got) != 1 || got[0].Anchor != "" || len(warnings) != 1 {
			t.Fatalf("%s: SystemOverlays = %+v, %q", kind, got, warnings)
		}
	}
}

// Whatever a link of the image says, nothing is read from outside it.
func FuzzFromImageLink(f *testing.F) {
	for _, s := range []string{"/usr/b.pem", "../b", "..", "/", "ca-certificates.crt", "a//b", "./x/../y"} {
		f.Add(s)
	}
	root := newBundle(f, newCA(f, "a", far).cert).PEM()
	f.Fuzz(func(t *testing.T, target string) {
		fsys := fstest.MapFS{debian: link(target), "usr/b.pem": file(root)}
		_, path, err := trust.FromImage(fsys)
		if err == nil && path != "/usr/b.pem" {
			t.Fatalf("read %q", path)
		}
		trust.SystemOverlays(fsys)
	})
}
