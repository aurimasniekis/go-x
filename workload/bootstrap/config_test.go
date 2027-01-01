package bootstrap_test

import (
	"errors"
	"net/netip"
	"reflect"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/workload/bootstrap"
)

func TestConfigRoundTrip(t *testing.T) {
	t.Parallel()
	c := bootstrap.Config{
		Env:      map[string]string{"A": "", "B": " two words =\n"},
		Force:    map[string]string{"C": "c"},
		TrustDir: "/run/trust",
		Report:   "/tmp/report.json",
	}
	b, err := c.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	got, err := bootstrap.ParseConfig(b)
	if err != nil {
		t.Fatal(err)
	}
	c.Protocol = bootstrap.Protocol
	if !reflect.DeepEqual(got, c) {
		t.Errorf("got %+v, want %+v", got, c)
	}
}

func TestRelayConfigRoundTrip(t *testing.T) {
	t.Parallel()
	c := bootstrap.RelayConfig{
		Listen: netip.MustParseAddr("10.0.0.2"), Ports: []uint16{80, 443}, DNS: true,
		Sources: []netip.Prefix{netip.MustParsePrefix("10.1.0.0/24")}, Gateway: "gateway.example.com:7443",
		ServerName: "gateway.example.com", RootsFile: "ca.pem", TokenFile: "/run/secrets/token",
	}
	b, err := c.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	got, err := bootstrap.ParseRelayConfig(b)
	if err != nil {
		t.Fatal(err)
	}
	c.Protocol = bootstrap.Protocol
	if !reflect.DeepEqual(got, c) {
		t.Errorf("got %+v, want %+v", got, c)
	}
}

func TestParseConfigRefuses(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		document string
		want     error
	}{
		"no protocol":              {`{}`, bootstrap.ErrProtocol},
		"newer protocol":           {`{"protocol":2}`, bootstrap.ErrProtocol},
		"newer with new fields":    {`{"protocol":2,"hooks":[]}`, bootstrap.ErrProtocol},
		"empty":                    {``, bootstrap.ErrInvalidConfig},
		"not an object":            {`[]`, bootstrap.ErrInvalidConfig},
		"protocol as text":         {`{"protocol":"1"}`, bootstrap.ErrInvalidConfig},
		"unknown field":            {`{"protocol":1,"token":"x"}`, bootstrap.ErrInvalidConfig},
		"data after":               {`{"protocol":1}{}`, bootstrap.ErrInvalidConfig},
		"name with =":              {`{"protocol":1,"env":{"A=B":"c"}}`, bootstrap.ErrInvalidConfig},
		"empty name":               {`{"protocol":1,"force":{"":"c"}}`, bootstrap.ErrInvalidConfig},
		"zero byte in value":       {`{"protocol":1,"env":{"A":"\u0000"}}`, bootstrap.ErrInvalidConfig},
		"relative trust directory": {`{"protocol":1,"trust_dir":"trust"}`, bootstrap.ErrInvalidConfig},
		"unclean report":           {`{"protocol":1,"report":"/a/../b"}`, bootstrap.ErrInvalidConfig},
		"too large":                {`{"protocol":1}` + strings.Repeat(" ", bootstrap.MaxConfigBytes), bootstrap.ErrInvalidConfig},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := bootstrap.ParseConfig([]byte(tt.document)); !errors.Is(err, tt.want) {
				t.Errorf("error = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestParseRelayConfigRefuses(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		document string
		want     error
	}{
		"newer protocol": {`{"protocol":2}`, bootstrap.ErrProtocol},
		"no listen":      {`{"protocol":1,"gateway":"a:1"}`, bootstrap.ErrInvalidConfig},
		"bad listen":     {`{"protocol":1,"listen":"host","gateway":"a:1"}`, bootstrap.ErrInvalidConfig},
		"no gateway":     {`{"protocol":1,"listen":"127.0.0.1"}`, bootstrap.ErrInvalidConfig},
		"token in it":    {`{"protocol":1,"listen":"127.0.0.1","gateway":"a:1","token":"x"}`, bootstrap.ErrInvalidConfig},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := bootstrap.ParseRelayConfig([]byte(tt.document)); !errors.Is(err, tt.want) {
				t.Errorf("error = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestMarshalRefuses(t *testing.T) {
	t.Parallel()
	if _, err := (bootstrap.Config{Protocol: 2}).Marshal(); !errors.Is(err, bootstrap.ErrProtocol) {
		t.Errorf("protocol: %v", err)
	}
	if _, err := (bootstrap.Config{TrustDir: "x"}).Marshal(); !errors.Is(err, bootstrap.ErrInvalidConfig) {
		t.Errorf("path: %v", err)
	}
	big := bootstrap.Config{Env: map[string]string{"A": strings.Repeat("a", bootstrap.MaxConfigBytes)}}
	if _, err := big.Marshal(); !errors.Is(err, bootstrap.ErrInvalidConfig) {
		t.Errorf("size: %v", err)
	}
	if _, err := (bootstrap.RelayConfig{}).Marshal(); !errors.Is(err, bootstrap.ErrInvalidConfig) {
		t.Errorf("zero relay config: %v", err)
	}
	if _, err := (bootstrap.RelayConfig{Protocol: 2}).Marshal(); !errors.Is(err, bootstrap.ErrProtocol) {
		t.Errorf("relay protocol: %v", err)
	}
}

func TestWrap(t *testing.T) {
	t.Parallel()
	if got := bootstrap.Wrap("/b"); !reflect.DeepEqual(got, []string{"/b", "exec", "--"}) {
		t.Errorf("Wrap = %q", got)
	}
}
