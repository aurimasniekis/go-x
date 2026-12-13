package anthropic

import (
	"net/http"
	"strconv"
	"time"

	"github.com/aurimasniekis/go-x/llm/core"
)

// rateLimits parses the anthropic-ratelimit-requests-* and
// anthropic-ratelimit-tokens-* headers. It returns nil when none is sent.
func rateLimits(h http.Header) *core.RateLimits {
	rl := &core.RateLimits{}
	n := func(name string) *int64 {
		v, err := strconv.ParseInt(h.Get(name), 10, 64)
		if err != nil {
			return nil
		}
		return &v
	}
	t := func(name string) *time.Time {
		v, err := time.Parse(time.RFC3339, h.Get(name))
		if err != nil {
			return nil
		}
		return &v
	}
	rl.RequestsLimit = n("anthropic-ratelimit-requests-limit")
	rl.RequestsRemaining = n("anthropic-ratelimit-requests-remaining")
	rl.RequestsReset = t("anthropic-ratelimit-requests-reset")
	rl.TokensLimit = n("anthropic-ratelimit-tokens-limit")
	rl.TokensRemaining = n("anthropic-ratelimit-tokens-remaining")
	rl.TokensReset = t("anthropic-ratelimit-tokens-reset")
	if *rl == (core.RateLimits{}) {
		return nil
	}
	return rl
}
