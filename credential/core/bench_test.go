package credential_test

import (
	"net/http"
	"testing"

	credential "github.com/aurimasniekis/go-x/credential/core"
)

func BenchmarkAttachPool(b *testing.B) {
	broker, err := credential.New([]credential.Binding{pooled(newPool(b, members("a", "b", "c", "d"),
		credential.WithStrategy(credential.LeastRecentlyUsed)))})
	if err != nil {
		b.Fatal(err)
	}
	req, err := http.NewRequestWithContext(b.Context(), http.MethodGet, "https://eu.files.example.com/", nil)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			done, err := broker.Attach(b.Context(), "acme", "api", req.Clone(b.Context()))
			if err != nil {
				b.Error(err)
				return
			}
			done(http.StatusOK)
		}
	})
}

func BenchmarkAttach(b *testing.B) {
	broker, err := credential.New([]credential.Binding{binding(credential.Static(secret))})
	if err != nil {
		b.Fatal(err)
	}
	req, err := http.NewRequestWithContext(b.Context(), http.MethodGet, "https://eu.files.example.com/", nil)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			out := req.Clone(b.Context())
			done, err := broker.Attach(b.Context(), "acme", "api", out)
			if err != nil {
				b.Error(err)
				return
			}
			done(http.StatusOK)
		}
	})
}
