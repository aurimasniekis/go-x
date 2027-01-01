package trust_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing/fstest"
	"time"

	"github.com/aurimasniekis/go-x/pki/trust"
)

// Two throwaway roots: one stands for the public roots of an image, the other
// for your own CA.
const publicPEM = `-----BEGIN CERTIFICATE-----
MIIBZDCCAQmgAwIBAgIBATAKBggqhkjOPQQDAjAYMRYwFAYDVQQDEw1UZXN0IFJv
b3QgT25lMCAXDTAwMDEwMTAwMDAwMFoYDzIxMDAwMTAxMDAwMDAwWjAYMRYwFAYD
VQQDEw1UZXN0IFJvb3QgT25lMFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAE/TjK
iTY8Kdwk6zrNuQznPn7HkpnGyIMaVfiITrr4HUaPvTxenED5J6VFpn2fGhqzoaBE
Fvy+ix8iEX/OPaTx86NCMEAwDgYDVR0PAQH/BAQDAgIEMA8GA1UdEwEB/wQFMAMB
Af8wHQYDVR0OBBYEFFBL3e9iJPjroc9UFP+L0Dfrl+jJMAoGCCqGSM49BAMCA0kA
MEYCIQDF8LfTyN3LBMag7HdeiHZwcJsxJvmfACdnGJ1L33VILAIhAKFQx7rA1tNc
HYo4MwkGuS7DYLP/c2wua/p56WzCL1Id
-----END CERTIFICATE-----
`

const managedPEM = `-----BEGIN CERTIFICATE-----
MIIBaDCCAQ+gAwIBAgIBAjAKBggqhkjOPQQDAjAbMRkwFwYDVQQDDBBUZXN0IFJv
b3QgWnfDtmxmMCAXDTAwMDEwMTAwMDAwMFoYDzIxMDAwMTAxMDAwMDAwWjAbMRkw
FwYDVQQDDBBUZXN0IFJvb3QgWnfDtmxmMFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcD
QgAETXaJp+SDWcnAPrXT+IF3TQWlPz6F7DxFV9HhPdmEt4F/Ok4U9R8ocNmudBn0
2MLki2XDdkFR6En5fB5hKmx1oaNCMEAwDgYDVR0PAQH/BAQDAgIEMA8GA1UdEwEB
/wQFMAMBAf8wHQYDVR0OBBYEFOwbY1Nxki3AMPwufqJITEFuR4DPMAoGCCqGSM49
BAMCA0cAMEQCIHEoAGFU/7X3MSXMsZBl0P8Gx53hgn2CZCNibyR5lX8nAiAX2afv
bv93tnjGtOiP1Bt7GC931mS/Yll7aBwdrRpQOg==
-----END CERTIFICATE-----
`

// exampleImage is the root directory of an image with a Debian system bundle.
var exampleImage = fstest.MapFS{
	"etc/ssl/certs/ca-certificates.crt": {Data: []byte(publicPEM), Mode: 0o644},
}

// Make the trust files and variables for a program that runs in an image.
func Example() {
	public, path, err := trust.FromImage(exampleImage)
	if err != nil {
		panic(err)
	}
	managed, err := trust.ParsePEM([]byte(managedPEM))
	if err != nil {
		panic(err)
	}
	overlays, _ := trust.SystemOverlays(exampleImage)

	plan, err := trust.Prepare(trust.Input{
		Full:     public.With(managed),
		Extra:    managed,
		Dir:      "/run/trust",
		Env:      map[string]string{"AWS_CA_BUNDLE": "/etc/my-own.pem"},
		Overlays: overlays,
	}, trust.Defaults()...)
	if err != nil {
		panic(err)
	}
	dir, err := os.MkdirTemp("", "trust")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if err := plan.Write(filepath.Join(dir, "trust")); err != nil { // mount it at /run/trust
		panic(err)
	}

	fmt.Println("public roots from", path)
	for _, f := range plan.Files {
		fmt.Println("file", f.Name)
	}
	for _, name := range []string{"SSL_CERT_FILE", "NODE_EXTRA_CA_CERTS", "AWS_CA_BUNDLE"} {
		fmt.Printf("%s=%q\n", name, plan.Env[name])
	}
	fmt.Println(plan.Overlays[0].File, "over", plan.Overlays[0].Path)
	for _, w := range plan.Warnings {
		fmt.Println(w)
	}
	// Output:
	// public roots from /etc/ssl/certs/ca-certificates.crt
	// file extra.pem
	// file full.pem
	// file trust.p12
	// SSL_CERT_FILE="/run/trust/full.pem"
	// NODE_EXTRA_CA_CERTS="/run/trust/extra.pem"
	// AWS_CA_BUNDLE=""
	// full.pem over /etc/ssl/certs/ca-certificates.crt
	// curl: programs that use libcurl do not read CURL_CA_BUNDLE; they need the system bundle
	// aws: AWS_CA_BUNDLE is set by the user; left as is
	// java: programs with their own trust store or SSLContext are not covered
}

