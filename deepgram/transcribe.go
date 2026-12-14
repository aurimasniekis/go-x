package deepgram

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/speech"
)

// Transcribe converts a whole recording to text with the pre-recorded API
// (POST /v1/listen; [DefaultModel] unless [WithModel] says otherwise),
// uploading p as a mono WAV file at [WithSampleRate]. The transcript has
// words with timing and, when the server names it, the language
// ([WithLanguage] fixes it, [WithDetectLanguage] asks for detection). Audio
// without speech gives an empty [speech.Transcript]; empty p makes no
// request. Failures are [*speech.ProviderError]s; a canceled ctx returns an
// error wrapping the context's.
func (c Client) Transcribe(ctx context.Context, p audio.PCM) (speech.Transcript, error) {
	cfg := c.c
	if cfg == nil {
		return speech.Transcript{}, fmt.Errorf("deepgram: use New to create a Client: %w", speech.ErrInvalidOption)
	}
	if len(p.Samples) == 0 {
		return speech.Transcript{}, nil
	}
	if p.Rate != cfg.rate {
		p = p.Resample(cfg.rate)
	}
	q := cfg.query()
	if cfg.detect && cfg.lang == "" {
		q.Set("detect_language", "true")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.endpointURL("/v1/listen", q, false), bytes.NewReader(p.WAV()))
	if err != nil {
		return speech.Transcript{}, fmt.Errorf("deepgram: build request: %w", cfg.scrubErr(err))
	}
	req.Header.Set("Authorization", "Token "+cfg.key)
	req.Header.Set("Content-Type", "audio/wav")
	req.Header.Set("Accept", "application/json")
	resp, err := cfg.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return speech.Transcript{}, fmt.Errorf("deepgram: %w", ctx.Err())
		}
		pe := cfg.providerErr(0, "", cfg.scrubErr(err).Error())
		pe.Err = speech.ErrUnavailable
		return speech.Transcript{}, fmt.Errorf("deepgram: request: %w", pe)
	}
	if resp.StatusCode >= 300 {
		return speech.Transcript{}, cfg.httpError(resp)
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		Results struct {
			Channels []wireChannel `json:"channels"`
		} `json:"results"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponse)).Decode(&out); err != nil {
		pe := cfg.providerErr(resp.StatusCode, "decode", "undecodable response: "+cfg.scrubErr(err).Error())
		pe.Err = speech.ErrUnavailable
		return speech.Transcript{}, fmt.Errorf("deepgram: decode response: %w", pe)
	}
	cfg.report("seconds", p.Duration().Seconds())
	var tr speech.Transcript
	tr.Language = cfg.lang
	if tr.Language == "multi" {
		tr.Language = ""
	}
	if len(out.Results.Channels) == 0 {
		return tr, nil
	}
	ch := out.Results.Channels[0]
	alt := ch.best()
	tr.Text = alt.Transcript
	tr.Words = words(alt.Words)
	switch {
	case ch.DetectedLanguage != "":
		tr.Language = ch.DetectedLanguage
	case len(alt.Languages) > 0:
		tr.Language = alt.Languages[0]
	}
	return tr, nil
}
