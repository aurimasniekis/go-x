package elevenlabs

import (
	"context"
	"fmt"
	"net/http"
	"net/url"

	"github.com/aurimasniekis/go-x/speech"
)

// Voice is a voice an account can synthesize with.
type Voice struct {
	// ID is the voice id for [WithVoice].
	ID string `json:"voice_id"`
	// Name is the display name.
	Name string `json:"name"`
	// Category is where the voice comes from, for example "premade",
	// "cloned" or "generated".
	Category string `json:"category"`
	// Description is the voice's description, if any.
	Description string `json:"description"`
	// PreviewURL is a sample of the voice, if any.
	PreviewURL string `json:"preview_url"`
	// Labels holds attributes such as accent, gender and age.
	Labels map[string]string `json:"labels"`
}

// Voices lists the voices of the account, for a settings page. Errors are
// [*speech.ProviderError]s like those of [Client.Synthesize].
func (c Client) Voices(ctx context.Context) ([]Voice, error) {
	cfg := c.c
	if cfg == nil {
		return nil, fmt.Errorf("elevenlabs: use New to create a Client: %w", speech.ErrInvalidOption)
	}
	var out struct {
		Voices []Voice `json:"voices"`
	}
	if err := cfg.doJSON(ctx, http.MethodGet, cfg.endpoint("/v1/voices", url.Values{}, false), "", nil, &out); err != nil {
		return nil, err
	}
	return out.Voices, nil
}
