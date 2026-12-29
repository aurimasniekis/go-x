package gen

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/aurimasniekis/go-x/scripts/internal/repo"
)

// contentDir holds the docs site's pages, hand-written and generated.
const contentDir = "docs/content"

// CheckLinks returns one problem, naming the source file and line, for every
// link to a file or directory of this repository that does not exist in the
// tree under root. It covers the sources of the docs site: the READMEs of
// modules and examples, the module guides and the hand-written pages. A link
// is either a GitHub blob or tree URL of the main branch, or a relative link
// that the generator turns into one. The site build does not check external
// URLs, so nothing else would notice. It makes no network calls.
func CheckLinks(root string, m *repo.Manifest) ([]string, error) {
	c := &linkChecker{
		root:     root,
		absolute: regexp.MustCompile(regexp.QuoteMeta(m.GitHubURL()) + `/(?:blob|tree)/main(/[^\s)\]<>"'?#]*)?`),
	}
	for _, mod := range m.Modules {
		if err := c.module(mod.Name); err != nil {
			return nil, err
		}
	}
	for _, dir := range m.Examples {
		err := c.file(path.Join(dir, "README.md"), func(target string) (string, bool) {
			return path.Join(dir, target), true
		})
		if err != nil {
			return nil, err
		}
	}
	if err := c.pages(); err != nil {
		return nil, err
	}
	return c.problems, nil
}

type linkChecker struct {
	root     string
	absolute *regexp.Regexp // GitHub URLs into this repository's main branch
	problems []string
}

// module checks the README and the guides of the module name.
func (c *linkChecker) module(name string) error {
	dir := path.Join(name, GuidesDir)
	guides, err := ReadGuides(filepath.Join(c.root, filepath.FromSlash(dir)))
	if err != nil {
		return fmt.Errorf("module %s: %w", name, err)
	}
	err = c.file(path.Join(name, "README.md"), func(target string) (string, bool) {
		if _, ok := guidePageLink(target, guides); ok {
			return "", false
		}
		return path.Join(name, target), true
	})
	if err != nil {
		return err
	}
	for _, g := range guides {
		err := c.file(path.Join(dir, g.File), func(target string) (string, bool) {
			rel, ok := guideFileLink(target)
			return path.Join(name, rel), ok
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// pages checks the hand-written pages of the docs site.
func (c *linkChecker) pages() error {
	err := fs.WalkDir(os.DirFS(c.root), contentDir, func(rel string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(rel, ".md") {
			return err
		}
		// Relative links between pages are checked by the site build.
		return c.file(rel, nil)
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// file checks the links of the Markdown file rel; generated pages are
// skipped, as their sources are checked. relative returns the repository path
// that a relative link target leads to on GitHub, or false for a target that
// stays on the site; it is nil for files without such links.
func (c *linkChecker) file(rel string, relative func(target string) (string, bool)) error {
	data, err := os.ReadFile(filepath.Join(c.root, filepath.FromSlash(rel)))
	if err != nil {
		return fmt.Errorf("read %s: %w", rel, err)
	}
	if bytes.Contains(data, []byte(generatedHeader)) {
		return nil
	}
	replaceOutsideCode(data, func(line int, text []byte) []byte {
		if relative != nil {
			for _, match := range relativeLink.FindAllSubmatch(text, -1) {
				if p, ok := relative(string(match[1])); ok {
					c.check(rel, line, string(match[1]), p)
				}
			}
		}
		for _, match := range c.absolute.FindAllSubmatch(text, -1) {
			// Punctuation after a bare URL belongs to the sentence.
			p := strings.TrimRight(string(match[1]), ".,;:")
			c.check(rel, line, string(match[0]), path.Join(".", p))
		}
		return text
	})
	return nil
}

// check records a problem when the clean, slash-separated path p, which link
// leads to, is not in the tree.
func (c *linkChecker) check(file string, line int, link, p string) {
	if unescaped, err := url.PathUnescape(p); err == nil {
		p = unescaped
	}
	p = strings.TrimPrefix(path.Clean(p), "/")
	// A path that leaves the repository (../x) is not a valid fs path, so it
	// is reported too.
	if _, err := fs.Stat(os.DirFS(c.root), p); err == nil {
		return
	}
	c.problems = append(c.problems, fmt.Sprintf("%s:%d: link %q points to %s, which is not in the repository", file, line, link, p))
}
