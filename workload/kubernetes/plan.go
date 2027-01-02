package kubernetes

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/aurimasniekis/go-x/workload/isolation"
)

const (
	dnsPort   = 53
	maxPorts  = 16
	chunkSize = 512 << 10
)

var userPattern = regexp.MustCompile(`^[0-9]{1,9}(:[0-9]{1,9})?$`)

// plan is what a Launch asks for, checked.
type plan struct {
	image       string
	target      isolation.Target
	command     []string
	env         []envVar
	workDir     string
	user, group *int64
	readOnly    bool
	files       []file
	ports       []uint16 // without the DNS port
	dns         bool
	profile     isolation.Profile
}

// file is the content of an injection.
type file struct {
	path string
	mode uint32
	data []byte
	sum  string
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidLaunch, fmt.Sprintf(format, args...))
}

// literal escapes what Kubernetes would expand in a command or a value.
func literal(s string) string { return strings.ReplaceAll(s, "$", "$$") }

func literals(list []string) []string {
	if list == nil {
		return nil
	}
	out := make([]string, len(list))
	for i, s := range list {
		out[i] = literal(s)
	}
	return out
}

// plan checks a Launch and reads its injected files. It creates nothing.
func (p *Platform) plan(ctx context.Context, l isolation.Launch) (*plan, error) {
	// The profile is copied as a whole, so that a field isolation.Profile gains
	// later is not lost here, and then what the caller could still change is
	// cloned.
	profile := l.Profile
	profile.Waive = maps.Clone(l.Profile.Waive)
	profile.AllowStates = slices.Clone(l.Profile.AllowStates)
	w := &plan{
		image: l.Image, target: isolation.Target{OS: "linux", Arch: "amd64"}, workDir: l.WorkDir,
		readOnly: l.ReadOnly, dns: l.DNS, profile: profile,
	}
	switch {
	case l.Image == "":
		return nil, invalid("no image")
	case l.Subnet.IsValid():
		return nil, invalid("a subnet cannot be chosen on Kubernetes")
	case l.WorkDir != "" && !path.IsAbs(l.WorkDir):
		return nil, invalid("the working directory is not absolute")
	case l.User != "" && !userPattern.MatchString(l.User):
		return nil, invalid("the user must be numeric, such as 1000 or 1000:1000")
	}
	if l.User != "" {
		u, g, grouped := strings.Cut(l.User, ":")
		uid, _ := strconv.ParseInt(u, 10, 64)
		if uid == 0 {
			return nil, invalid("the user must not be root")
		}
		w.user = &uid
		if grouped {
			gid, _ := strconv.ParseInt(g, 10, 64)
			w.group = &gid
		}
	}
	if err := p.planPorts(w, l.Ports); err != nil {
		return nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(l.Env)) {
		if name == "" || strings.ContainsAny(name, "=\x00") || strings.ContainsRune(l.Env[name], 0) {
			return nil, invalid("environment variable")
		}
		w.env = append(w.env, envVar{Name: name, Value: literal(l.Env[name])})
	}
	var info ImageInfo
	if p.imageInfo != nil {
		var got ImageInfo
		err := p.caller(ctx, "image info", func(ctx context.Context) (err error) {
			got, err = p.imageInfo(ctx, l.Image)
			return err
		})
		if err != nil {
			return nil, err
		}
		info = got
		w.target = info.Target
		if info.Target.OS != "linux" || info.Target.Arch == "" {
			return nil, invalid("only linux images with a known architecture")
		}
	}
	command := l.Command
	if len(l.Wrap) > 0 {
		var args []string
		if command == nil {
			if len(info.Entrypoint) == 0 {
				return nil, invalid("Wrap without a Command needs the entrypoint of the image, see WithImageInfo")
			}
			command, args = info.Entrypoint, info.Command
		}
		command = slices.Concat(l.Wrap, command, args)
	}
	w.command = literals(command)
	return w, p.planFiles(ctx, w, l.Inject)
}

func (p *Platform) planPorts(w *plan, ports []uint16) error {
	switch {
	case ports == nil:
		ports = []uint16{80, 443}
	case len(ports) == 0:
		return invalid("an empty list of ports; nil means 80 and 443")
	}
	ports = slices.Clone(ports)
	slices.Sort(ports)
	ports = slices.Compact(ports)
	if len(ports) > maxPorts {
		return invalid("more than %d ports", maxPorts)
	}
	for _, port := range ports {
		switch {
		case port == 0:
			return invalid("port 0")
		case port == dnsPort && w.dns:
			return invalid("port 53 is the DNS port")
		// A Service port that is also a target port makes a rule that names
		// the wrong one look right.
		case port >= p.gateway.FirstPort && port <= p.gateway.LastPort:
			return invalid("port %d is in the range of the gateway's target ports", port)
		}
	}
	w.ports = ports
	return nil
}

func (p *Platform) planFiles(ctx context.Context, w *plan, inject []isolation.Injection) error {
	seen := []string{}
	for _, in := range inject {
		switch {
		case !path.IsAbs(in.Path) || path.Clean(in.Path) != in.Path || in.Path == "/" || strings.ContainsAny(in.Path, ":\x00"):
			return invalid("injection path")
		case in.Copy:
			return invalid("an injection with Copy is not possible on Kubernetes: a mounted file is not a file of the root")
		case in.Open == nil:
			return invalid("injection without content")
		}
		for _, other := range seen {
			if other == in.Path || strings.HasPrefix(other, in.Path+"/") || strings.HasPrefix(in.Path, other+"/") {
				return invalid("injection paths overlap")
			}
		}
		seen = append(seen, in.Path)
	}
	remaining := p.injectionLimit
	for _, in := range inject {
		var data []byte
		var sum string
		limit := remaining
		err := p.caller(ctx, "injection", func(ctx context.Context) error {
			blob, err := in.Open(ctx, w.target)
			if err != nil {
				return err
			}
			if blob.Size > limit {
				if blob.Body != nil {
					_ = blob.Body.Close()
				}
				return errTooMuch
			}
			var buf bytes.Buffer
			if err := blob.Transfer(&buf); err != nil {
				return err
			}
			h := sha256.Sum256(buf.Bytes())
			data, sum = buf.Bytes(), hex.EncodeToString(h[:])
			return nil
		})
		if err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidLaunch, err)
		}
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("kubernetes: prepare: %w", err)
		}
		remaining -= int64(len(data))
		w.files = append(w.files, file{path: in.Path, mode: uint32(in.Mode.Perm()), data: data, sum: sum})
	}
	return nil
}

var errTooMuch = errors.New("the injected files are over the limit")
