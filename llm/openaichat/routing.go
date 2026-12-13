package openaichat

import "encoding/json"

// Routing is OpenRouter's provider-routing preferences, the "provider"
// object of a request. Zero fields are omitted. See the OpenRouter
// documentation for each field's meaning.
type Routing struct {
	// Order lists provider names to try first, in order.
	Order []string `json:"order,omitempty"`
	// Only restricts routing to these providers.
	Only []string `json:"only,omitempty"`
	// Ignore excludes these providers.
	Ignore []string `json:"ignore,omitempty"`
	// AllowFallbacks says whether other providers may be used when the
	// preferred ones fail; nil leaves the default (true).
	AllowFallbacks *bool `json:"allow_fallbacks,omitempty"`
	// RequireParameters limits routing to providers that support every
	// parameter of the request.
	RequireParameters *bool `json:"require_parameters,omitempty"`
	// DataCollection is "allow" or "deny".
	DataCollection string `json:"data_collection,omitempty"`
	// Sort orders providers by "price", "throughput" or "latency".
	Sort string `json:"sort,omitempty"`
	// Quantizations restricts routing to providers serving these
	// quantizations, such as "fp8".
	Quantizations []string `json:"quantizations,omitempty"`
}

// OpenRouterRouting returns r as the JSON value of the "provider" field.
// Put it in [core.Request.Extra] under the key "provider":
//
//	req.Extra = map[string]json.RawMessage{"provider": openaichat.OpenRouterRouting(r)}
func OpenRouterRouting(r Routing) json.RawMessage {
	data, err := json.Marshal(r)
	if err != nil {
		return nil // unreachable: Routing holds only strings, slices and bools
	}
	return data
}
