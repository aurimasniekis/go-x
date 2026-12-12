//go:build integration

package headless_test

// Integration tests against a real claude CLI. They call the model and
// cost money, so they run only with -tags integration and only when
// HEADLESS_CLAUDE_BIN names the claude binary:
//
//	HEADLESS_CLAUDE_BIN=claude go test -tags integration -run Integration .
//
// Each run uses haiku, one turn and a budget of $0.05, with no tools and
// no session persistence. The CLI must be logged in or have
// ANTHROPIC_API_KEY set.

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/claude/headless"
)

// integrationClient returns a Client for the real CLI, or skips.
func integrationClient(t *testing.T) *headless.Client {
	t.Helper()
	bin := os.Getenv("HEADLESS_CLAUDE_BIN")
	if bin == "" {
		t.Skip("HEADLESS_CLAUDE_BIN is not set")
	}
	minimum, err := headless.ParseVersion(headless.MinimumVersion)
	if err != nil {
		t.Fatal(err)
	}
	return headless.New(
		headless.WithBinary(bin),
		headless.WithModel("haiku"),
		headless.WithMaxTurns(1),
		headless.WithMaxBudgetUSD(0.05),
		headless.WithTools(),
		headless.WithNoSessionPersistence(),
		headless.WithMinVersion(minimum),
	)
}

func TestIntegrationVersion(t *testing.T) {
	t.Parallel()
	c := integrationClient(t)
	v, err := c.Version(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("claude %s (tested with %s)", v, headless.TestedVersion)
}

func TestIntegrationRun(t *testing.T) {
	t.Parallel()
	c := integrationClient(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	var init *headless.SystemInit
	var result *headless.Result
	for m, err := range c.Query(ctx, "Reply with exactly the word: pong") {
		if err != nil {
			t.Fatal(err)
		}
		switch m := m.(type) {
		case *headless.SystemInit:
			init = m
		case *headless.Result:
			result = m
		case *headless.Unknown:
			t.Logf("unknown message type %q: %s", m.Kind, m.Raw())
		}
	}
	if init == nil || init.SessionID == "" {
		t.Fatal("no init message")
	}
	if result == nil || !strings.Contains(strings.ToLower(result.Result), "pong") {
		t.Fatalf("result = %+v", result)
	}
	if result.TotalCostUSD <= 0 || result.SessionID != init.SessionID {
		t.Errorf("result cost %v, session %q; init session %q", result.TotalCostUSD, result.SessionID, init.SessionID)
	}
}

func TestIntegrationSession(t *testing.T) {
	t.Parallel()
	c := integrationClient(t)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	s, err := c.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	}()
	if ir := s.Initialize(); ir == nil {
		t.Fatal("no initialize response")
	}
	if _, err := s.MCPStatus(ctx); err != nil {
		t.Error(err)
	}
	if err := s.SetPermissionMode(ctx, headless.PermissionPlan); err != nil {
		t.Error(err)
	}
	res, err := s.Ask(ctx, "Reply with exactly the word: one")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ToLower(res.Result), "one") {
		t.Errorf("first result = %q", res.Result)
	}
	if s.SessionID() == "" {
		t.Error("no session ID after a turn")
	}
}

func TestIntegrationUnknownFlag(t *testing.T) {
	t.Parallel()
	c := integrationClient(t)
	_, err := c.Run(t.Context(), "unused", headless.WithArgs("--no-such-flag-for-headless"))
	if !errors.Is(err, headless.ErrUnsupportedFlag) {
		t.Fatalf("Run = %v, want ErrUnsupportedFlag", err)
	}
}
