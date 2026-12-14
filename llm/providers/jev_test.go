package providers_test

import (
	"context"
	"errors"
	"testing"

	"github.com/aurimasniekis/go-x/llm/jev"
	"github.com/aurimasniekis/go-x/llm/providers"
)

func TestOpenJev(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		opts []providers.Option
		want error // nil = success
	}{
		{"static key", []providers.Option{providers.WithAPIKey("k")}, nil},
		{"key func", []providers.Option{providers.WithKeyFunc(keyFunc("k"))}, nil},
		{"env", []providers.Option{providers.WithKeyFromEnv(), providers.WithEnv(env(map[string]string{"JEV_API_KEY": "k"}))}, nil},
		{"base url and client", []providers.Option{providers.WithAPIKey("k"), providers.WithBaseURL("http://j.test"), providers.WithHTTPClient((&recorder{}).client())}, nil},
		{"no key", nil, jev.ErrInvalidOption},
		{"missing env", []providers.Option{providers.WithKeyFromEnv(), providers.WithEnv(env(nil))}, providers.ErrMissingKey},
		{"header", []providers.Option{providers.WithAPIKey("k"), providers.WithHeader("A", "b")}, providers.ErrInvalidConfig},
		{"bad option", []providers.Option{providers.WithHTTPClient(nil)}, providers.ErrInvalidOption},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, err := providers.OpenJev(t.Context(), tc.opts...)
			if tc.want == nil {
				if err != nil || c == nil {
					t.Fatalf("OpenJev = %v, %v", c, err)
				}
				return
			}
			if !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestOpenJevKeyFuncError(t *testing.T) {
	t.Parallel()
	boom := errors.New("vault down")
	_, err := providers.OpenJev(t.Context(), providers.WithKeyFunc(func(context.Context) (string, error) { return "", boom }))
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
}
