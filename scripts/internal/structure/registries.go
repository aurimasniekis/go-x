package structure

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/mod/semver"

	"github.com/aurimasniekis/go-x/scripts/internal/gen"
)

// tagSettings are the release-please settings that make tags exactly
// <module>/vX.Y.Z, the format the go command requires. They must be set at
// the top level and never overridden per package.
func tagSettings() map[string]any {
	return map[string]any{
		"release-type":             "go",
		"include-component-in-tag": true,
		"include-v-in-tag":         true,
		"tag-separator":            "/",
	}
}

// checkRegistries checks the release-please files. Their module lists are
// generated (`gox gen --check` compares them); this guards the settings
// that generation does not own.
func (c *checker) checkRegistries(context.Context) error {
	data, err := os.ReadFile(filepath.Join(c.root, gen.ReleaseConfigFile))
	if err != nil {
		c.addf("%s: %v", gen.ReleaseConfigFile, err)
		return nil
	}
	var cfg map[string]any
	if err := json.Unmarshal(data, &cfg); err != nil {
		c.addf("%s: %v", gen.ReleaseConfigFile, err)
		return nil
	}
	for key, want := range tagSettings() {
		if got, ok := cfg[key]; !ok || got != want {
			c.addf("%s: %q must be %v so tags are <module>/vX.Y.Z", gen.ReleaseConfigFile, key, want)
		}
	}
	if cfg["separate-pull-requests"] == true {
		c.addf("%s: \"separate-pull-requests\" must be false: one combined release pull request releases every module (CI release-check derives the modules from the manifest diff)", gen.ReleaseConfigFile)
	}
	packages, _ := cfg["packages"].(map[string]any)
	for name, raw := range packages {
		if _, ok := c.m.Module(name); !ok {
			c.addf("%s: package %q is not a module in the manifest (run `make gen`)", gen.ReleaseConfigFile, name)
		}
		settings, _ := raw.(map[string]any)
		for key := range tagSettings() {
			if _, ok := settings[key]; ok {
				c.addf("%s: package %q must not override %q", gen.ReleaseConfigFile, name, key)
			}
		}
		if comp, _ := settings["component"].(string); comp != name {
			c.addf("%s: package %q must have component %q", gen.ReleaseConfigFile, name, name)
		}
	}

	data, err = os.ReadFile(filepath.Join(c.root, gen.ReleaseManifestFile))
	if err != nil {
		c.addf("%s: %v", gen.ReleaseManifestFile, err)
		return nil
	}
	var versions map[string]string
	if err := json.Unmarshal(data, &versions); err != nil {
		c.addf("%s: %v", gen.ReleaseManifestFile, err)
		return nil
	}
	for name, v := range versions {
		if _, ok := c.m.Module(name); !ok {
			c.addf("%s: %q is not a module in the manifest", gen.ReleaseManifestFile, name)
		}
		if strings.HasPrefix(v, "v") || !semver.IsValid("v"+v) {
			c.addf("%s: %q has invalid version %q (want X.Y.Z without v)", gen.ReleaseManifestFile, name, v)
		}
	}
	return nil
}
