package dreamer

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/aurimasniekis/go-x/claude/headless"
	"github.com/aurimasniekis/go-x/llm/core"
)

// HeadlessOption configures [Headless].
type HeadlessOption func(*headlessBackend)

// WithHeadlessOptions adds options to every claude run, such as
// headless.WithModel or headless.WithSafeMode. They are applied after the
// backend's own, so they can override them.
func WithHeadlessOptions(opts ...headless.Option) HeadlessOption {
	return func(h *headlessBackend) { h.opts = append(h.opts, opts...) }
}

// Headless returns a workspace [Backend] that runs Claude Code in print mode
// (package claude/headless) in the dream's workspace: the collection in
// ./memory, each evidence item in ./evidence, and DREAM.md with the method,
// the dream's data and the rules. The agent gets the file tools only (Read,
// Glob, Grep, Edit, Write; no shell, no network), allowed to read the
// workspace and to write its memory directory only, edits notes in place and
// ends with a [Report] ([ReportSchema]) listing every change it made.
//
// The run is kept apart from the machine's Claude Code configuration as far
// as the CLI allows: --strict-mcp-config (no MCP servers from any
// configuration) and --setting-sources with no sources (no user, project or
// local settings, so no allow rules or hooks from them). Plugins installed
// in the configuration directory still load; give the client a fresh one
// (headless.WithConfigDir or headless.WithConfigFS) for full isolation.
// The evidence in the workspace is masked, but the unmasked transcripts and
// logs it came from may be readable by the claude process: rely on the
// permission rules above, and run claude as a user that cannot read them
// where that matters.
//
// The dreamer then diffs the workspace against the collection: each
// reported op takes its content from the workspace, an op whose effect is
// not in the workspace is rejected, and an edit no op reported is
// discarded. The guardrails then check the ops as in any other mode.
//
// The client must run claude on this machine, since the workspace is a local
// folder. [Budget.MaxTurns] and [Budget.MaxCost] (in USD) become the run's
// --max-turns and --max-budget-usd; running out of either ends the dream
// like [ErrBudget]. Claude Code's auto memory is turned off
// (CLAUDE_CODE_DISABLE_AUTO_MEMORY=1 and --settings autoMemoryEnabled=false):
// its instructions use another note format than the collection's. Options given with [WithHeadlessOptions] are applied
// last and can override all of the above.
func Headless(c *headless.Client, opts ...HeadlessOption) WorkspaceBackend {
	h := &headlessBackend{c: c}
	for _, o := range opts {
		o(h)
	}
	return h
}

type headlessBackend struct {
	c    *headless.Client
	opts []headless.Option
}

// Workspace implements [WorkspaceBackend].
func (h *headlessBackend) Workspace() bool { return true }

// headlessTools are the only tools a workspace dream gets.
const headlessTools = "Read,Glob,Grep,Edit,Write"

// headlessAllowed are the permission rules of a workspace dream: reads in
// the workspace (Claude Code applies Read rules to Glob and Grep too),
// edits in its memory directory. Anything else would need a permission
// prompt, which print mode refuses.
func headlessAllowed() []string {
	return []string{"Read(./**)", "Edit(./" + MemoryDir + "/**)", "Write(./" + MemoryDir + "/**)"}
}

