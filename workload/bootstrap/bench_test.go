package bootstrap_test

import (
	"bytes"
	"testing"

	"github.com/aurimasniekis/go-x/workload/bootstrap"
)

func BenchmarkVerify(b *testing.B) {
	content := contentOf(b, "amd64")
	b.SetBytes(int64(len(content)))
	for b.Loop() {
		if _, err := bootstrap.Verify(bytes.NewReader(content), int64(len(content))); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkParseConfig(b *testing.B) {
	document := []byte(`{"protocol":1,"env":{"A":"b","C":"d"},"trust_dir":"/run/trust"}`)
	for b.Loop() {
		if _, err := bootstrap.ParseConfig(document); err != nil {
			b.Fatal(err)
		}
	}
}
