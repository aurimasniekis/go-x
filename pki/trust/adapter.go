package trust

import (
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
)

// Roots selects which certificates a program needs in the file it is given, for
// [Variables].
type Roots uint8

// The two sets of roots.
const (
	Full  Roots = iota // public roots and the managed CA: the setting replaces the defaults
	Extra              // the managed CA only: the setting adds to the defaults
)

// The files that the built-in adapters write below the trust directory.
const (
	FullFile   = "full.pem"  // public and managed roots
	ExtraFile  = "extra.pem" // managed roots only
	PKCS12File = "trust.p12" // public and managed roots, for Java
)

// fileMode is the mode of the files of the built-in adapters.
const fileMode fs.FileMode = 0o644

// File is one file to write below the trust directory.
type File struct {
	Name string // a plain file name that does not start with "."
	Mode fs.FileMode
	Data []byte
}

// Input is what an Adapter works with.
type Input struct {
	Full, Extra Bundle
	Dir         string            // where the files will be, as the program sees it
	Env         map[string]string // the environment the program would get
	Overlays    []Overlay         // the image's system bundles, from [SystemOverlays]
}

// Result is what an Adapter wants done.
type Result struct {
	Files    []File
	Env      map[string]string
	Overlays []Overlay
	Warnings []string // what this adapter cannot cover, for the report
}

// Adapter configures one runtime or tool. It must not do I/O.
//
// An adapter of the application returns the variables it wants. [Prepare] keeps
// those the user set.
type Adapter interface {
	Name() string
	Adapt(in Input) (Result, error)
}

// Overlay says where an image keeps its system bundle. Only a platform can use
// it: it mounts File over Path when the root is read-only, and otherwise copies
// File to Path and [ExtraFile], the managed CA, to Anchor before the start.
//
// Path and Anchor are paths in the image, which is not trusted. Copy to them
// through [os.Root], or inside the container: never by joining them to a
// directory of the host, where a link of the image can lead outside it.
type Overlay struct {
	Path   string // such as /etc/ssl/certs/ca-certificates.crt
	Anchor string // where the system's update command looks for local CAs; "" if none
	File   string // name in Files
}

// Defaults returns the built-in adapters, in a new slice: system, openssl,
// curl, git, node, python, uv, deno, cargo, aws and java. Leave one out by its
// name.
func Defaults() []Adapter {
	return []Adapter{
		system{},
		Variables("openssl", Full, "SSL_CERT_FILE"),
		variables{
			name: "curl", roots: Full, names: []string{"CURL_CA_BUNDLE"},
			warnings: []string{"curl: programs that use libcurl do not read CURL_CA_BUNDLE; they need the system bundle"},
		},
		Variables("git", Full, "GIT_SSL_CAINFO"),
		Variables("node", Extra, "NODE_EXTRA_CA_CERTS"),
		Variables("python", Full, "REQUESTS_CA_BUNDLE", "PIP_CERT"),
		Variables("uv", Full, "SSL_CERT_FILE"),
		Variables("deno", Extra, "DENO_CERT"),
		Variables("cargo", Full, "CARGO_HTTP_CAINFO"),
		Variables("aws", Full, "AWS_CA_BUNDLE"),
		java{},
	}
}

// pemFile returns the PEM file of one set of roots.
func pemFile(in Input, roots Roots) File {
	if roots == Extra {
		return File{Name: ExtraFile, Mode: fileMode, Data: in.Extra.PEM()}
	}
	return File{Name: FullFile, Mode: fileMode, Data: in.Full.PEM()}
}

// Variables returns an adapter that points the variables names at the PEM file
// of roots: [FullFile] for [Full], when the variable replaces what the program
// trusts, and [ExtraFile] for [Extra], when it adds to it. Most built-in
// adapters are made with it; use it for a program they leave out.
//
// Its Adapt returns [ErrInvalidInput] without names or for other roots.
func Variables(name string, roots Roots, names ...string) Adapter {
	return variables{name: name, roots: roots, names: slices.Clone(names)}
}

// variables is the adapter of [Variables].
type variables struct {
	name     string
	roots    Roots
	names    []string
	warnings []string
}

// Name implements [Adapter].
func (v variables) Name() string { return v.name }

// Adapt implements [Adapter].
func (v variables) Adapt(in Input) (Result, error) {
	if len(v.names) == 0 || v.roots != Full && v.roots != Extra {
		return Result{}, fmt.Errorf("%w: variables adapter without names or with unknown roots", ErrInvalidInput)
	}
	f := pemFile(in, v.roots)
	env := make(map[string]string, len(v.names))
	for _, n := range v.names {
		env[n] = path.Join(in.Dir, f.Name)
	}
	return Result{Files: []File{f}, Env: env, Warnings: v.warnings}, nil
}

// system passes on the overlays of the image. It also writes both PEM files,
// which the platform copies from.
type system struct{}

// Name implements [Adapter].
func (system) Name() string { return "system" }

// Adapt implements [Adapter].
func (system) Adapt(in Input) (Result, error) {
	if len(in.Overlays) == 0 {
		return Result{Warnings: []string{"system: no system bundle is replaced; programs that use the system store are not covered"}}, nil
	}
	overlays := make([]Overlay, len(in.Overlays))
	for i, o := range in.Overlays {
		o.File = FullFile
		overlays[i] = o
	}
	return Result{Files: []File{pemFile(in, Full), pemFile(in, Extra)}, Overlays: overlays}, nil
}

const (
	javaOptions    = "JAVA_TOOL_OPTIONS"
	javaTrustStore = "-Djavax.net.ssl.trustStore="
	javaStoreType  = "-Djavax.net.ssl.trustStoreType="
)

// java adds the trust store to JAVA_TOOL_OPTIONS.
type java struct{}

// Name implements [Adapter].
func (java) Name() string { return "java" }

// Adapt implements [Adapter].
func (java) Adapt(in Input) (Result, error) {
	user := in.Env[javaOptions]
	if strings.Contains(user, javaTrustStore) || strings.Contains(user, javaStoreType) {
		return Result{Warnings: []string{"java: JAVA_TOOL_OPTIONS already sets a trust store or its type; left as is, and this JVM is not covered"}}, nil
	}
	store, err := in.Full.PKCS12()
	if err != nil {
		return Result{}, err
	}
	option := javaTrustStore + path.Join(in.Dir, PKCS12File)
	if user != "" {
		option = user + " " + option
	}
	return Result{
		Files:    []File{{Name: PKCS12File, Mode: fileMode, Data: store}},
		Env:      map[string]string{javaOptions: option},
		Warnings: []string{"java: programs with their own trust store or SSLContext are not covered"},
	}, nil
}
