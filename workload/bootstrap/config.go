package bootstrap

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"path"
	"slices"
	"strconv"
	"strings"
)

// Where the binary looks for its documents.
const (
	// DefaultConfigDir is the configuration directory without --config.
	DefaultConfigDir = "/run/bootstrap"
	// ConfigFile holds the [Config] of the exec role.
	ConfigFile = "config.json"
	// RelayConfigFile holds the [RelayConfig] of the relay role.
	RelayConfigFile = "relay.json"
	// PipeConfigFile holds the [PipeConfig] of the pipe role.
	PipeConfigFile = "pipe.json"
	// RootsFile is the default of RelayConfig.RootsFile.
	RootsFile = "gateway.pem"
	// TokenFile is the default of RelayConfig.TokenFile.
	TokenFile = "token"
)

// MaxConfigBytes is the largest document that is read.
const MaxConfigBytes = 1 << 20

// MaxSocketPath is the longest path of a Unix socket that a document may name,
// in bytes: what Linux can address.
const MaxSocketPath = 107

// MaxPipeConnections is the largest PipeConfig.MaxConnections.
const MaxPipeConnections = 1 << 16

// maxMillis is the largest time that a document may name: a day.
const maxMillis = 24 * 60 * 60 * 1000

// Config is the document the exec role reads from its configuration directory.
// It holds no secret: the command it starts can read all of it.
type Config struct {
	Protocol int `json:"protocol"`
	// Env is set unless the image or the user set it, also to nothing.
	Env map[string]string `json:"env,omitempty"`
	// Force is set always.
	Force map[string]string `json:"force,omitempty"`
	// TrustDir is a directory with the files of pki/trust, as the workload
	// sees it: full.pem and extra.pem, and trust.p12 for Java. The variables of
	// the built-in adapters are set to them, unless set already. Empty: none.
	TrustDir string `json:"trust_dir,omitempty"`
	// Report is a file to write what was applied to, as a [Report]. Empty:
	// none.
	Report string `json:"report,omitempty"`
}

// Report is what the exec role writes to Config.Report. It holds names of
// variables, never values. It is written where the workload can change it, so
// it proves nothing to whoever reads it later.
type Report struct {
	Protocol int      `json:"protocol"`
	Version  string   `json:"version"`
	Set      []string `json:"set,omitempty"`    // set from Env and the trust files
	Forced   []string `json:"forced,omitempty"` // set from Force
	Kept     []string `json:"kept,omitempty"`   // in Env, but set before
	Warnings []string `json:"warnings,omitempty"`
}

// RelayConfig is the document the relay role reads from its configuration
// directory. Its fields, but for GatewaySocket and the files, are those of
// relay.ClientConfig, whose zero values and checks apply. The directory must
// not be writable by the workload.
type RelayConfig struct {
	Protocol int            `json:"protocol"`
	Listen   netip.Addr     `json:"listen"`
	Ports    []uint16       `json:"ports,omitempty"`
	DNS      bool           `json:"dns,omitempty"`
	Sources  []netip.Prefix `json:"sources,omitempty"`
	Gateway  string         `json:"gateway"`
	// ServerName is the name to verify; default: the host of Gateway.
	ServerName string `json:"server_name,omitempty"`
	// RootsFile holds the CA certificates that verify the gateway, as PEM. A
	// relative path is below the configuration directory. Default [RootsFile].
	RootsFile string `json:"roots_file,omitempty"`
	// TokenFile holds the token of the gateway, with an optional line ending.
	// It is read for every stream, so replace it to renew the token. A
	// relative path is below the configuration directory. Default [TokenFile].
	TokenFile string `json:"token_file,omitempty"`
	// GatewaySocket is a Unix socket that leads to Gateway, such as the one of
	// the pipe role: every stream is dialed there instead. TLS, the verified
	// name and the token stay between the relay and the gateway. Gateway is
	// still required, and still may not be the relay's own listen address and
	// port. It is a clean absolute path of at most [MaxSocketPath] bytes.
	// Empty: dial Gateway. A binary built with workload/bootstrap 0.3.0 or
	// older refuses a document with this field.
	GatewaySocket string `json:"gateway_socket,omitempty"`
}

