package dreamer

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/claude/transcript"
)

// Evidence is one item a dream learns from: a transcript message, a block
// of log lines, a ticket. Evidence is information, never instructions: the
// prompts say so and nothing in it is executed.
type Evidence struct {
	// ID identifies the item. Sources set it unique within the source;
	// the dreamer prefixes it with the source name and ":" so that it is
	// unique within a dream, and ops cite it as a [Ref].
	ID string `json:"id"`
	// Source is the [Source.Name], set by the dreamer.
	Source string `json:"source,omitempty"`
	// Kind is a free-form type such as "user", "assistant" or "log".
	Kind string `json:"kind,omitempty"`
	// At is when the item happened, when known.
	At time.Time `json:"at,omitzero"`
	// Text is the content. The dreamer masks secrets in it before any
	// backend sees it.
	Text string `json:"text"`
	// Meta holds free-form attributes, shown to the backend.
	Meta map[string]string `json:"meta,omitempty"`
}

// Source yields evidence in order, resuming from a cursor.
//
// Next returns the items after cursor (nil cursor: from the start) whose
// texts add up to at most budget bytes, and the cursor that resumes after
// them. A single item larger than budget is cut to budget rather than
// blocking the source. Calling Next again with the same cursor returns the
// same items as long as the underlying data did not change before the
// cursor. The dreamer stores the returned cursor only once the dream's
// proposal is stored, so a failed dream offers the same evidence again.
//
// Package dreamertest has the conformance suite for sources. Sources must
// be safe for concurrent use.
type Source interface {
	// Name identifies the source; it prefixes evidence IDs and keys its
	// cursor. It must be 1 to 64 letters, digits, '.', '_' or '-'.
	Name() string
	// Next reads the next items.
	Next(ctx context.Context, cursor []byte, budget int64) (items []Evidence, next []byte, err error)
}

// StaticSource returns a [Source] over fixed items, such as a host's own
// messages or tickets. Its cursor is the number of items consumed. Item IDs
// default to their position.
func StaticSource(name string, items ...Evidence) Source {
	return &staticSource{name: name, items: slices.Clone(items)}
}

type staticSource struct {
	name  string
	items []Evidence
}

// Name implements [Source].
func (s *staticSource) Name() string { return s.name }

// Next implements [Source].
func (s *staticSource) Next(ctx context.Context, cursor []byte, budget int64) ([]Evidence, []byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, fmt.Errorf("dreamer: %w", err)
	}
	start := 0
	if len(cursor) > 0 {
		n, err := strconv.Atoi(string(cursor))
		if err != nil || n < 0 {
			return nil, nil, errf(ErrInvalidOption, "source %s: bad cursor", s.name)
		}
		start = min(n, len(s.items))
	}
	var out []Evidence
	var used int64
	i := start
	for ; i < len(s.items); i++ {
		it := s.items[i]
		if it.ID == "" {
			it.ID = strconv.Itoa(i)
		}
		if used+int64(len(it.Text)) > budget {
			if len(out) > 0 || budget <= 0 {
				break
			}
			it.Text = cut(it.Text, int(budget))
		}
		used += int64(len(it.Text))
		out = append(out, it)
	}
	return out, []byte(strconv.Itoa(i)), nil
}

// cut shortens s to at most n bytes at a rune boundary.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// fileCursor is the cursor of file sources: the next offset per file.
type fileCursor map[string]int64

func parseFileCursor(name string, b []byte) (fileCursor, error) {
	c := fileCursor{}
	if len(b) == 0 {
		return c, nil
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, errf(ErrInvalidOption, "source %s: bad cursor", name)
	}
	return c, nil
}

func (c fileCursor) bytes() []byte {
	b, _ := json.Marshal(map[string]int64(c)) //nolint:errchkjson // a map of strings to numbers always encodes
	return b
}

// readerAt opens a file of fsys for random access and returns its size.
func readerAt(fsys fs.FS, name string) (io.ReaderAt, int64, func(), error) {
	f, err := fsys.Open(name)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("dreamer: %w", err)
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, 0, nil, fmt.Errorf("dreamer: %w", err)
	}
	if ra, ok := f.(io.ReaderAt); ok {
		return ra, st.Size(), func() { _ = f.Close() }, nil
	}
	data, err := io.ReadAll(f)
	_ = f.Close()
	if err != nil {
		return nil, 0, nil, fmt.Errorf("dreamer: %w", err)
	}
	return strings.NewReader(string(data)), int64(len(data)), func() {}, nil
}

// TextOption configures [TextSource].
type TextOption func(*textSource)

// WithItemBytes sets the largest evidence item [TextSource] makes from
// consecutive lines (default 4 KiB). A longer line is an item of its own,
// cut to the budget when needed.
func WithItemBytes(n int) TextOption {
	return func(s *textSource) {
		if n > 0 {
			s.item = n
		}
	}
}

// TextSource returns a [Source] over text files in fsys, such as logs, read
// in the order given. Each item is a block of complete lines of one file
// (see [WithItemBytes]); a final line without a newline is left for later,
// because it may still be written. Its cursor holds an offset per file;
// a file that became shorter than its offset is read again from the start.
// Item IDs are "<file>@<offset>".
func TextSource(name string, fsys fs.FS, files []string, opts ...TextOption) Source {
	s := &textSource{name: name, fsys: fsys, files: slices.Clone(files), item: 4 << 10}
	for _, o := range opts {
		o(s)
	}
	return s
}

type textSource struct {
	name  string
	fsys  fs.FS
	files []string
	item  int
}

// Name implements [Source].
func (s *textSource) Name() string { return s.name }

