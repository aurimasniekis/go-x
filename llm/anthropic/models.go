package anthropic

import (
	"context"
	"encoding/json"
	"io"
	"net/url"

	"github.com/aurimasniekis/go-x/llm/core"
)

type wireModel struct {
	ID             string `json:"id"`
	DisplayName    string `json:"display_name"`
	MaxInputTokens *int   `json:"max_input_tokens"`
	MaxTokens      *int   `json:"max_tokens"`
	Capabilities   struct {
		ImageInput        supported `json:"image_input"`
		PDFInput          supported `json:"pdf_input"`
		Thinking          supported `json:"thinking"`
		StructuredOutputs supported `json:"structured_outputs"`
	} `json:"capabilities"`
}

// supported is the {"supported": bool} leaf of the capability tree; a
// missing leaf is unknown.
type supported struct {
	Supported *bool `json:"supported"`
}

func (s supported) tri() core.Tri {
	switch {
	case s.Supported == nil:
		return core.Unknown
	case *s.Supported:
		return core.Yes
	}
	return core.No
}

// Models lists the models the API offers (GET /v1/models, following
// pagination). Streaming, tools, parallel tools and prompt caching are
// reported as supported, being features of the Messages protocol; vision,
// PDF, reasoning and structured output come from the capabilities the API
// reports, and stay unknown when it reports none. Context window and
// maximum output are set when reported. No pricing is ever set.
func (c *Client) Models(ctx context.Context) ([]core.ModelInfo, error) {
	var out []core.ModelInfo
	after := ""
	for range 100 {
		q := url.Values{"limit": {"1000"}}
		if after != "" {
			q.Set("after_id", after)
		}
		resp, key, err := c.open(ctx, "GET", "/v1/models?"+q.Encode(), nil, false)
		if err != nil {
			return nil, err
		}
		data, rerr := io.ReadAll(io.LimitReader(resp.Body, maxBodySize))
		_ = resp.Body.Close()
		if rerr != nil {
			return nil, c.transportError(ctx, rerr, key)
		}
		var pg struct {
			Data    []wireModel `json:"data"`
			HasMore bool        `json:"has_more"`
			LastID  string      `json:"last_id"`
		}
		if err := json.Unmarshal(data, &pg); err != nil {
			return nil, &core.Error{Kind: core.ErrorKindProtocol, Provider: c.name, Message: "malformed model list", Err: err}
		}
		for _, m := range pg.Data {
			out = append(out, core.ModelInfo{
				ID: m.ID, DisplayName: m.DisplayName,
				ContextWindow: m.MaxInputTokens, MaxOutput: m.MaxTokens,
				Capabilities: core.Capabilities{
					Streaming: core.Yes, Tools: core.Yes, ParallelTools: core.Yes, PromptCache: core.Yes,
					Vision: m.Capabilities.ImageInput.tri(), PDF: m.Capabilities.PDFInput.tri(),
					Reasoning: m.Capabilities.Thinking.tri(), StructuredOutput: m.Capabilities.StructuredOutputs.tri(),
				},
			})
		}
		if !pg.HasMore || pg.LastID == "" {
			return out, nil
		}
		after = pg.LastID
	}
	return nil, &core.Error{Kind: core.ErrorKindProtocol, Provider: c.name, Message: "model list has more than 100 pages"}
}

var (
	_ core.Provider    = (*Client)(nil)
	_ core.ModelLister = (*Client)(nil)
)
