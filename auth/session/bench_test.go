package session_test

import (
	"testing"

	"github.com/aurimasniekis/go-x/auth/session"
)

func BenchmarkAuthenticate(b *testing.B) {
	e := newEnv(b)
	tok, _ := e.create(b, session.CreateInput{})
	for b.Loop() {
		if _, err := e.m.Authenticate(b.Context(), tok); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkVerifyCSRF(b *testing.B) {
	e := newEnv(b)
	_, s := e.create(b, session.CreateInput{})
	tok := e.m.CSRFToken(s)
	for b.Loop() {
		if !e.m.VerifyCSRF(s, tok) {
			b.Fatal("refused")
		}
	}
}

func BenchmarkSafeRedirect(b *testing.B) {
	for b.Loop() {
		session.SafeRedirect("/projects/42/runs?tab=logs#end", "/login", "/logout")
	}
}
