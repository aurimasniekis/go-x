package workload

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/netip"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/pki/trust"
	"github.com/aurimasniekis/go-x/workload/bootstrap"
	"github.com/aurimasniekis/go-x/workload/isolation"
)

// Where the files of a workload are, as it sees them.
const (
	binaryPath = bootstrap.DefaultConfigDir + "/bin"
	configPath = bootstrap.DefaultConfigDir + "/" + bootstrap.ConfigFile
	trustDir   = bootstrap.DefaultConfigDir + "/trust"
)

// noProxy is what does not go through the explicit proxy.
const noProxy = "localhost,127.0.0.1,::1"

func invalidGrant(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidGrant, fmt.Sprintf(format, args...))
}

// checkGrant validates what a launch is made of. No message quotes the token or
// the proxy URL.
func checkGrant(s Spec, g Grant, now time.Time) (proxy *url.URL, port uint16, err error) {
	switch {
	case g.Revoke == nil:
		return nil, 0, invalidGrant("no way to revoke it")
	case g.Token == "" || strings.ContainsAny(g.Token, "\r\n\x00"):
		return nil, 0, invalidGrant("the token is empty or holds a line break or a zero byte")
	case g.Roots.Len() == 0:
		return nil, 0, invalidGrant("no roots")
	case g.Renew == nil && !g.Expires.IsZero() && !g.Expires.After(now):
		return nil, 0, invalidGrant("the token has expired and cannot be renewed")
	}
	for _, want := range s.Gateway.Ports {
		if !slices.Contains(g.Ports, want) {
			return nil, 0, invalidGrant("it does not confirm the gateway port %d", want)
		}
	}
	if s.Gateway.NoProxy || g.ProxyURL == "" {
		if s.Gateway.NoTransparent {
			return nil, 0, invalidGrant("no proxy URL, and the spec has no transparent access")
		}
		return nil, 0, nil
	}
	proxy, err = url.Parse(g.ProxyURL)
	if err != nil || proxy.Scheme != "http" && proxy.Scheme != "https" || proxy.Hostname() == "" {
		return nil, 0, invalidGrant("the proxy URL has to be http or https with a host")
	}
	if proxy.User != nil || proxy.Path != "" && proxy.Path != "/" || proxy.RawQuery != "" || proxy.ForceQuery ||
		proxy.Fragment != "" || strings.Contains(g.ProxyURL, g.Token) {
		return nil, 0, invalidGrant("the proxy URL holds more than a host and a port, and the workload can read it")
	}
	number := uint64(80)
	if proxy.Scheme == "https" {
		number = 443
	}
	if text := proxy.Port(); text != "" {
		number, err = strconv.ParseUint(text, 10, 16)
	}
	if err != nil || number == 0 || number == 53 {
		return nil, 0, invalidGrant("the proxy port has to be 1 to 65535 and not 53")
	}
	if s.Gateway.NoDNS {
		if _, err := netip.ParseAddr(proxy.Hostname()); err != nil {
			return nil, 0, invalidGrant("the proxy URL names a host, and the spec has no DNS")
		}
	}
	return proxy, uint16(number), nil
}

// isolatedLaunch is the Launch of a workload without a network: nothing of a
// gateway goes into it, and no helper binary.
func isolatedLaunch(s Spec, generation int64, profile isolation.Profile) isolation.Launch {
	return isolation.Launch{
		ID: s.ID, Generation: generation, Image: s.Image,
		Command: slices.Clone(s.Command), Env: maps.Clone(s.Env), WorkDir: s.WorkDir, User: s.User,
		ReadOnly: s.ReadOnly, Profile: profile,
	}
}

// launch puts the isolation.Launch of a checked Spec and Grant together.
func (r *Runner) launch(s Spec, generation int64, g Grant, profile isolation.Profile,
	token func(context.Context) (string, time.Time, error),
) (isolation.Launch, error) {
	proxy, port, err := checkGrant(s, g, r.c.now())
	if err != nil {
		return isolation.Launch{}, err
	}
	// Never empty, which a platform refuses: without transparent access there
	// is a proxy.
	var ports []uint16
	if !s.Gateway.NoTransparent {
		ports = []uint16{80, 443}
	}
	config := bootstrap.Config{TrustDir: trustDir}
	if proxy != nil {
		if !slices.Contains(ports, port) {
			ports = append(ports, port)
		}
		value := proxy.Scheme + "://" + proxy.Host
		config.Env = map[string]string{
			"HTTP_PROXY": value, "HTTPS_PROXY": value, "http_proxy": value, "https_proxy": value,
			"NO_PROXY": noProxy, "no_proxy": noProxy,
		}
	}
	for _, extra := range s.Gateway.Ports {
		if !slices.Contains(ports, extra) {
			ports = append(ports, extra)
		}
	}
	document, err := config.Marshal()
	if err != nil {
		return isolation.Launch{}, fmt.Errorf("workload: configuration of the helper binary: %w", err)
	}
	inject := []isolation.Injection{
		bootstrap.Injection(r.c.binaries, binaryPath),
		file(configPath, document),
	}
	full := r.c.public.With(g.Roots)
	store, err := full.PKCS12()
	if err != nil {
		return isolation.Launch{}, fmt.Errorf("workload: trust store: %w", err)
	}
	for _, f := range []struct {
		name    string
		content []byte
	}{{trust.FullFile, full.PEM()}, {trust.ExtraFile, g.Roots.PEM()}, {trust.PKCS12File, store}} {
		inject = append(inject, file(path.Join(trustDir, f.name), f.content))
	}
	return isolation.Launch{
		ID: s.ID, Generation: generation, Image: s.Image,
		Command: slices.Clone(s.Command), Env: maps.Clone(s.Env), WorkDir: s.WorkDir, User: s.User,
		ReadOnly: s.ReadOnly, Inject: inject, Wrap: bootstrap.Wrap(binaryPath),
		Ports: ports, DNS: !s.Gateway.NoDNS, Profile: profile, GatewayToken: token,
	}, nil
}

// file is a read-only file that everybody in the workload can read.
func file(name string, content []byte) isolation.Injection {
	return isolation.Injection{
		Path: name, Mode: fs.FileMode(0o444),
		Open: func(context.Context, isolation.Target) (isolation.Blob, error) {
			return isolation.Blob{
				Body: io.NopCloser(bytes.NewReader(content)),
				Size: int64(len(content)), SHA256: sha256.Sum256(content),
			}, nil
		},
	}
}
