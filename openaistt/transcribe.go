package openaistt

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/speech"
)

// maxResponse bounds the size of a response body that is read.
const maxResponse = 16 << 20

// Transcribe converts a whole recording to text, uploading p as a mono WAV
// file ([WithRate], 16 kHz by default). Audio without speech gives an empty
// [speech.Transcript]; empty p makes no request. A recording whose WAV would
// exceed 25 MiB (about 13 minutes at 16 kHz) fails with
// [speech.ErrInvalidRequest] before any request is made: cut it with
// [speech.Segmented] instead.
func (c Client) Transcribe(ctx context.Context, p audio.PCM) (speech.Transcript, error) {
	cfg := c.c
	if cfg == nil {
		return speech.Transcript{}, fmt.Errorf("openaistt: use New to create a Client: %w", speech.ErrInvalidOption)
	}
	if len(p.Samples) == 0 {
		return speech.Transcript{}, nil
	}
	if err := ctx.Err(); err != nil {
		return speech.Transcript{}, fmt.Errorf("openaistt: %w", err)
	}
	if p.Rate != cfg.rate {
		p = p.Resample(cfg.rate)
	}
	if len(p.Samples)*2 > maxUpload {
		return speech.Transcript{}, &speech.ProviderError{
			Provider: cfg.name, Message: "recording exceeds the 25 MiB upload limit", Err: speech.ErrInvalidRequest,
		}
	}
	body, contentType, err := cfg.form(p)
	if err != nil {
		return speech.Transcript{}, err
	}
	var out wireResult
	if err := cfg.post(ctx, contentType, body, &out); err != nil {
		return speech.Transcript{}, err
	}
	cfg.report(p.Duration().Seconds())
	tr := speech.Transcript{Text: strings.TrimSpace(out.Text), Language: out.Language}
	if tr.Language == "" {
		tr.Language = cfg.lang
	}
	for _, w := range out.Words {
		tr.Words = append(tr.Words, speech.Word{
			Text:  strings.TrimSpace(w.Word),
			Start: time.Duration(w.Start * float64(time.Second)),
			End:   time.Duration(w.End * float64(time.Second)),
		})
	}
	return tr, nil
}

// wireResult is the JSON of a transcription response; verbose_json adds the
// language and words. Unknown fields are ignored.
type wireResult struct {
	Text     string `json:"text"`
	Language string `json:"language"`
	Words    []struct {
		Word  string  `json:"word"`
		Start float64 `json:"start"`
		End   float64 `json:"end"`
	} `json:"words"`
}

// form builds the multipart body of a request.
func (c *config) form(p audio.PCM) (*bytes.Buffer, string, error) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	field := func(k, v string) { _ = mw.WriteField(k, v) }
	if c.model != "" {
		field("model", c.model)
	}
	if c.words {
		field("response_format", "verbose_json")
		field("timestamp_granularities[]", "word")
	} else {
		field("response_format", "json")
	}
	if c.lang != "" {
		field("language", c.lang)
	}
	if c.prompt != "" {
		field("prompt", c.prompt)
	}
	if c.temp != nil {
		field("temperature", strconv.FormatFloat(*c.temp, 'g', -1, 64))
	}
	fw, err := mw.CreateFormFile("file", "audio.wav")
	if err != nil {
		return nil, "", fmt.Errorf("openaistt: build request: %w", err)
	}
	_, _ = fw.Write(p.WAV())
	if err := mw.Close(); err != nil {
		return nil, "", fmt.Errorf("openaistt: build request: %w", err)
	}
	return &buf, mw.FormDataContentType(), nil
}

// post sends the upload and decodes the JSON answer into out.
func (c *config) post(ctx context.Context, contentType string, body io.Reader, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+c.path, body)
	if err != nil {
		return fmt.Errorf("openaistt: build request: %w", c.scrubErr(err))
	}
	if c.key != "" {
		req.Header.Set("Authorization", "Bearer "+c.key)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", contentType)
	c.debug("transcribe", "url", c.baseURL+c.path, "model", c.model)
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("openaistt: %w", ctx.Err())
		}
		pe := c.providerErr(0, "", c.scrubErr(err).Error())
		pe.Err = speech.ErrUnavailable
		return fmt.Errorf("openaistt: request: %w", pe)
	}
	if resp.StatusCode >= 300 {
		return c.httpError(resp)
	}
	defer func() { _ = resp.Body.Close() }()
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponse)).Decode(out); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("openaistt: %w", ctx.Err())
		}
		return fmt.Errorf("openaistt: decode response: %w", c.scrubErr(err))
	}
	return nil
}

func (c *config) report(seconds float64) {
	if c.usage != nil && seconds > 0 {
		c.usage(speech.Usage{Service: speech.ServiceSTT, Provider: c.name, Model: c.model, Unit: "seconds", Amount: seconds})
	}
}
