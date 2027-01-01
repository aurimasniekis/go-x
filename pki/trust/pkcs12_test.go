package trust_test

import (
	"bytes"
	"flag"
	"os"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/pki/trust"
)

var update = flag.Bool("update", false, "rewrite testdata/trust.p12")

// testdata/roots.pem holds two throwaway roots without their keys; one has a
// name outside ASCII.
func TestPKCS12Golden(t *testing.T) {
	t.Parallel()
	b, err := trust.ParsePEM(readFile(t, "testdata/roots.pem"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := b.PKCS12()
	if err != nil {
		t.Fatal(err)
	}
	if *update {
		if err := os.WriteFile("testdata/trust.p12", got, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(got, readFile(t, "testdata/trust.p12")) {
		t.Fatal("PKCS#12 output changed; run the integration test before -update")
	}
}

// Long names are cut, and a certificate without a common name has an alias too.
func TestPKCS12Names(t *testing.T) {
	t.Parallel()
	long := newCA(t, strings.Repeat("n", 300), far).cert
	unnamed := newCA(t, "", far).cert
	out, err := newBundle(t, long, unnamed).PKCS12()
	if err != nil {
		t.Fatal(err)
	}
	// BMPString: two bytes a character.
	if !bytes.Contains(out, bytes.Repeat([]byte{0, 'n'}, 64)) || bytes.Contains(out, bytes.Repeat([]byte{0, 'n'}, 65)) {
		t.Fatal("the name is not cut at 64 characters")
	}
}
