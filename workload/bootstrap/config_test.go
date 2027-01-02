package bootstrap_test

import (
	"bytes"
	"encoding/json"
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

// released030 is RelayConfig as workload/bootstrap 0.3.0 declares it.
type released030 struct {
	Protocol   int            `json:"protocol"`
	Listen     netip.Addr     `json:"listen"`
	Ports      []uint16       `json:"ports,omitempty"`
	DNS        bool           `json:"dns,omitempty"`
	Sources    []netip.Prefix `json:"sources,omitempty"`
	Gateway    string         `json:"gateway"`
	ServerName string         `json:"server_name,omitempty"`
	RootsFile  string         `json:"roots_file,omitempty"`
	TokenFile  string         `json:"token_file,omitempty"`
}

// A strict parser of the released declarations, as the binary of 0.3.0 reads
// its document, refuses gateway_socket and still reads a document without it.
func TestOlderParserRefusesGatewaySocket(t *testing.T) {
	t.Parallel()
	older := func(b []byte) error {
		d := json.NewDecoder(bytes.NewReader(b))
		d.DisallowUnknownFields()
		return d.Decode(&released030{})
	}
	c := bootstrap.RelayConfig{Listen: netip.MustParseAddr("127.0.0.1"), Gateway: "gateway.example.com:7443"}
	without, err := c.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := older(without); err != nil {
		t.Errorf("without the field: %v", err)
	}
	c.GatewaySocket = "/run/pipe/gateway.sock"
	with, err := c.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := older(with); err == nil || !strings.Contains(err.Error(), `unknown field "gateway_socket"`) {
		t.Errorf("with the field: %v", err)
	}
}

func TestRelayConfigGatewaySocket(t *testing.T) {
	t.Parallel()
	longest := "/" + strings.Repeat("s", bootstrap.MaxSocketPath-1)
	for socket, ok := range map[string]bool{
		longest: true, longest + "s": false, "gateway.sock": false, "@abstract": false,
		"/run/../gateway.sock": false, "/": false, "/a\x00b": false,
	} {
		c := bootstrap.RelayConfig{
			Listen: netip.MustParseAddr("127.0.0.1"), Gateway: "gateway.example.com:7443", GatewaySocket: socket,
		}
		b, err := c.Marshal()
		if ok != (err == nil) || !ok && !errors.Is(err, bootstrap.ErrInvalidConfig) {
			t.Errorf("%q: %v", socket, err)
			continue
		}
		if !ok {
			continue
		}
		got, err := bootstrap.ParseRelayConfig(b)
		if err != nil || got.GatewaySocket != socket {
			t.Errorf("%q: read %q, %v", socket, got.GatewaySocket, err)
		}
	}
}

func TestPipeConfigRoundTrip(t *testing.T) {
	t.Parallel()
	for _, address := range []string{"gateway.example.com:7443", "192.0.2.1:1", "[2001:db8::1]:65535", "gate_way-1:80"} {
		c := bootstrap.PipeConfig{
			Socket: "/run/pipe/gateway.sock", Address: address, MaxConnections: bootstrap.MaxPipeConnections,
			IdleTimeoutMillis: 1, DialTimeoutMillis: 2, ShutdownTimeoutMillis: 24 * 60 * 60 * 1000,
		}
		b, err := c.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		got, err := bootstrap.ParsePipeConfig(b)
		c.Protocol = bootstrap.Protocol
		if err != nil || got != c {
			t.Errorf("got %+v, %v; want %+v", got, err, c)
		}
	}
}

func TestParsePipeConfigRefuses(t *testing.T) {
	t.Parallel()
	with := func(members string) string { return `{"protocol":1,"socket":"/s",` + members + `}` }
	address := func(a string) string { return with(`"address":"` + a + `"`) }
	limit := func(member string) string { return with(`"address":"a:1",` + member) }
	tests := map[string]string{
		"nothing":                 `{"protocol":1}`,
		"no socket":               `{"protocol":1,"address":"a:1"}`,
		"relative socket":         `{"protocol":1,"socket":"s","address":"a:1"}`,
		"no address":              `{"protocol":1,"socket":"/s"}`,
		"empty address":           address(""),
		"no port":                 address("a"),
		"port 0":                  address("a:0"),
		"port name":               address("a:https"),
		"port too large":          address("a:65536"),
		"no host":                 address(":443"),
		"unspecified":             address("0.0.0.0:443"),
		"unspecified IPv6":        address("[::]:443"),
		"unspecified with a zone": address("[::%eth0]:443"),
		"multicast":               address("224.0.0.1:443"),
		"two in one":              address("a:1,b:2"),
		"two hosts":               address("a,b:1"),
		"two with a space":        address("a b:1"),
		"a list":                  with(`"address":["a:1","b:2"]`),
		"a second list":           with(`"addresses":["a:1"],"address":"b:2"`),
		"address twice":           with(`"address":"a:1","address":"b:2"`),
		"address twice, by case":  with(`"address":"a:1","Address":"b:2"`),
		"socket twice":            with(`"address":"a:1","SOCKET":"/t"`),
		"negative connections":    limit(`"max_connections":-1`),
		"too many connections":    limit(`"max_connections":65537`),
		"negative idle":           limit(`"idle_timeout_ms":-1`),
		"negative dial":           limit(`"dial_timeout_ms":-1`),
		"negative shutdown":       limit(`"shutdown_timeout_ms":-1`),
		"more than a day":         limit(`"idle_timeout_ms":86400001`),
		"a token":                 limit(`"token_file":"token"`),
		"data after the document": address("a:1") + "{}",
	}
	for name, document := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := bootstrap.ParsePipeConfig([]byte(document)); !errors.Is(err, bootstrap.ErrInvalidConfig) {
				t.Errorf("error = %v", err)
			}
		})
	}
	if _, err := bootstrap.ParsePipeConfig([]byte(`{"protocol":2}`)); !errors.Is(err, bootstrap.ErrProtocol) {
		t.Errorf("newer protocol: %v", err)
	}
	if _, err := (bootstrap.PipeConfig{Protocol: 2}).Marshal(); !errors.Is(err, bootstrap.ErrProtocol) {
		t.Errorf("marshal of a newer protocol: %v", err)
	}
	if _, err := (bootstrap.PipeConfig{}).Marshal(); !errors.Is(err, bootstrap.ErrInvalidConfig) {
		t.Errorf("zero configuration: %v", err)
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
		"member twice":             {`{"protocol":1,"trust_dir":"/t","trust_dir":""}`, bootstrap.ErrInvalidConfig},
		"protocol twice":           {`{"protocol":2,"protocol":1}`, bootstrap.ErrInvalidConfig},
		"map twice":                {`{"protocol":1,"force":{"A":"1"},"Force":{}}`, bootstrap.ErrInvalidConfig},
		"variable twice":           {`{"protocol":1,"force":{"A":"1","A":""}}`, bootstrap.ErrInvalidConfig},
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
	// A second socket must not quietly send the relay to the gateway itself.
	for name, second := range map[string]string{
		"socket twice": `"gateway_socket":""`, "by case": `"Gateway_Socket":""`, "then null": `"gateway_socket":null`,
	} {
		tests[name] = struct {
			document string
			want     error
		}{`{"protocol":1,"listen":"127.0.0.1","gateway":"a:1","gateway_socket":"/s",` + second + `}`, bootstrap.ErrInvalidConfig}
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

// Names of variables differ by case, and a list may repeat itself.
func TestParseKeepsWhatIsNoSecondMember(t *testing.T) {
	t.Parallel()
	c, err := bootstrap.ParseConfig([]byte(`{"protocol":1,"env":{"http_proxy":"a","HTTP_PROXY":"b"},"force":{"http_proxy":"c"}}`))
	if err != nil || len(c.Env) != 2 {
		t.Errorf("ParseConfig = %+v, %v", c, err)
	}
	r, err := bootstrap.ParseRelayConfig([]byte(`{"protocol":1,"listen":"127.0.0.1","gateway":"a:1","ports":[80,80]}`))
	if err != nil || len(r.Ports) != 2 {
		t.Errorf("ParseRelayConfig = %+v, %v", r, err)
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
