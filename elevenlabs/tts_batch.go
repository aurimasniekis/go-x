package elevenlabs

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/speech"
)

// maxResponse bounds a JSON response body (base64 audio included).
const maxResponse = 256 << 20

// Synthesize speaks a whole text and returns the audio with per-character
// alignment ([speech.Line.Align], timed from the start of the audio), using
// the with-timestamps HTTP endpoint of the Text to Speech API, or of the Text
// to Dialog API for v3 and v4 models. For other models audio tags are
// removed from the text, and [speech.Line.Text] is the text actually sent.
// Text without anything to speak returns an empty line without a request.
//
// Failures are [*speech.ProviderError]s that match the sentinels of package
// speech: 401 and invalid keys are [speech.ErrUnauthorized], quota errors
// [speech.ErrQuotaExceeded], 429 [speech.ErrRateLimited] and 5xx
// [speech.ErrUnavailable]. The voice is required ([WithVoice]).
func (c Client) Synthesize(ctx context.Context, text string) (*speech.Line, error) {
	cfg := c.c
	if cfg == nil {
		return nil, fmt.Errorf("elevenlabs: use New to create a Client: %w", speech.ErrInvalidOption)
	}
	if cfg.voice == "" {
		return nil, fmt.Errorf("elevenlabs: no voice (WithVoice): %w", speech.ErrInvalidOption)
	}
	dlg := isDialogue(cfg.model)
	if !dlg {
		text = speech.StripTags(text)
	}
	if text == "" {
		return &speech.Line{Audio: audio.PCM{Rate: cfg.rate}}, nil
	}
	q := url.Values{"output_format": {"pcm_" + strconv.Itoa(cfg.rate)}}
	var path string
	var body map[string]any
	if dlg {
		path = "/v1/text-to-dialogue/with-timestamps" //nolint:misspell // vendor endpoint name
		body = map[string]any{
			"model_id": cfg.model,
			"inputs":   []map[string]string{{"text": text, "voice_id": cfg.voice}},
		}
	} else {
		path = "/v1/text-to-speech/" + url.PathEscape(cfg.voice) + "/with-timestamps"
		body = map[string]any{"text": text, "model_id": cfg.model}
		if cfg.settings != nil {
			body["voice_settings"] = cfg.settings
		}
		if cfg.lang != "" {
			body["language_code"] = cfg.lang
		}
	}
	b, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("elevenlabs: encode request: %w", err)
	}
	var m wireMsg
	if err := cfg.doJSON(ctx, http.MethodPost, cfg.endpoint(path, q, false), "application/json", bytes.NewReader(b), &m); err != nil {
		return nil, err
	}
	dec := pcmDecoder{rate: cfg.rate}
	pcm, err := dec.decode(m.audio())
	if err != nil {
		return nil, err
	}
	cfg.report(speech.ServiceTTS, cfg.model, "characters", float64(utf8.RuneCountInString(text)))
	return &speech.Line{Text: text, Audio: pcm, Align: m.alignment().chars(0)}, nil
}

// doJSON sends a request and decodes the JSON response into out.
func (c *config) doJSON(ctx context.Context, method, u, contentType string, body io.Reader, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return fmt.Errorf("elevenlabs: build request: %w", c.scrubErr(err))
	}
	req.Header.Set("xi-api-key", c.key)
	req.Header.Set("Accept", "application/json")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("elevenlabs: %w", ctx.Err())
		}
		pe := c.providerErr(0, "", c.scrubErr(err).Error())
		pe.Err = speech.ErrUnavailable
		return fmt.Errorf("elevenlabs: request: %w", pe)
	}
	if resp.StatusCode >= 300 {
		return c.httpError(resp)
	}
	defer func() { _ = resp.Body.Close() }()
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponse)).Decode(out); err != nil {
		return fmt.Errorf("elevenlabs: decode response: %w", c.scrubErr(err))
	}
	return nil
}