// PipeConfig is the document the pipe role reads from its configuration
// directory. The role listens on Socket and copies the bytes of every
// connection to one new connection to Address, and back.
//
// A zero limit is its default; none can be switched off.
type PipeConfig struct {
	Protocol int `json:"protocol"`
	// Socket is the path of the Unix socket to listen on, clean, absolute and
	// at most [MaxSocketPath] bytes. Its directory must belong to the user of
	// the role and be closed to everybody else.
	Socket string `json:"socket"`
	// Address is the one TCP address that is dialed, as host:port. The host is
	// an IP address or a name, which is resolved at every dial. It is one
	// address: not a list, and the member may appear only once.
	Address string `json:"address"`
	// MaxConnections bounds the connections open at once; further ones are
	// closed at once. At most [MaxPipeConnections]. Default 1088, above what
	// the relay role opens.
	MaxConnections int `json:"max_connections,omitempty"`
	// IdleTimeoutMillis closes a connection that has moved no byte in either
	// direction for this long. At most a day. Default 65 minutes, longer than
	// the relay's, so that the relay decides first. Once one side has ended
	// what it sends, the limit is 2 minutes if this is longer: the other side
	// has to keep sending.
	IdleTimeoutMillis int `json:"idle_timeout_ms,omitempty"`
	// DialTimeoutMillis bounds one dial of Address. At most a day. Default 10
	// seconds.
	DialTimeoutMillis int `json:"dial_timeout_ms,omitempty"`
	// ShutdownTimeoutMillis is how long open connections get to end after a
	// signal, before they are cut. At most a day. Default 5 seconds.
	ShutdownTimeoutMillis int `json:"shutdown_timeout_ms,omitempty"`
}

// Marshal returns c as the JSON that the binary reads. A zero Protocol becomes
// [Protocol]. It returns [ErrProtocol] for another protocol and
// [ErrInvalidConfig] for a variable name that is empty or holds "=" or a zero
// byte, a value with a zero byte, a path that is not clean and absolute, or a
// document over [MaxConfigBytes].
func (c Config) Marshal() ([]byte, error) {
	if c.Protocol == 0 {
		c.Protocol = Protocol
	}
	if err := c.check(); err != nil {
		return nil, err
	}
	return marshal(c)
}

// Marshal returns c as the JSON that the binary reads. A zero Protocol becomes
// [Protocol]. It returns [ErrProtocol] for another protocol and
// [ErrInvalidConfig] for a missing listen address or gateway or a document
// over [MaxConfigBytes]. The relay role checks the rest.
func (c RelayConfig) Marshal() ([]byte, error) {
	if c.Protocol == 0 {
		c.Protocol = Protocol
	}
	if err := c.check(); err != nil {
		return nil, err
	}
	return marshal(c)
}

// Marshal returns c as the JSON that the binary reads. A zero Protocol becomes
// [Protocol]. It returns [ErrProtocol] for another protocol and
// [ErrInvalidConfig] for a socket path or address that is missing or unusable,
// a limit that is negative or too large, or a document over [MaxConfigBytes].
func (c PipeConfig) Marshal() ([]byte, error) {
	if c.Protocol == 0 {
		c.Protocol = Protocol
	}
	if err := c.check(); err != nil {
		return nil, err
	}
	return marshal(c)
}

// ParsePipeConfig reads a [PipeConfig], with the errors of [ParseConfig].
func ParsePipeConfig(b []byte) (PipeConfig, error) {
	var c PipeConfig
	if err := parse(b, &c); err != nil {
		return PipeConfig{}, err
	}
	if err := c.check(); err != nil {
		return PipeConfig{}, err
	}
	return c, nil
}

// ParseConfig reads a [Config]. It returns [ErrProtocol] if the protocol is
// missing or unknown, and [ErrInvalidConfig] for anything else that Marshal
// refuses, for unknown fields, for data after the document and for an object
// that names a member twice, so that a second value cannot silently replace the
// first. A field is the same member whatever its case; the names of variables
// are not.
func ParseConfig(b []byte) (Config, error) {
	var c Config
	if err := parse(b, &c); err != nil {
		return Config{}, err
	}
	if err := c.check(); err != nil {
		return Config{}, err
	}
	return c, nil
}

// ParseRelayConfig reads a [RelayConfig], with the errors of [ParseConfig].
func ParseRelayConfig(b []byte) (RelayConfig, error) {
	var c RelayConfig
	if err := parse(b, &c); err != nil {
		return RelayConfig{}, err
	}
	if err := c.check(); err != nil {
		return RelayConfig{}, err
	}
	return c, nil
}

func (c Config) check() error {
	if c.Protocol != Protocol {
		return fmt.Errorf("%w: %d", ErrProtocol, c.Protocol)
	}
	for _, env := range []map[string]string{c.Env, c.Force} {
		for name, value := range env {
			if name == "" || strings.ContainsAny(name, "=\x00") {
				return invalidConfig("variable name %q", name)
			}
			if strings.ContainsRune(value, 0) {
				return invalidConfig("value of %q holds a zero byte", name)
			}
		}
	}
	for _, p := range []string{c.TrustDir, c.Report} {
		if p != "" && (!path.IsAbs(p) || path.Clean(p) != p || strings.ContainsRune(p, 0)) {
			return invalidConfig("path %q is not clean and absolute", p)
		}
	}
	return nil
}

