package deepgram

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/speech"
)

// wireWord is one word of a transcript.
type wireWord struct {
	Word       string  `json:"word"`
	Punctuated string  `json:"punctuated_word"`
	Start      float64 `json:"start"`
	End        float64 `json:"end"`
	Speaker    *int    `json:"speaker"`
}

// wireAlternative is one transcript hypothesis of a channel.
type wireAlternative struct {
	Transcript string     `json:"transcript"`
	Words      []wireWord `json:"words"`
	Languages  []string   `json:"languages"`
}

// wireChannel is the channel object of a Results message and of a batch
// response.
type wireChannel struct {
	Alternatives     []wireAlternative `json:"alternatives"`
	DetectedLanguage string            `json:"detected_language"`
}

// best returns the first alternative, or the zero value.
func (c *wireChannel) best() wireAlternative {
	if len(c.Alternatives) == 0 {
		return wireAlternative{}
	}
	return c.Alternatives[0]
}

// wireMsg is one JSON message of the live socket. Channel is an object in
// Results messages and an array in the others, so it is decoded on demand.
// Unknown fields are ignored.
type wireMsg struct {
	Type         string          `json:"type"`
	Channel      json.RawMessage `json:"channel"`
	IsFinal      bool            `json:"is_final"`
	SpeechFinal  bool            `json:"speech_final"`
	FromFinalize bool            `json:"from_finalize"`
	Code         string          `json:"err_code"`
	Variant      string          `json:"variant"`
	Description  string          `json:"description"`
	Message      string          `json:"message"`
}

// words converts wire words to [speech.Word]s. Punctuated spellings are used
// when the server sent them.
func words(in []wireWord) []speech.Word {
	if len(in) == 0 {
		return nil
	}
	out := make([]speech.Word, 0, len(in))
	for i := range in {
		w := &in[i]
		text := w.Punctuated
		if text == "" {
			text = w.Word
		}
		sw := speech.Word{
			Text:  text,
			Start: seconds(w.Start),
			End:   seconds(w.End),
		}
		if w.Speaker != nil {
			sw.Speaker = strconv.Itoa(*w.Speaker)
		}
		out = append(out, sw)
	}
	return out
}

func seconds(v float64) time.Duration { return time.Duration(v * float64(time.Second)) }

// join glues transcript segments with single spaces. Languages written
// without spaces (Japanese, Chinese) therefore get a space between segments;
// within a segment the server's own text is kept as is.
func join(segs []string) string { return strings.Join(segs, " ") }
