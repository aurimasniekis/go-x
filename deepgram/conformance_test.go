package deepgram_test

import (
	"testing"

	"github.com/aurimasniekis/go-x/deepgram"
	"github.com/aurimasniekis/go-x/speech"
	"github.com/aurimasniekis/go-x/speech/speechtest"
)

func TestRecognizerConformance(t *testing.T) {
	t.Parallel()
	speechtest.Run(t, func(t *testing.T) speech.Recognizer {
		t.Helper()
		return newClient(t, serve(t, listen(t, &recorder{}, nil)))
	})
}

func TestRecognizerConformanceWithoutKeepAlive(t *testing.T) {
	t.Parallel()
	speechtest.Run(t, func(t *testing.T) speech.Recognizer {
		t.Helper()
		return newClient(t, serve(t, listen(t, &recorder{}, nil)), deepgram.WithKeepAlive(0))
	})
}

var (
	_ speech.Recognizer  = deepgram.Client{}
	_ speech.Transcriber = deepgram.Client{}
)
