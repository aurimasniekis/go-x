// Package identity says how a bootstrap binary is recognized, for the binary
// itself and for those who check one.
package identity

import (
	"runtime/debug"
	"strconv"
)

// The paths of this module and of the command that is the bootstrap binary.
const (
	ModulePath  = "github.com/aurimasniekis/go-x/workload/bootstrap"
	CommandPath = ModulePath + "/cmd/bootstrap"
)

// Protocol is the version of the configuration documents.
const Protocol = 1

// MarkerPrefix and the marker that begins with it name the protocol of a
// binary in its own bytes: build information cannot carry it.
const (
	MarkerPrefix = "<go-x-bootstrap-protocol="
	Marker       = MarkerPrefix + "1>"
)

// Devel is the version of a binary built from sources without a release.
const Devel = "(devel)"

// Version returns the version of this module in a binary with the build
// information info.
func Version(info *debug.BuildInfo) string {
	if info == nil {
		return Devel
	}
	m := &info.Main
	if m.Path != ModulePath {
		m = nil
		for _, d := range info.Deps {
			if d.Path == ModulePath {
				m = d
				break
			}
		}
	}
	if m == nil || m.Replace != nil || m.Version == "" {
		return Devel
	}
	return m.Version
}

// ProtocolText is Protocol in decimal.
func ProtocolText() string { return strconv.Itoa(Protocol) }
