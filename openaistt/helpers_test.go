package openaistt_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/openaistt"
)

const testKey = "sk-secret-key-0123456789"

// upload is what the fake server saw in one request.
type upload struct {
	Method, Path, Auth, ContentType string
	Fields                          map[string]string
	WAV                             []byte
}

// recorder keeps the uploads a fake server received.
type recorder struct {
	mu  sync.Mutex
	got []upload
}

func (r *recorder) all() []upload {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]upload(nil), r.got...)
}

// transcriptions answers like an OpenAI-compatible server: it records the
// multipart upload and replies with body.
func transcriptions(t *testing.T, rec *recorder, body string) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u := upload{
			Method: r.Method, Path: r.URL.Path, Auth: r.Header.Get("Authorization"),
			ContentType: r.Header.Get("Content-Type"), Fields: map[string]string{},
		}
		mr, err := r.MultipartReader()
		if err != nil {
			t.Errorf("not multipart: %v", err)
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		for {
			part, err := mr.NextPart()
			if err != nil {
				break
			}
			b, _ := io.ReadAll(part)
			if part.FormName() == "file" {
				u.WAV = b
			} else {
				u.Fields[part.FormName()] = string(b)
			}
		}
		rec.mu.Lock()
		rec.got = append(rec.got, u)
		rec.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	})
}

func serve(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

// status answers every request with the given status and body.
func status(code int, body string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	})
}

// newClient returns a client for srv (base URL srv.URL + "/v1") plus opts.
func newClient(t *testing.T, srv *httptest.Server, opts ...openaistt.Option) openaistt.Client {
	t.Helper()
	base := []openaistt.Option{openaistt.WithBaseURL(srv.URL + "/v1")}
	c, err := openaistt.New(testKey, append(base, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// loud returns n samples of a loud tone at 16 kHz and quiet n of silence.
func loud(n int) audio.PCM {
	p := audio.PCM{Rate: 16000, Samples: make([]int16, n)}
	for i := range p.Samples {
		p.Samples[i] = 8000
	}
	return p
}

func quiet(n int) audio.PCM { return audio.PCM{Rate: 16000, Samples: make([]int16, n)} }
