package credentialtest_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	credential "github.com/aurimasniekis/go-x/credential/core"
	"github.com/aurimasniekis/go-x/credential/core/credentialtest"
)

func TestProvider(t *testing.T) {
	t.Parallel()
	credentialtest.RunRefreshable(t, func(*testing.T) credential.Provider {
		return credentialtest.New("one", "two")
	})
}

func TestProviderPrintsNoSecret(t *testing.T) {
	t.Parallel()
	p := credentialtest.New("s3cr3t")
	if got := fmt.Sprintf("%v %+v %s %d", p, p, p, p); strings.Contains(got, "s3cr3t") {
		t.Errorf("printed %q", got)
	}
}

func TestProviderFailures(t *testing.T) {
	t.Parallel()
	p := credentialtest.New("only")
	if _, err := p.Material(t.Context(), "1"); !errors.Is(err, credential.ErrUnavailable) {
		t.Errorf("no newer secret: %v", err)
	}
	boom := errors.New("boom")
	p.Fail(boom)
	if _, err := p.Material(t.Context(), ""); !errors.Is(err, boom) {
		t.Errorf("Fail: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := p.Material(ctx, ""); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled: %v", err)
	}
	defer func() {
		if recover() == nil {
			t.Error("New without a secret did not panic")
		}
	}()
	credentialtest.New()
}
