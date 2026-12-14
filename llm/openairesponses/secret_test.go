package openairesponses_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/openairesponses"
)

const (
	testKey    = "sk-test-SECRET-key-0123456789"
	testHeader = "gateway-SECRET-token-9876543210"
)

func TestClientDoesNotLeakCredentials(t *testing.T) {
	t.Parallel()
	c := openairesponses.New(
		openairesponses.WithAPIKey(testKey),
		openairesponses.WithHeaders(http.Header{"X-Gateway-Token": {testHeader}}),
	)
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))
	logger.Info("client", "client", c, "value", *c)
	logger.Info("client", slog.Any("client", c))

	outputs := map[string]string{
		"%v ptr":  fmt.Sprintf("%v", c),
		"%+v ptr": fmt.Sprintf("%+v", c),
		"%#v ptr": fmt.Sprintf("%#v", c),
		"%v val":  fmt.Sprintf("%v", *c),
		"%+v val": fmt.Sprintf("%+v", *c),
		"%#v val": fmt.Sprintf("%#v", *c),
		"slog":    logBuf.String(),
	}
	for name, out := range outputs {
		for _, secret := range []string{testKey, testHeader, "SECRET"} {
			if strings.Contains(out, secret) {
				t.Errorf("%s output contains %q: %s", name, secret, out)
			}
		}
	}
}

func TestErrorsDoNotLeakKey(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("not json " + testKey))
	}))
	t.Cleanup(srv.Close)
	c := openairesponses.New(openairesponses.WithAPIKey(testKey), openairesponses.WithBaseURL(srv.URL))
	_, err := c.Generate(context.Background(), &core.Request{Model: "m", Messages: []core.Message{core.User("hi")}})
	if err == nil {
		t.Fatal("expected an error")
	}
	var ce *core.Error
	if !errors.As(err, &ce) {
		t.Fatalf("error %T is not *core.Error", err)
	}
	for _, out := range []string{err.Error(), fmt.Sprintf("%v", err), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", err), fmt.Sprintf("%+v", ce.Err)} {
		if strings.Contains(out, testKey) {
			t.Errorf("error output contains the key: %s", out)
		}
	}
}
