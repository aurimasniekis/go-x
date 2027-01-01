//go:build integration

package trust_test

import (
	"archive/tar"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"io/fs"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/aurimasniekis/go-x/pki/trust"
)

// checkJava asks the default trust manager of the JVM, which reads the
// javax.net.ssl.trustStore property, whether it accepts the chain in a file.
const checkJava = `import java.io.FileInputStream;
import java.security.KeyStore;
import java.security.cert.CertificateFactory;
import java.security.cert.X509Certificate;
import javax.net.ssl.TrustManagerFactory;
import javax.net.ssl.X509TrustManager;

public class Check {
    public static void main(String[] args) throws Exception {
        var factory = CertificateFactory.getInstance("X.509");
        var leaf = (X509Certificate) factory.generateCertificate(new FileInputStream(args[0]));
        var trust = TrustManagerFactory.getInstance(TrustManagerFactory.getDefaultAlgorithm());
        trust.init((KeyStore) null);
        try {
            ((X509TrustManager) trust.getTrustManagers()[0]).checkServerTrusted(new X509Certificate[] {leaf}, "ECDHE_ECDSA");
            System.out.println("accepted");
        } catch (java.security.cert.CertificateException e) {
            System.out.println("refused");
        }
    }
}
`

// TestIntegrationJava reads the PKCS#12 output with keytool and a JVM. It uses
// the Docker image named by GOX_TRUST_JAVA_IMAGE (for example
// eclipse-temurin:21-jdk), without network in the container, or else keytool and
// java from PATH.
func TestIntegrationJava(t *testing.T) {
	image := os.Getenv("GOX_TRUST_JAVA_IMAGE")
	if image == "" {
		for _, tool := range []string{"keytool", "java"} {
			if _, err := exec.LookPath(tool); err != nil {
				t.Skipf("set GOX_TRUST_JAVA_IMAGE or install a JDK: %v", err)
			}
		}
	}

	root := newCA(t, "Test Root Integration", far)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "server.test"},
		DNSNames:     []string{"server.test"},
		NotBefore:    time.Now().Add(-time.Hour), // the JVM checks against its own clock
		NotAfter:     time.Now().Add(time.Hour),
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}, root.cert, &key.PublicKey, root.key)
	if err != nil {
		t.Fatal(err)
	}

	dir := tempDir(t)
	second := newCA(t, "Test Root Zwei", far)
	store, err := newBundle(t, root.cert, second.cert).PKCS12()
	if err != nil {
		t.Fatal(err)
	}
	other, err := newBundle(t, second.cert).PKCS12()
	if err != nil {
		t.Fatal(err)
	}
	p := trust.Plan{Files: []trust.File{
		{Name: trust.PKCS12File, Data: store},
		{Name: "other.p12", Data: other},
		{Name: "leaf.pem", Data: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})},
		{Name: "Check.java", Data: []byte(checkJava)},
	}}
	if err := p.Write(dir); err != nil {
		t.Fatal(err)
	}

	// run runs a Java tool in dir, or in the image with dir mounted.
	run := func(tool string, args ...string) string {
		t.Helper()
		argv := append([]string{tool}, args...)
		if image != "" {
			argv = append([]string{"docker", "run", "--rm", "--network", "none", "-v", filepath.Clean(dir) + ":/t:ro", "-w", "/t", image}, argv...)
		}
		cmd := exec.CommandContext(t.Context(), argv[0], argv[1:]...)
		cmd.Dir = dir
		cmd.Stdin = strings.NewReader("\n") // keytool asks for a password: there is none
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", tool, err, out)
		}
		return string(out)
	}

	listed := run("keytool", "-list", "-keystore", trust.PKCS12File)
	if !strings.Contains(listed, "contains 2 entries") || strings.Count(listed, "trustedCertEntry") != 2 {
		t.Fatalf("keytool -list:\n%s", listed)
	}
	check := func(name string) string {
		return run("java", "-Djavax.net.ssl.trustStore="+name, "Check.java", "leaf.pem")
	}
	if got := check(trust.PKCS12File); !strings.Contains(got, "accepted") {
		t.Fatalf("with the trust store the server is %s", got)
	}
	if got := check("other.p12"); !strings.Contains(got, "refused") {
		t.Fatalf("with another trust store the server is %s", got)
	}
}

// TestIntegrationSystemCopied applies an overlay the way a writable root does,
// with everything taken from the image's own tree: the overlay from
// SystemOverlays, the public roots from FromImage. The full file is copied over
// the system bundle and the managed CA to the anchor, and the distribution's own
// update command must then keep the managed CA and every public root. It uses
// the Docker images named by GOX_TRUST_SYSTEM_IMAGES, comma separated, which
// need the update command (for example
// eclipse-temurin:21-jdk,fedora:43,eclipse-temurin:21-jdk-alpine). An image
// must be present locally or be pullable.
func TestIntegrationSystemCopied(t *testing.T) {
	images := os.Getenv("GOX_TRUST_SYSTEM_IMAGES")
	if images == "" {
		t.Skip("set GOX_TRUST_SYSTEM_IMAGES to images with the update command")
	}
	managed := newBundle(t, newCA(t, "Test Root Managed", far).cert)
	for _, image := range strings.Split(images, ",") {
		t.Run(image, func(t *testing.T) {
			root := exportImage(t, image)
			public, path, err := trust.FromImage(root)
			if err != nil {
				t.Fatal(err)
			}
			overlays, warnings := trust.SystemOverlays(root)
			if len(overlays) != 1 || len(warnings) != 0 || overlays[0].Anchor == "" {
				t.Fatalf("overlays %+v, warnings %v", overlays, warnings)
			}
			t.Logf("roots from %s (%d), overlay %+v", path, public.Len(), overlays[0])
			plan, err := trust.Prepare(trust.Input{
				Full: public.With(managed), Extra: managed, Dir: "/t", Overlays: overlays,
			}, trust.Defaults()...)
			if err != nil {
				t.Fatal(err)
			}
			dir := tempDir(t)
			if err := plan.Write(dir); err != nil {
				t.Fatal(err)
			}

			const script = `set -e
cp /t/full.pem "$1"
mkdir -p "$(dirname "$2")"
cp /t/extra.pem "$2"
if command -v update-ca-certificates >/dev/null; then update-ca-certificates >/dev/null 2>&1
else update-ca-trust extract; fi
cat "$1"`
			o := overlays[0]
			after := docker(t, "run", "--rm", "--network", "none", "--user", "0", "-v", dir+":/t:ro",
				"--entrypoint", "sh", image, "-c", script, "sh", o.Path, o.Anchor)
			got, _, err := trust.FromImage(fstest.MapFS{"etc/ssl/certs/ca-certificates.crt": {Data: after}})
			if err != nil {
				t.Fatal(err)
			}
			if got.With(managed).Len() != got.Len() {
				t.Error("the managed CA is gone after the update")
			}
			if lost := got.With(public).Len() - got.Len(); lost != 0 {
				t.Errorf("%d of %d public roots are gone after the update", lost, public.Len())
			}
		})
	}
}

// docker runs the docker command and returns what it printed.
func docker(t *testing.T, args ...string) []byte {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "docker", args...)
	var errs strings.Builder
	cmd.Stderr = &errs
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("docker %s: %v\n%s%s", args[0], err, out, errs.String())
	}
	return out
}

// exportImage copies /etc and /usr of an image into a directory, with their
// links, and opens it. Every write goes through an os.Root.
func exportImage(t *testing.T, image string) fs.FS {
	t.Helper()
	id := strings.TrimSpace(string(docker(t, "create", "--network", "none", image, "true")))
	t.Cleanup(func() {
		// The test's context is cancelled by now.
		if err := exec.CommandContext(context.Background(), "docker", "rm", "-f", id).Run(); err != nil {
			t.Errorf("remove container: %v", err)
		}
	})
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })

	archive := filepath.Join(t.TempDir(), "image.tar")
	docker(t, "export", "-o", archive, id)
	f, err := os.Open(archive)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	for r := tar.NewReader(f); ; {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		name := filepath.Clean(h.Name)
		if !strings.HasPrefix(name, "etc") && !strings.HasPrefix(name, "usr") {
			continue
		}
		if err := root.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			t.Fatal(err)
		}
		switch h.Typeflag {
		case tar.TypeDir:
			err = root.MkdirAll(name, 0o700)
		case tar.TypeSymlink:
			err = root.Symlink(h.Linkname, name)
		case tar.TypeReg:
			// Only certificate bundles are read: leave large files empty.
			var data []byte
			if h.Size <= trust.MaxBundleBytes && strings.Contains(name, "ssl") || strings.Contains(name, "pki") {
				if data, err = io.ReadAll(io.LimitReader(r, trust.MaxBundleBytes)); err != nil {
					t.Fatal(err)
				}
			}
			err = root.WriteFile(name, data, 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return root.FS()
}
