package openairesponses_test

import (
	"testing"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/core/coretest"
	"github.com/aurimasniekis/go-x/llm/openairesponses"
)

func TestConformance(t *testing.T) {
	t.Parallel()
	coretest.Conformance(t, func(t *testing.T, s coretest.Scenario) core.Provider {
		t.Helper()
		srv := newRecorder(t, conformanceHandler(s))
		return openairesponses.New(
			openairesponses.WithBaseURL(srv.URL),
			openairesponses.WithAPIKey(s.APIKey),
			openairesponses.WithName("openai-test"),
		)
	})
}
