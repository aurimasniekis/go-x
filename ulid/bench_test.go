package ulid_test

import (
	"testing"

	"github.com/aurimasniekis/go-x/ulid"
)

func BenchmarkNew(b *testing.B) {
	for b.Loop() {
		_ = ulid.New()
	}
}

func BenchmarkGeneratorNew(b *testing.B) {
	var g ulid.Generator
	for b.Loop() {
		_ = g.New()
	}
}

func BenchmarkGeneratorNewParallel(b *testing.B) {
	var g ulid.Generator
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			_ = g.New()
		}
	})
}

func BenchmarkParse(b *testing.B) {
	s := vectors[0].text
	for b.Loop() {
		if _, err := ulid.Parse(s); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkString(b *testing.B) {
	u := ulid.MustParse(vectors[0].text)
	for b.Loop() {
		_ = u.String()
	}
}

func BenchmarkParseID(b *testing.B) {
	for b.Loop() {
		if _, err := ulid.ParseID[userKind](userText); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkIDString(b *testing.B) {
	id := ulid.MustParseID[userKind](userText)
	for b.Loop() {
		_ = id.String()
	}
}