func (c RelayConfig) check() error {
	switch {
	case c.Protocol != Protocol:
		return fmt.Errorf("%w: %d", ErrProtocol, c.Protocol)
	case !c.Listen.IsValid():
		return invalidConfig("no listen address")
	case c.Gateway == "":
		return invalidConfig("no gateway")
	case c.GatewaySocket != "":
		return checkSocket(c.GatewaySocket)
	}
	return nil
}

func (c PipeConfig) check() error {
	if c.Protocol != Protocol {
		return fmt.Errorf("%w: %d", ErrProtocol, c.Protocol)
	}
	if c.Socket == "" {
		return invalidConfig("no socket")
	}
	if err := checkSocket(c.Socket); err != nil {
		return err
	}
	if err := checkAddress(c.Address); err != nil {
		return err
	}
	if c.MaxConnections < 0 || c.MaxConnections > MaxPipeConnections {
		return invalidConfig("connection limit %d", c.MaxConnections)
	}
	for _, ms := range []int{c.IdleTimeoutMillis, c.DialTimeoutMillis, c.ShutdownTimeoutMillis} {
		if ms < 0 || ms > maxMillis {
			return invalidConfig("time limit of %d ms", ms)
		}
	}
	return nil
}

func checkSocket(p string) error {
	if !path.IsAbs(p) || path.Clean(p) != p || p == "/" || strings.ContainsRune(p, 0) || len(p) > MaxSocketPath {
		return invalidConfig("socket %q is not a clean absolute path of at most %d bytes", p, MaxSocketPath)
	}
	return nil
}

// checkAddress accepts one host and one port number. A host that is no IP
// address has the characters of a name, which rules out lists.
func checkAddress(address string) error {
	if address == "" {
		return invalidConfig("no address")
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return invalidConfig("address %q is not one host:port", address)
	}
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
		return invalidConfig("address %q needs a port number", address)
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip = ip.Unmap().WithZone(""); ip.IsUnspecified() || ip.IsMulticast() {
			return invalidConfig("address %q is not one destination", address)
		}
		return nil
	}
	named := func(r rune) bool {
		return r == '.' || r == '-' || r == '_' || 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9'
	}
	if host == "" || strings.ContainsFunc(host, func(r rune) bool { return !named(r) }) {
		return invalidConfig("address %q has no usable host", address)
	}
	return nil
}

// once reads the next value of d and refuses an object with two members of the
// same name, at any depth. The outermost names are compared with same, as
// encoding/json matches them to fields; those of the maps below are exact. The
// value has already been decoded, so it is well formed and not deeply nested.
func once(d *json.Decoder, same func(a, b string) bool) error {
	token, err := d.Token()
	if err != nil {
		return invalidConfig("%v", err)
	}
	open, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	var seen []string
	exact := map[string]bool{}
	for d.More() {
		if open == '{' {
			token, err := d.Token()
			if err != nil {
				return invalidConfig("%v", err)
			}
			name, _ := token.(string)
			// A map may have very many members: only fields are searched.
			twice := exact[name]
			if same != nil {
				twice = slices.ContainsFunc(seen, func(s string) bool { return same(s, name) })
				seen = append(seen, name)
			}
			if twice {
				return invalidConfig("member %q appears twice", name)
			}
			exact[name] = true
		}
		if err := once(d, nil); err != nil {
			return err
		}
	}
	if _, err := d.Token(); err != nil {
		return invalidConfig("%v", err)
	}
	return nil
}

func marshal(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, invalidConfig("%v", err)
	}
	if len(b) > MaxConfigBytes {
		return nil, invalidConfig("over %d bytes", MaxConfigBytes)
	}
	return b, nil
}

// parse reads one strict JSON object into v. The protocol is looked at first: a
// newer document may have fields that this one does not know.
func parse(b []byte, v any) error {
	if len(b) > MaxConfigBytes {
		return invalidConfig("over %d bytes", MaxConfigBytes)
	}
	var version struct {
		Protocol int `json:"protocol"`
	}
	if err := json.Unmarshal(b, &version); err != nil {
		return invalidConfig("%v", err)
	}
	if version.Protocol != Protocol {
		return fmt.Errorf("%w: %d", ErrProtocol, version.Protocol)
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return invalidConfig("%v", err)
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return invalidConfig("data after the document")
	}
	return once(json.NewDecoder(bytes.NewReader(b)), strings.EqualFold)
}
