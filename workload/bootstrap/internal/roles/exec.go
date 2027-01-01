package roles

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"

	"github.com/aurimasniekis/go-x/pki/trust"
	"github.com/aurimasniekis/go-x/workload/bootstrap"
	"github.com/aurimasniekis/go-x/workload/bootstrap/internal/identity"
)

// defaultPath is searched when the environment has no PATH.
const defaultPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// environment is a list of variables that keeps its order and what it does not
// change.
type environment struct {
	list []string
	at   map[string]int // the first entry of a name, which is the one that counts
}

func newEnvironment(list []string) *environment {
	e := &environment{list: slices.Clone(list), at: map[string]int{}}
	for i, entry := range e.list {
		name, _, ok := strings.Cut(entry, "=")
		if _, seen := e.at[name]; ok && !seen {
			e.at[name] = i
		}
	}
	return e
}

func (e *environment) get(name string) (string, bool) {
	i, ok := e.at[name]
	if !ok {
		return "", false
	}
	return e.list[i][len(name)+1:], true
}

func (e *environment) set(name, value string) {
	if i, ok := e.at[name]; ok {
		e.list[i] = name + "=" + value
		return
	}
	e.at[name] = len(e.list)
	e.list = append(e.list, name+"="+value)
}

func (e *environment) values() map[string]string {
	all := make(map[string]string, len(e.at))
	for name := range e.at {
		all[name], _ = e.get(name)
	}
	return all
}

// exec reads the configuration, sets the variables and replaces the process
// with the command.
func (p Process) exec(args []string) int {
	values, command, err := flags(args, "--config")
	if err != nil {
		return p.fail(bootstrap.ExitError, err)
	}
	if len(command) == 0 {
		return p.fail(bootstrap.ExitError, fmt.Errorf("%w; %w", errNoExec, errUsage))
	}
	content, err := readFile(filepath.Join(configDir(values), bootstrap.ConfigFile), bootstrap.MaxConfigBytes)
	if err != nil {
		return p.fail(bootstrap.ExitError, err)
	}
	config, err := bootstrap.ParseConfig(content)
	if err != nil {
		return p.fail(bootstrap.ExitError, err)
	}
	env, report, err := apply(config, p.Environ)
	if err != nil {
		return p.fail(bootstrap.ExitError, err)
	}
	if config.Report != "" {
		// The report only informs: the workload starts without it.
		if err := writeReport(config.Report, report); err != nil {
			_, _ = fmt.Fprintln(p.Stderr, "bootstrap: report not written:", err)
		}
	}
	return p.execute(command, env)
}

// apply returns the environment of the command and what was done to it.
func apply(c bootstrap.Config, environ []string) (*environment, bootstrap.Report, error) {
	info, _ := debug.ReadBuildInfo()
	report := bootstrap.Report{Protocol: bootstrap.Protocol, Version: identity.Version(info)}
	env := newEnvironment(environ)
	for _, name := range slices.Sorted(maps.Keys(c.Env)) {
		if _, forced := c.Force[name]; forced {
			continue
		}
		if _, ok := env.get(name); ok {
			report.Kept = append(report.Kept, name)
			continue
		}
		env.set(name, c.Env[name])
		report.Set = append(report.Set, name)
	}
	for _, name := range slices.Sorted(maps.Keys(c.Force)) {
		env.set(name, c.Force[name])
		report.Forced = append(report.Forced, name)
	}
	if c.TrustDir == "" {
		return env, report, nil
	}
	plan, err := trustPlan(c.TrustDir, env.values())
	if err != nil {
		return nil, report, err
	}
	for _, name := range slices.Sorted(maps.Keys(plan.Env)) {
		env.set(name, plan.Env[name])
		if !slices.Contains(report.Set, name) && !slices.Contains(report.Forced, name) {
			report.Set = append(report.Set, name)
		}
	}
	slices.Sort(report.Set)
	report.Warnings = plan.Warnings
	return env, report, nil
}

// trustPlan says which variables point the runtimes at the files in dir. It
// writes nothing: the files are there already.
func trustPlan(dir string, env map[string]string) (trust.Plan, error) {
	var bundles [2]trust.Bundle
	for i, name := range []string{trust.FullFile, trust.ExtraFile} {
		content, err := readFile(path.Join(dir, name), trust.MaxBundleBytes)
		if err != nil {
			return trust.Plan{}, fmt.Errorf("trust directory: %w", err)
		}
		if bundles[i], err = trust.ParsePEM(content); err != nil {
			return trust.Plan{}, fmt.Errorf("trust directory: %s: %w", name, err)
		}
	}
	_, err := os.Stat(path.Join(dir, trust.PKCS12File))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return trust.Plan{}, fmt.Errorf("trust directory: %w", err)
	}
	hasStore := err == nil
	// The system adapter is for platforms, which replace the image's files.
	adapters := slices.DeleteFunc(trust.Defaults(), func(a trust.Adapter) bool {
		return a.Name() == "system" || a.Name() == "java" && !hasStore
	})
	plan, err := trust.Prepare(trust.Input{Full: bundles[0], Extra: bundles[1], Dir: dir, Env: env}, adapters...)
	if err != nil {
		return trust.Plan{}, err
	}
	if !hasStore {
		plan.Warnings = append(plan.Warnings, "java: no "+trust.PKCS12File+" in the trust directory; not covered")
	}
	return plan, nil
}

// writeReport replaces the file name, also a link, with the report.
func writeReport(name string, report bootstrap.Report) (err error) {
	content, err := json.Marshal(report)
	if err != nil {
		return fmt.Errorf("encode: %w", err)
	}
	f, err := os.CreateTemp(filepath.Dir(name), ".bootstrap-report-*")
	if err != nil {
		return fmt.Errorf("create: %w", err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.Remove(f.Name()))
		}
	}()
	_, err = f.Write(append(content, '\n'))
	if err := errors.Join(err, f.Chmod(0o644), f.Close()); err != nil {
		return fmt.Errorf("write: %w", err)
	}
	if err := os.Rename(f.Name(), name); err != nil {
		return fmt.Errorf("rename: %w", err)
	}
	return nil
}

// execute replaces the process with the command, searching PATH as execvp
// does. It returns only when that failed.
func (p Process) execute(command []string, env *environment) int {
	name := command[0]
	candidates := []string{name}
	if name != "" && !strings.Contains(name, "/") {
		search, ok := env.get("PATH")
		if !ok {
			search = defaultPath
		}
		candidates = candidates[:0]
		for _, dir := range filepath.SplitList(search) {
			if dir == "" {
				dir = "."
			}
			candidates = append(candidates, dir+"/"+name)
		}
	}
	code, cause := bootstrap.ExitNotFound, error(syscall.ENOENT)
	for _, candidate := range candidates {
		if candidate == "" {
			break
		}
		err := p.Exec(candidate, command, env.list)
		if err == nil {
			return 0 // only a stand-in for Exec returns then
		}
		if errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ENOTDIR) {
			continue
		}
		if errors.Is(err, syscall.EACCES) {
			// A directory of PATH that cannot be searched holds nothing.
			if _, statErr := os.Stat(candidate); statErr == nil {
				code, cause = bootstrap.ExitCannotExec, err
			}
			continue
		}
		code, cause = bootstrap.ExitCannotExec, err
		break
	}
	return p.fail(code, fmt.Errorf("exec %q: %w", name, cause))
}
