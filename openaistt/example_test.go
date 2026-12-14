package openaistt_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/openaistt"
)

// fakeAPI answers the way an OpenAI-compatible server does, so the examples
// run offline.
func fakeAPI() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"text":"turn the lights on"}`))
	}))
}

// Transcribe a recording. For OpenAI itself leave out WithBaseURL; Groq is
// https://api.groq.com/openai/v1 and a local server is http://localhost:8080/v1.
func ExampleClient_Transcribe() {
	srv := fakeAPI()
	defer srv.Close()

	c, err := openaistt.New("sk-example", openaistt.WithBaseURL(srv.URL+"/v1"), openaistt.WithLanguage("en"))
	if err != nil {
		panic(err)
	}
	tr, err := c.Transcribe(context.Background(), audio.PCM{Rate: 16000, Samples: make([]int16, 16000)})
	if err != nil {
		panic(err)
	}
	fmt.Println(tr.Text)
	// Output: turn the lights on
}

// A Client never prints its key.
func ExampleClient_String() {
	c, _ := openaistt.New("sk-example")
	fmt.Println(c)
	// Output: openaistt.Client{[REDACTED]}
}
