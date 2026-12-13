package openaichat

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/aurimasniekis/go-x/llm/core"
)

type wireModelList struct {
	Data   []wireModel `json:"data"`
	Models []wireModel `json:"models"`
}

type wireModel struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Model         string `json:"model"`
	ContextLength *int   `json:"context_length"`
	MaxModelLen   *int   `json:"max_model_len"`
	ContextWindow *int   `json:"context_window"`
	TopProvider   *struct {
		MaxCompletionTokens *int `json:"max_completion_tokens"`
	} `json:"top_provider"`
	Pricing *struct {
		Prompt     string `json:"prompt"`
		Completion string `json:"completion"`
		CacheRead  string `json:"input_cache_read"`
		CacheWrite string `json:"input_cache_write"`
	} `json:"pricing"`
	SupportedParameters []string `json:"supported_parameters"`
	Architecture        *struct {
		InputModalities []string `json:"input_modalities"`
	} `json:"architecture"`
}

// Models lists the models the endpoint serves, from the dialect's
// ModelsPath (default "/models"). It accepts the OpenAI shape ({"data":
// [...]}) and the shape of {"models": [...]} servers, and keeps what the
// server reports: context window, and for OpenRouter prices (converted from
// per-token to per-million-token exact decimals) and the capabilities
// implied by its supported parameters and input modalities. Everything the
// server does not report is unknown. It returns the same errors as
// [Client.Generate]. It is safe for concurrent use.
func (c *Client) Models(ctx context.Context) ([]core.ModelInfo, error) {
	resp, key, err := c.roundTrip(ctx, http.MethodGet, c.dialect.modelsPath(), nil, "application/json")
	if err != nil {
		return nil, err
	}
	defer closeBody(resp)
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBody))
	if err != nil {
		return nil, c.transportError(ctx, err, key)
	}
	var list wireModelList
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, &core.Error{
			Kind: core.ErrorKindProtocol, Provider: c.Name(), Executed: true,
			Message: "the model list is not valid JSON", Err: err,
		}
	}
	items := list.Data
	if len(items) == 0 {
		items = list.Models
	}
	out := make([]core.ModelInfo, 0, len(items))
	for i := range items {
		if mi, ok := items[i].info(); ok {
			out = append(out, mi)
		}
	}
	return out, nil
}

func (m *wireModel) info() (core.ModelInfo, bool) {
	id := firstNonEmpty(m.ID, firstNonEmpty(m.Model, m.Name))
	if id == "" {
		return core.ModelInfo{}, false
	}
	mi := core.ModelInfo{ID: id, ContextWindow: m.ContextLength}
	if m.Name != "" && m.Name != id {
		mi.DisplayName = m.Name
	}
	for _, w := range []*int{m.MaxModelLen, m.ContextWindow} {
		if mi.ContextWindow == nil {
			mi.ContextWindow = w
		}
	}
	if m.TopProvider != nil {
		mi.MaxOutput = m.TopProvider.MaxCompletionTokens
	}
	if p := m.Pricing; p != nil {
		in, ok1 := perMillion(p.Prompt)
		out, ok2 := perMillion(p.Completion)
		if ok1 && ok2 {
			mi.Pricing = &core.Pricing{Currency: "USD", Input: in, Output: out}
			if r, ok := perMillion(p.CacheRead); ok {
				mi.Pricing.CacheRead = r
			}
			if r, ok := perMillion(p.CacheWrite); ok {
				mi.Pricing.CacheWrite = r
			}
		}
	}
	if len(m.SupportedParameters) > 0 {
		has := func(names ...string) core.Tri {
			for _, p := range m.SupportedParameters {
				if slices.Contains(names, p) {
					return core.Yes
				}
			}
			return core.No
		}
		mi.Capabilities.Tools = has("tools")
		mi.Capabilities.Reasoning = has("reasoning", "include_reasoning")
		mi.Capabilities.StructuredOutput = has("structured_outputs", "response_format")
	}
	if a := m.Architecture; a != nil && len(a.InputModalities) > 0 {
		has := func(name string) core.Tri {
			if slices.Contains(a.InputModalities, name) {
				return core.Yes
			}
			return core.No
		}
		mi.Capabilities.Vision = has("image")
		mi.Capabilities.PDF = has("file")
	}
	return mi, true
}

// perMillion converts a per-token decimal such as "0.000003" to the exact
// per-million-token decimal "3". It reports false for anything that is not
// a plain non-negative decimal.
func perMillion(perToken string) (core.Rate, bool) {
	whole, frac, _ := strings.Cut(strings.TrimSpace(perToken), ".")
	if whole == "" && frac == "" {
		return "", false
	}
	digits := func(s string) bool {
		for i := range len(s) {
			if s[i] < '0' || s[i] > '9' {
				return false
			}
		}
		return true
	}
	if !digits(whole) || !digits(frac) {
		return "", false
	}
	for len(frac) < 6 {
		frac += "0"
	}
	whole += frac[:6]
	frac = strings.TrimRight(frac[6:], "0")
	whole = strings.TrimLeft(whole, "0")
	if whole == "" {
		whole = "0"
	}
	if frac != "" {
		whole += "." + frac
	}
	return core.Rate(whole), true
}