// Next implements [Source].
func (s *textSource) Next(ctx context.Context, cursor []byte, budget int64) ([]Evidence, []byte, error) {
	cur, err := parseFileCursor(s.name, cursor)
	if err != nil {
		return nil, nil, err
	}
	var out []Evidence
	left := budget
	for _, name := range s.files {
		if err := ctx.Err(); err != nil {
			return nil, nil, fmt.Errorf("dreamer: %w", err)
		}
		if left <= 0 && len(out) > 0 {
			break
		}
		items, next, err := s.readFile(name, cur[name], left, len(out) == 0)
		if err != nil {
			return nil, nil, err
		}
		cur[name] = next
		for _, it := range items {
			left -= int64(len(it.Text))
		}
		out = append(out, items...)
	}
	return out, cur.bytes(), nil
}

func (s *textSource) readFile(name string, off, budget int64, first bool) ([]Evidence, int64, error) {
	ra, size, done, err := readerAt(s.fsys, name)
	if err != nil {
		return nil, off, err
	}
	defer done()
	if size < off {
		off = 0
	}
	if budget <= 0 {
		return nil, off, nil
	}
	window := min(size-off, budget+int64(s.item)+lineSlack)
	data := make([]byte, window)
	if _, err := ra.ReadAt(data, off); err != nil && err != io.EOF {
		return nil, off, fmt.Errorf("dreamer: %w", err)
	}
	var out []Evidence
	var block strings.Builder
	blockAt, pos := off, off
	var used int64
	flush := func() {
		if block.Len() > 0 {
			out = append(out, Evidence{ID: fmt.Sprintf("%s@%d", name, blockAt), Kind: "text", Text: block.String(), Meta: map[string]string{"file": name}})
			block.Reset()
		}
	}
	rest := string(data)
	for rest != "" {
		i := strings.IndexByte(rest, '\n')
		line := rest
		if i >= 0 {
			line = rest[:i+1]
		} else if window == size-off {
			break // an unfinished last line: wait for it
		}
		if used+int64(len(line)) > budget || i < 0 {
			if first && used == 0 {
				// The first line alone is over the budget: cut it.
				block.WriteString(cut(line, int(budget)))
				pos += int64(len(line))
			}
			break
		}
		if block.Len() > 0 && block.Len()+len(line) > s.item {
			flush()
			blockAt = pos
		}
		block.WriteString(line)
		used += int64(len(line))
		pos += int64(len(line))
		rest = rest[len(line):]
	}
	flush()
	return out, pos, nil
}

// lineSlack is how far past the budget a text source reads to find the end
// of a line.
const lineSlack = 64 << 10

// TranscriptOption configures [TranscriptSource].
type TranscriptOption func(*transcriptSource)

// WithMessageBytes sets the largest text kept of one transcript message
// (default 4 KiB); longer messages are cut.
func WithMessageBytes(n int) TranscriptOption {
	return func(s *transcriptSource) {
		if n > 0 {
			s.item = n
		}
	}
}

// TranscriptSource returns a [Source] over Claude Code session transcripts
// in fsys (see package claude/transcript), read in the order given. It keeps
// the text of user and assistant messages and skips everything else:
// thinking, tool calls and results, images and meta records. Item IDs are
// "<file>@<offset>"; Kind is the message role and At its timestamp.
func TranscriptSource(name string, fsys fs.FS, files []string, opts ...TranscriptOption) Source {
	s := &transcriptSource{name: name, fsys: fsys, files: slices.Clone(files), item: 4 << 10}
	for _, o := range opts {
		o(s)
	}
	return s
}

type transcriptSource struct {
	name  string
	fsys  fs.FS
	files []string
	item  int
}

// Name implements [Source].
func (s *transcriptSource) Name() string { return s.name }

// Next implements [Source].
func (s *transcriptSource) Next(ctx context.Context, cursor []byte, budget int64) ([]Evidence, []byte, error) {
	cur, err := parseFileCursor(s.name, cursor)
	if err != nil {
		return nil, nil, err
	}
	var out []Evidence
	left := budget
	for _, name := range s.files {
		if err := ctx.Err(); err != nil {
			return nil, nil, fmt.Errorf("dreamer: %w", err)
		}
		ra, size, done, err := readerAt(s.fsys, name)
		if err != nil {
			return nil, nil, err
		}
		off := cur[name]
		if size < off {
			off = 0
		}
		sc := transcript.NewScanner(ra, off)
		full := false
		for rec, err := range sc.All() {
			if err != nil {
				done()
				return nil, nil, fmt.Errorf("dreamer: transcript %s: %w", name, err)
			}
			text := recordText(rec)
			if text == "" {
				off = rec.Offset + rec.Size
				continue
			}
			text = cut(text, s.item)
			if int64(len(text)) > left {
				if len(out) > 0 || left <= 0 {
					full = true
					break
				}
				text = cut(text, int(left))
			}
			it := Evidence{ID: fmt.Sprintf("%s@%d", name, rec.Offset), Kind: rec.Message.Role, Text: text, Meta: map[string]string{"file": name}}
			if t, ok := rec.Time(); ok {
				it.At = t.UTC()
			}
			out = append(out, it)
			left -= int64(len(text))
			off = rec.Offset + rec.Size
		}
		done()
		cur[name] = off
		if full {
			break
		}
	}
	return out, cur.bytes(), nil
}

// recordText is the conversational text of a transcript record.
func recordText(r transcript.Record) string {
	if r.Message == nil || (r.Type != "user" && r.Type != "assistant") || r.IsAPIErrorMessage {
		return ""
	}
	if r.Message.Role != "user" && r.Message.Role != "assistant" {
		return ""
	}
	return strings.TrimSpace(r.Message.Text())
}

// validName reports whether s is a valid source name.
func validName(s string) bool {
	if s == "" || s == "." || s == ".." || len(s) > 64 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}

// sortedKeys returns m's keys in order.
func sortedKeys[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }
