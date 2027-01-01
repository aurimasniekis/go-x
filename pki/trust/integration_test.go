//go:build integration

package trust_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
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

	dir := t.TempDir()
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

// TestIntegrationSystemCopied applies an overlay the way a writable root does:
// the full file is copied over the system bundle and the managed CA to the
// anchor, and the system's update command must then keep the CA. It uses the
// Docker images named by GOX_TRUST_SYSTEM_IMAGES, comma separated, which need
// the update command (for example eclipse-temurin:21-jdk,fedora:43).
func TestIntegrationSystemCopied(t *testing.T) {
	images := os.Getenv("GOX_TRUST_SYSTEM_IMAGES")
	if images == "" {
		t.Skip("set GOX_TRUST_SYSTEM_IMAGES to images with the update command")
	}
	managed := newBundle(t, newCA(t, "Test Root Managed", far).cert)
	full := managed.With(newBundle(t, newCA(t, "Test Root Public", far).cert))
	// A line of the managed certificate that appears nowhere else.
	line := strings.Split(string(managed.PEM()), "\n")[3]

	var known []trust.Overlay
	for _, path := range []string{"etc/ssl/certs/ca-certificates.crt", "etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem"} {
		o, _ := trust.SystemOverlays(fstest.MapFS{path: {Data: full.PEM()}})
		known = append(known, o...)
	}
	dir := t.TempDir()
	p := trust.Plan{Files: []trust.File{{Name: trust.FullFile, Data: full.PEM()}, {Name: trust.ExtraFile, Data: managed.PEM()}}}
	if err := p.Write(dir); err != nil {
		t.Fatal(err)
	}
	for _, image := range strings.Split(images, ",") {
		script := `if command -v update-ca-certificates >/dev/null; then
  B=` + known[0].Path + `; A=` + known[0].Anchor + `; U=update-ca-certificates
else
  B=` + known[1].Path + `; A=` + known[1].Anchor + `; U="update-ca-trust extract"
fi
cp /t/full.pem $B && cp /t/extra.pem $A && $U >/dev/null && grep -c -- "$1" $B`
		cmd := exec.CommandContext(t.Context(), "docker", "run", "--rm", "--network", "none", "--user", "0",
			"-v", dir+":/t:ro", image, "sh", "-c", script, "sh", line)
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.HasSuffix(strings.TrimSpace(string(out)), "1") {
			t.Errorf("%s: %v\n%s", image, err, out)
		}
	}
}
