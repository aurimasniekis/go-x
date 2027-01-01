package bootstrap

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"path"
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
	// RootsFile is the default of RelayConfig.RootsFile.
	RootsFile = "gateway.pem"
	// TokenFile is the default of RelayConfig.TokenFile.
	TokenFile = "token"
)

// MaxConfigBytes is the largest document that is read.
const MaxConfigBytes = 1 << 20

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
// directory. Its fields are those of relay.ClientConfig, whose zero values and
// checks apply. The directory must not be writable by the workload.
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

// ParseConfig reads a [Config]. It returns [ErrProtocol] if the protocol is
// missing or unknown, and [ErrInvalidConfig] for anything else that Marshal
// refuses, for unknown fields and for data after the document.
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
	return nil
}
