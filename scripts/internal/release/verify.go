package release

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/scripts/internal/repo"
)

// RunFunc runs a command; it matches repo.Run so tests can fake it.
type RunFunc func(ctx context.Context, dir string, env []string, name string, args ...string) (string, error)

// Verifier checks that a released version resolves through the public
// module proxy and checksum database. Fetching it through the proxy is also
// what prompts pkg.go.dev to index the version.
type Verifier struct {
	Run      RunFunc
	Attempts int           // default 10
	Delay    time.Duration // between attempts; default 15s
	Out      func(format string, args ...any)
}

// ProxyInfo is the part of `go mod download -json` output we report.
type ProxyInfo struct {
	Path    string
	Version string
	Time    string
	Error   string
}

// Verify resolves the module version of tag via proxy.golang.org, retrying
// while the proxy catches up with the new tag.
func (v Verifier) Verify(ctx context.Context, m *repo.Manifest, tag Tag) (ProxyInfo, error) {
	if v.Run == nil {
		v.Run = repo.Run
	}
	if v.Attempts <= 0 {
		v.Attempts = 10
	}
	if v.Delay <= 0 {
		v.Delay = 15 * time.Second
	}
	if v.Out == nil {
		v.Out = func(string, ...any) {}
	}
	path := ImportPath(m, tag.Module, tag.Version)
	target := path + "@" + tag.Version

	dir, err := os.MkdirTemp("", "gox-verify-")
	if err != nil {
		return ProxyInfo{}, fmt.Errorf("temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	env := []string{
		"GOWORK=off", "GOFLAGS=", "GO111MODULE=on",
		"GOPROXY=https://proxy.golang.org", "GOSUMDB=sum.golang.org",
		"GOPRIVATE=", "GONOPROXY=", "GONOSUMDB=",
	}

	var lastErr error
	for attempt := 1; attempt <= v.Attempts; attempt++ {
		out, err := v.Run(ctx, dir, env, "go", "mod", "download", "-json", target)
		if err == nil {
			var info ProxyInfo
			if jerr := json.Unmarshal([]byte(out), &info); jerr != nil {
				return ProxyInfo{}, fmt.Errorf("decode go mod download output: %w", jerr)
			}
			if info.Error == "" && info.Version == tag.Version {
				v.Out("resolved %s (published %s)\n", target, info.Time)
				return info, nil
			}
			err = fmt.Errorf("proxy returned %q: %s", info.Version, info.Error)
		}
		lastErr = err
		v.Out("attempt %d/%d: %s not available yet: %v\n", attempt, v.Attempts, target, firstLine(err.Error()))
		if attempt == v.Attempts {
			break
		}
		select {
		case <-ctx.Done():
			return ProxyInfo{}, fmt.Errorf("verify %s: %w", target, ctx.Err())
		case <-time.After(v.Delay):
		}
	}
	return ProxyInfo{}, fmt.Errorf("%s did not resolve after %d attempts: %w", target, v.Attempts, lastErr)
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}