// Dream implements [Backend].
func (h *headlessBackend) Dream(ctx context.Context, in *Input) (*Output, error) {
	if h.c == nil {
		return nil, errf(ErrInvalidOption, "headless backend needs a client")
	}
	if in.Dir == "" {
		return nil, errf(ErrInvalidOption, "headless backend needs a workspace")
	}
	if err := writeManifest(in); err != nil {
		return nil, err
	}
	opts := []headless.Option{
		headless.WithDir(in.Dir),
		headless.WithTools(strings.Split(headlessTools, ",")...),
		headless.WithAllowedTools(headlessAllowed()...),
		headless.WithStrictMCPConfig(),
		headless.WithSettingSources(),
		headless.WithPermissionMode(headless.PermissionAcceptEdits),
		headless.WithNoSessionPersistence(),
		headless.WithJSONSchema(json.RawMessage(reportSchema)),
		headless.WithAppendSystemPrompt(systemPrompt(in.Instructions)),
		headless.WithMaxTurns(in.Budget.MaxTurns),
		// Claude Code's auto memory carries its own system-prompt
		// instructions with another frontmatter format (nested
		// metadata.type) that [memory.ParseNote] refuses.
		headless.WithEnv("CLAUDE_CODE_DISABLE_AUTO_MEMORY", "1"),
		headless.WithSettingsJSON(map[string]any{"autoMemoryEnabled": false}),
	}
	if mc := in.Budget.MaxCost; mc.Amount > 0 {
		if mc.Currency != "" && mc.Currency != "USD" {
			return nil, errf(ErrInvalidOption, "the headless backend budgets in USD")
		}
		opts = append(opts, headless.WithMaxBudgetUSD(float64(mc.Amount)/float64(core.CostUnit)))
	}
	opts = append(opts, h.opts...)
	res, err := h.c.Run(ctx, "Read DREAM.md in the current directory and follow it. Finish with the report.", opts...)
	out := &Output{}
	if res != nil {
		out.Spend = headlessSpend(res)
		out.Raw = res.Result
	}
	if err != nil {
		if res != nil && (res.Subtype == headless.ResultErrorMaxBudgetUSD || res.Subtype == headless.ResultErrorMaxTurns) {
			return out, fmt.Errorf("%w: %w", ErrBudget, err)
		}
		return nil, fmt.Errorf("dreamer: claude: %w", err)
	}
	raw := res.StructuredOutput
	if len(raw) == 0 {
		raw = json.RawMessage(res.Result)
	}
	if err := json.Unmarshal(raw, &out.Report); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBadReport, err)
	}
	if len(res.StructuredOutput) > 0 {
		out.Raw = string(res.StructuredOutput)
	}
	return out, nil
}

func headlessSpend(res *headless.Result) Spend {
	u := res.Usage
	return Spend{
		Requests: 1,
		Turns:    res.NumTurns,
		Usage: core.Usage{
			Input: core.Int64(u.InputTokens), Output: core.Int64(u.OutputTokens),
			CacheRead: core.Int64(u.CacheReadInputTokens), CacheWrite: core.Int64(u.CacheCreationInputTokens),
		},
		Cost: core.Cost{Currency: "USD", Amount: int64(math.Round(res.TotalCostUSD * float64(core.CostUnit)))},
	}
}

// ManifestFile is the name of the workspace manifest a workspace backend
// writes for the agent.
const ManifestFile = "DREAM.md"

// writeManifest writes DREAM.md and the evidence files into the workspace.
func writeManifest(in *Input) error {
	evDir := filepath.Join(in.Dir, "evidence")
	if err := os.MkdirAll(evDir, 0o700); err != nil {
		return fmt.Errorf("dreamer: workspace: %w", err)
	}
	var list strings.Builder
	for i, e := range in.Evidence {
		name := fmt.Sprintf("%04d.txt", i+1)
		var b strings.Builder
		fmt.Fprintf(&b, "id: %s\nsource: %s\nkind: %s\n", e.ID, e.Source, e.Kind)
		if !e.At.IsZero() {
			fmt.Fprintf(&b, "at: %s\n", e.At.UTC().Format("2006-01-02T15:04:05Z"))
		}
		b.WriteString("\n" + e.Text + "\n")
		if err := os.WriteFile(filepath.Join(evDir, name), []byte(b.String()), 0o600); err != nil {
			return fmt.Errorf("dreamer: workspace: %w", err)
		}
		fmt.Fprintf(&list, "- evidence/%s: %s\n", name, e.ID)
	}
	parts := promptParts{
		index: in.Index, conflicts: in.Conflicts, expired: in.Expired, feedback: in.Feedback,
		today: in.Now.Format("2006-01-02"),
	}
	var m strings.Builder
	m.WriteString("# Dream\n\n")
	m.WriteString(systemPrompt(in.Instructions))
	m.WriteString("\n\n## Workspace\n\n" +
		"- The memory collection is in memory/. Edit, create and delete notes there\n" +
		"  directly with the file tools. memory/MEMORY.md is generated: do not edit it.\n" +
		"- Evidence items are in evidence/, one file per item, with the item ID in\n" +
		"  the first line. Do not change evidence/ or this file.\n" +
		"- Your final report must list every file you changed as an op, with\n" +
		"  paths relative to memory/ and its citations. Content may be left empty:\n" +
		"  it is read from the files. Changes missing from the report are\n" +
		"  discarded, and ops that do not match the files are rejected.\n\n")
	m.WriteString("## Evidence files\n\n")
	if list.Len() == 0 {
		m.WriteString("(no new evidence)\n")
	}
	m.WriteString(list.String())
	m.WriteString("\n## Data\n\n")
	m.WriteString(parts.render())
	if err := os.WriteFile(filepath.Join(in.Dir, ManifestFile), []byte(m.String()), 0o600); err != nil {
		return fmt.Errorf("dreamer: workspace: %w", err)
	}
	return nil
}
