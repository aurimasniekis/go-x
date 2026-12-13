package core

// Tri is a three-valued answer: the zero value is [Unknown].
type Tri uint8

// The Tri values.
const (
	// Unknown: not known (or, in a requirement, not needed).
	Unknown Tri = iota
	// Yes: supported (or, in a requirement, needed).
	Yes
	// No: not supported.
	No
)

// String returns "unknown", "yes" or "no".
func (t Tri) String() string {
	switch t {
	case Yes:
		return "yes"
	case No:
		return "no"
	case Unknown:
		return "unknown"
	}
	return "unknown"
}

// Capabilities describes what a model supports, or, from [Requirements],
// what a request needs. The zero value knows nothing.
type Capabilities struct {
	Streaming        Tri `json:"streaming,omitempty"`
	Tools            Tri `json:"tools,omitempty"`
	ParallelTools    Tri `json:"parallel_tools,omitempty"`
	Vision           Tri `json:"vision,omitempty"`
	PDF              Tri `json:"pdf,omitempty"`
	StructuredOutput Tri `json:"structured_output,omitempty"`
	Reasoning        Tri `json:"reasoning,omitempty"`
	PromptCache      Tri `json:"prompt_cache,omitempty"`
}

func (c Capabilities) fields() []struct {
	name string
	v    Tri
} {
	return []struct {
		name string
		v    Tri
	}{
		{"streaming", c.Streaming},
		{"tools", c.Tools},
		{"parallel_tools", c.ParallelTools},
		{"vision", c.Vision},
		{"pdf", c.PDF},
		{"structured_output", c.StructuredOutput},
		{"reasoning", c.Reasoning},
		{"prompt_cache", c.PromptCache},
	}
}

// Requirements derives the capabilities r demonstrably needs, from
// observable facts only: images, documents, tools, a JSON response format,
// reasoning settings and cache breakpoints. Needed capabilities are [Yes];
// all others are [Unknown], meaning "not needed". Streaming is not part of
// a [Request]; set it yourself when you will call Stream.
func Requirements(r *Request) Capabilities {
	var c Capabilities
	if r == nil {
		return c
	}
	scan := func(parts []Part) {
		for _, p := range parts {
			switch p.Kind {
			case PartImage:
				c.Vision = Yes
			case PartDocument:
				c.PDF = Yes
			case PartText, PartToolCall, PartToolResult, PartReasoning, PartSealed, PartRefusal:
			}
			if p.Cache != nil {
				c.PromptCache = Yes
			}
			if p.Kind == PartToolResult && p.ToolResult != nil {
				for _, q := range p.ToolResult.Content {
					if q.Kind == PartImage {
						c.Vision = Yes
					}
				}
			}
			if p.Kind == PartToolCall || p.Kind == PartToolResult {
				c.Tools = Yes
			}
		}
	}
	scan(r.System)
	for _, m := range r.Messages {
		scan(m.Parts)
	}
	if len(r.Tools) > 0 {
		c.Tools = Yes
		if r.ParallelToolCalls != nil && *r.ParallelToolCalls {
			c.ParallelTools = Yes
		}
	}
	if f := r.ResponseFormat; f != nil && f.Kind != FormatText && f.Kind != "" {
		c.StructuredOutput = Yes
	}
	if rc := r.Reasoning; rc != nil && (rc.Enabled == nil || *rc.Enabled) &&
		(rc.Effort != "" && rc.Effort != EffortNone || rc.BudgetTokens != nil || rc.Enabled != nil ||
			rc.Summary || rc.IncludeEncrypted || rc.Adaptive) {
		c.Reasoning = Yes
	}
	return c
}

// Missing compares what c offers with required (from [Requirements]). It
// returns the names of required capabilities c lacks ([No]) and of those it
// cannot confirm ([Unknown]). A router should skip a candidate with any
// missing capability and keep, with a note, one with only unknown ones.
func (c Capabilities) Missing(required Capabilities) (missing, unknown []string) {
	have := c.fields()
	for i, need := range required.fields() {
		if need.v != Yes {
			continue
		}
		switch have[i].v {
		case No:
			missing = append(missing, need.name)
		case Unknown:
			unknown = append(unknown, need.name)
		case Yes:
		}
	}
	return missing, unknown
}
