package elevenlabs

import (
	"bytes"
	"context"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/url"
	"time"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/speech"
)

// Transcribe converts a whole recording to text with the Speech to Text API
// (model [DefaultTranscribeModel] unless [WithTranscribeModel] says
// otherwise), uploading p as a 16 kHz WAV file. The transcript has words with
// timing and the detected language ([WithLanguage] fixes it). Audio without
// speech gives an empty [speech.Transcript]; empty p makes no request.
func (c Client) Transcribe(ctx context.Context, p audio.PCM) (speech.Transcript, error) {
	cfg := c.c
	if cfg == nil {
		return speech.Transcript{}, fmt.Errorf("elevenlabs: use New to create a Client: %w", speech.ErrInvalidOption)
	}
	if len(p.Samples) == 0 {
		return speech.Transcript{}, nil
	}
	if p.Rate != scribeRate {
		p = p.Resample(scribeRate)
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("model_id", cfg.txModel)
	_ = mw.WriteField("timestamps_granularity", "word")
	_ = mw.WriteField("tag_audio_events", "false")
	if cfg.lang != "" {
		_ = mw.WriteField("language_code", cfg.lang)
	}
	fw, err := mw.CreateFormFile("file", "audio.wav")
	if err != nil {
		return speech.Transcript{}, fmt.Errorf("elevenlabs: build request: %w", err)
	}
	_, _ = fw.Write(p.WAV())
	if err := mw.Close(); err != nil {
		return speech.Transcript{}, fmt.Errorf("elevenlabs: build request: %w", err)
	}
	var out struct {
		Language string `json:"language_code"`
		Text     string `json:"text"`
		Words    []struct {
			Text    string  `json:"text"`
			Start   float64 `json:"start"`
			End     float64 `json:"end"`
			Type    string  `json:"type"`
			Speaker string  `json:"speaker_id"`
		} `json:"words"`
	}
	u := cfg.endpoint("/v1/speech-to-text", url.Values{}, false)
	if err := cfg.doJSON(ctx, http.MethodPost, u, mw.FormDataContentType(), &buf, &out); err != nil {
		return speech.Transcript{}, err
	}
	cfg.report(speech.ServiceSTT, cfg.txModel, "seconds", p.Duration().Seconds())
	tr := speech.Transcript{Text: out.Text, Language: out.Language}
	for _, w := range out.Words {
		if w.Type != "" && w.Type != "word" {
			continue
		}
		tr.Words = append(tr.Words, speech.Word{
			Text:    w.Text,
			Start:   time.Duration(w.Start * float64(time.Second)),
			End:     time.Duration(w.End * float64(time.Second)),
			Speaker: w.Speaker,
		})
	}
	return tr, nil
}
