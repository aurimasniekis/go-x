package gemini

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/aurimasniekis/go-x/llm/core"
)

const maxModelPages = 50

type wireModel struct {
	Name                       string   `json:"name"`
	DisplayName                string   `json:"displayName"`
	InputTokenLimit            int      `json:"inputTokenLimit"`
	OutputTokenLimit           int      `json:"outputTokenLimit"`
	SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
	Thinking                   bool     `json:"thinking"`
}

// Models lists the models that support generateContent, following the
// API's pagination. It implements [core.ModelLister]. Streaming is reported
// as supported for every listed model and reasoning for those the API marks
// as thinking models; everything else the API does not state stays
// [core.Unknown]. Pricing is never set. It returns [*core.Error] values like
// the other calls.
func (c *Client) Models(ctx context.Context) ([]core.ModelInfo, error) {
	var out []core.ModelInfo
	token := ""
	for range maxModelPages {
		q := url.Values{"pageSize": {"1000"}}
		if token != "" {
			q.Set("pageToken", token)
		}
		resp, secrets, err := c.send(ctx, http.MethodGet, c.endpoint("models?"+q.Encode()), nil, false)
		if err != nil {
			return nil, err
		}
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBody))
		closeBody(resp)
		if rerr != nil {
			return nil, c.transportError(ctx, rerr, secrets, true)
		}
		var page struct {
			Models        []wireModel `json:"models"`
			NextPageToken string      `json:"nextPageToken"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return nil, protocolError("malformed model list: %v", err)
		}
		for _, m := range page.Models {
			if len(m.SupportedGenerationMethods) > 0 && !slices.Contains(m.SupportedGenerationMethods, "generateContent") {
				continue
			}
			out = append(out, modelInfo(m))
		}
		if page.NextPageToken == "" {
			return out, nil
		}
		token = page.NextPageToken
	}
	return nil, protocolError("the model list has more than %d pages", maxModelPages)
}

func modelInfo(m wireModel) core.ModelInfo {
	info := core.ModelInfo{
		ID:           strings.TrimPrefix(m.Name, "models/"),
		DisplayName:  m.DisplayName,
		Capabilities: core.Capabilities{Streaming: core.Yes},
	}
	if m.Thinking {
		info.Capabilities.Reasoning = core.Yes
	}
	if m.InputTokenLimit > 0 {
		info.ContextWindow = new(m.InputTokenLimit)
	}
	if m.OutputTokenLimit > 0 {
		info.MaxOutput = new(m.OutputTokenLimit)
	}
	return info
}
