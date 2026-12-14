package elevenlabs

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/speech"
)

// wireAlignment is the character alignment of an audio message. The API
// spells the keys in camelCase on WebSockets and snake_case in HTTP
// responses; both are read.
type wireAlignment struct {
	Chars   []string  `json:"chars"`
	Starts  []float64 `json:"charStartTimesMs"`
	Durs    []float64 `json:"charDurationsMs"`
	StartsS []float64 `json:"char_start_times_ms"`
	DursS   []float64 `json:"char_durations_ms"`
}

// chars converts the alignment to [speech.Char]s shifted by offset.
func (a *wireAlignment) chars(offset time.Duration) []speech.Char {
	if a == nil {
		return nil
	}
	starts, durs := a.Starts, a.Durs
	if len(starts) == 0 {
		starts, durs = a.StartsS, a.DursS
	}
	n := min(len(a.Chars), len(starts), len(durs))
	out := make([]speech.Char, 0, n)
	for i := range n {
		var r rune
		for _, c := range a.Chars[i] {
			r = c
			break
		}
		if r == 0 {
			continue
		}
		start := offset + ms(starts[i])
		out = append(out, speech.Char{R: r, Start: start, End: start + ms(durs[i])})
	}
	return out
}

func ms(v float64) time.Duration { return time.Duration(v * float64(time.Millisecond)) }

// wireMsg is one JSON message of a synthesis WebSocket or a with-timestamps
// response. Unknown fields are ignored.
type wireMsg struct {
	Audio        string          `json:"audio"`
	AudioB64     string          `json:"audio_base_64"`
	AudioBase64  string          `json:"audio_base64"`
	AudioBase64C string          `json:"audioBase64"`
	IsFinal      bool            `json:"isFinal"`
	IsFinalS     bool            `json:"is_final"`
	Alignment    *wireAlignment  `json:"alignment"`
	Normalized   *wireAlignment  `json:"normalizedAlignment"`
	NormalizedS  *wireAlignment  `json:"normalized_alignment"`
	Error        json.RawMessage `json:"error"`
	Message      string          `json:"message"`
	Code         json.RawMessage `json:"code"`
}

func (m *wireMsg) audio() string {
	for _, s := range []string{m.Audio, m.AudioB64, m.AudioBase64, m.AudioBase64C} {
		if s != "" {
			return s
		}
	}
	return ""
}

func (m *wireMsg) final() bool { return m.IsFinal || m.IsFinalS }

// alignment returns the character alignment: the one of the text as sent,
// or else the normalized one.
func (m *wireMsg) alignment() *wireAlignment {
	for _, a := range []*wireAlignment{m.Alignment, m.Normalized, m.NormalizedS} {
		if a != nil && len(a.Chars) > 0 {
			return a
		}
	}
	return nil
}

// failure returns the vendor's error code and message when m reports an
// error.
func (m *wireMsg) failure() (code, msg string, ok bool) {
	msg, ok = messageOf(m.Error)
	if !ok {
		return "", "", false
	}
	if msg == "" {
		msg = m.Message
	}
	if json.Unmarshal(m.Code, &code) != nil && string(m.Code) != "null" {
		code = string(m.Code) // a number such as 1008
	}
	if m.Message != "" && m.Message != msg {
		msg += ": " + m.Message
	}
	return code, msg, true
}

// pcmDecoder turns base64 PCM into [audio.PCM], carrying an odd trailing byte
// into the next message.
type pcmDecoder struct {
	rate int
	rem  []byte
}

func (d *pcmDecoder) decode(b64 string) (audio.PCM, error) {
	b, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return audio.PCM{}, fmt.Errorf("elevenlabs: decode audio: %w", err)
	}
	if len(d.rem) > 0 {
		b = append(d.rem, b...)
		d.rem = nil
	}
	if len(b)%2 == 1 {
		d.rem = []byte{b[len(b)-1]}
		b = b[:len(b)-1]
	}
	return audio.FromBytes(d.rate, b), nil
}