// A bundle holds certificates only; input with a key is refused.
func ExampleParsePEM() {
	_, err := trust.ParsePEM([]byte(managedPEM + "-----BEGIN PRIVATE KEY-----\n"))
	fmt.Println(err)
	// Output: trust: input holds a private key
}

// New takes parsed certificates, such as the roots your CA reports.
func ExampleNew() {
	parsed, err := trust.ParsePEM([]byte(managedPEM))
	if err != nil {
		panic(err)
	}
	root := parsed.Certificates()[0]
	b, err := trust.New(root, root)
	if err != nil {
		panic(err)
	}
	fmt.Println(b.Len(), "certificate")
	fmt.Println(len(b.Expired(time.Date(2101, 1, 1, 0, 0, 0, 0, time.UTC))), "expired by 2101")
	// Output:
	// 1 certificate
	// 1 expired by 2101
}

// FromImage reads the public roots an image came with.
func ExampleFromImage() {
	b, path, err := trust.FromImage(exampleImage)
	if err != nil {
		panic(err)
	}
	fmt.Println(b.Len(), path, b.Skipped())
	// Output: 1 /etc/ssl/certs/ca-certificates.crt 0
}

// SystemOverlays says where an image keeps the bundle programs read unasked.
func ExampleSystemOverlays() {
	overlays, warnings := trust.SystemOverlays(exampleImage)
	for _, o := range overlays {
		fmt.Println(o.Path, "anchor:", o.Anchor)
	}
	fmt.Println(len(warnings), "warnings")
	// Output:
	// /etc/ssl/certs/ca-certificates.crt anchor: /usr/local/share/ca-certificates/managed-ca.crt
	// 0 warnings
}

// Write replaces each file atomically; here into a directory to be mounted.
func ExamplePlan_Write() {
	dir, err := os.MkdirTemp("", "trust")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	plan := trust.Plan{Files: []trust.File{{Name: trust.ExtraFile, Data: []byte(managedPEM)}}}
	if err := plan.Write(filepath.Join(dir, "trust")); err != nil {
		panic(err)
	}
	info, err := os.Stat(filepath.Join(dir, "trust", trust.ExtraFile))
	if err != nil {
		panic(err)
	}
	fmt.Println(info.Size() == int64(len(managedPEM)))
	// Output: true
}

// ruby is an adapter of an application, for a tool the built-in ones leave out.
type ruby struct{}

func (ruby) Name() string { return "ruby" }

func (ruby) Adapt(in trust.Input) (trust.Result, error) {
	return trust.Result{
		Files: []trust.File{{Name: trust.FullFile, Mode: 0o644, Data: in.Full.PEM()}},
		Env:   map[string]string{"BUNDLE_SSL_CA_CERT": in.Dir + "/" + trust.FullFile},
	}, nil
}

// Add an adapter of your own, and leave a built-in one out by its name.
func ExampleAdapter() {
	managed, err := trust.ParsePEM([]byte(managedPEM))
	if err != nil {
		panic(err)
	}
	adapters := slices.DeleteFunc(trust.Defaults(), func(a trust.Adapter) bool { return a.Name() == "java" })
	adapters = append(adapters, ruby{})

	plan, err := trust.Prepare(trust.Input{Full: managed, Extra: managed, Dir: "/run/trust"}, adapters...)
	if err != nil {
		panic(err)
	}
	fmt.Println(plan.Env["BUNDLE_SSL_CA_CERT"])
	fmt.Println(plan.Env["JAVA_TOOL_OPTIONS"] == "")
	// Output:
	// /run/trust/full.pem
	// true
}

// Variables covers a program the built-in adapters leave out. Say Full if its
// variable replaces what the program trusts, Extra if it adds to it.
func ExampleVariables() {
	managed, err := trust.ParsePEM([]byte(managedPEM))
	if err != nil {
		panic(err)
	}
	public, err := trust.ParsePEM([]byte(publicPEM))
	if err != nil {
		panic(err)
	}
	plan, err := trust.Prepare(
		trust.Input{Full: public.With(managed), Extra: managed, Dir: "/run/trust"},
		trust.Variables("nix", trust.Full, "NIX_SSL_CERT_FILE"),
	)
	if err != nil {
		panic(err)
	}
	fmt.Println(plan.Env["NIX_SSL_CERT_FILE"])
	// Output: /run/trust/full.pem
}

// Serve the current roots to machines that poll for them.
func ExampleHandler() {
	managed, err := trust.ParsePEM([]byte(managedPEM))
	if err != nil {
		panic(err)
	}
	h := trust.Handler(func(context.Context) (trust.Bundle, error) { return managed, nil })

	first := httptest.NewRecorder()
	h.ServeHTTP(first, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/roots.pem", nil))
	body, err := io.ReadAll(first.Result().Body)
	if err != nil {
		panic(err)
	}
	fmt.Println(first.Code, bytes.Equal(body, managed.PEM()))

	again := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/roots.pem", nil)
	again.Header.Set("If-None-Match", first.Header().Get("ETag"))
	second := httptest.NewRecorder()
	h.ServeHTTP(second, again)
	fmt.Println(second.Code)
	// Output:
	// 200 true
	// 304
}
