package policy_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/aurimasniekis/go-x/policy/core"
)

const repositoryYAML = `apiVersion: policy/v1
id: repository-access
strategy: deny_overrides
params:
  reader: source-host/readonly
  limit: 10
default:
  effect: deny
  reason: No rule allows this
rules:
  - id: archived
    when: resource.archived
    result: {effect: deny, reason: Repository is archived}
  - id: read-own-project
    when: action == "repository.read" and resource.project == subject.project
    result:
      effect: allow
      obligations:
        - type: credential.use
          parameters: {reference: source-host/readonly}
  - id: production-write
    when: action == "repository.write" and resource.size <= params.limit
    result:
      effect: require_approval
      obligations:
        - type: approval.require
          parameters: {approvers: maintainers, count: 1}
`

const repositoryJSON = `{
  "apiVersion": "policy/v1",
  "id": "repository-access",
  "strategy": "deny_overrides",
  "params": {"reader": "source-host/readonly", "limit": 10},
  "default": {"effect": "deny", "reason": "No rule allows this"},
  "rules": [
    {"id": "archived", "when": "resource.archived", "result": {"effect": "deny", "reason": "Repository is archived"}},
    {"id": "read-own-project", "when": "action == \"repository.read\" and resource.project == subject.project",
     "result": {"effect": "allow", "obligations": [{"type": "credential.use", "parameters": {"reference": "source-host/readonly"}}]}},
    {"id": "production-write", "when": "action == \"repository.write\" and resource.size <= params.limit",
     "result": {"effect": "require_approval", "obligations": [{"type": "approval.require", "parameters": {"approvers": "maintainers", "count": 1}}]}}
  ]
}`

func repositoryGo() policy.Policy {
	return policy.Policy{
		ID:      "repository-access",
		Params:  map[string]any{"reader": "source-host/readonly", "limit": int64(10)},
		Default: &policy.RuleResult{Effect: policy.EffectDeny, Reason: "No rule allows this"},
		Rules: []policy.Rule{
			{ID: "archived", When: "resource.archived", Result: policy.RuleResult{Effect: policy.EffectDeny, Reason: "Repository is archived"}},
			{
				ID: "read-own-project", When: `action == "repository.read" and resource.project == subject.project`,
				Result: policy.RuleResult{Effect: policy.EffectAllow, Obligations: []policy.Obligation{
					{Type: "credential.use", Parameters: map[string]any{"reference": "source-host/readonly"}},
				}},
			},
			{
				ID: "production-write", When: `action == "repository.write" and resource.size <= params.limit`,
				Result: policy.RuleResult{Effect: policy.EffectRequireApproval, Obligations: []policy.Obligation{
					{Type: "approval.require", Parameters: map[string]any{"approvers": "maintainers", "count": 1.0}},
				}},
			},
		},
	}
}

type subject struct {
	Project string `json:"project"`
}

type resource struct {
	Project  string `json:"project"`
	Archived bool   `json:"archived"`
	Size     int    `json:"size"`
}

type request struct {
	Action   string   `json:"action"`
	Subject  subject  `json:"subject"`
	Resource resource `json:"resource"`
}

func requestSchema(tb testing.TB) *policy.Schema {
	tb.Helper()
	s, err := policy.SchemaOf[request]()
	if err != nil {
		tb.Fatalf("SchemaOf: %v", err)
	}
	return s
}

func TestFormsAgree(t *testing.T) {
	t.Parallel()
	fromYAML, err := policy.ParseYAML([]byte(repositoryYAML))
	if err != nil {
		t.Fatal(err)
	}
	fromJSON, err := policy.ParseJSON([]byte(repositoryJSON))
	if err != nil {
		t.Fatal(err)
	}
	forms := map[string]policy.Policy{"go": repositoryGo(), "json": fromJSON, "yaml": fromYAML}
	inputs := []request{
		{Action: "repository.read", Subject: subject{"a"}, Resource: resource{Project: "a"}},
		{Action: "repository.read", Subject: subject{"a"}, Resource: resource{Project: "b"}},
		{Action: "repository.read", Subject: subject{"a"}, Resource: resource{Project: "a", Archived: true}},
		{Action: "repository.write", Subject: subject{"a"}, Resource: resource{Project: "b", Size: 10}},
		{Action: "repository.write", Subject: subject{"a"}, Resource: resource{Project: "b", Size: 11}},
	}
	wantEffects := []policy.Effect{policy.EffectAllow, policy.EffectDeny, policy.EffectDeny, policy.EffectRequireApproval, policy.EffectDeny}
	e := newEngine(t)
	digest, err := repositoryGo().Digest()
	if err != nil || !strings.HasPrefix(digest, "sha256:") {
		t.Fatalf("digest %q, %v", digest, err)
	}
	var revision string
	var want []policy.Decision
	for name, p := range forms {
		got, err := p.Digest()
		if err != nil || got != digest {
			t.Fatalf("%s: digest %q, want %q (%v)", name, got, digest, err)
		}
		prog := compile(t, e, grant(p), requestSchema(t))
		if revision == "" {
			revision = prog.Revision()
		}
		if prog.Revision() != revision {
			t.Fatalf("%s: revision differs", name)
		}
		var decisions []policy.Decision
		for i, in := range inputs {
			d, err := prog.Evaluate(t.Context(), in)
			if err != nil || d.Effect != wantEffects[i] {
				t.Fatalf("%s input %d: %s, %v", name, i, d.Effect, err)
			}
			if d.Reasons[0].PolicyDigest != digest {
				t.Fatalf("%s: reason digest %q", name, d.Reasons[0].PolicyDigest)
			}
			// A typed input and its JSON form decide alike.
			replay, err := prog.Evaluate(t.Context(), map[string]any{
				"action":   in.Action,
				"subject":  map[string]any{"project": in.Subject.Project},
				"resource": map[string]any{"project": in.Resource.Project, "archived": in.Resource.Archived, "size": float64(in.Resource.Size)},
			})
			if err != nil || !reflect.DeepEqual(replay, d) {
				t.Fatalf("%s input %d: replay %+v, %v", name, i, replay, err)
			}
			decisions = append(decisions, d)
		}
		if want == nil {
			want = decisions
		} else if !reflect.DeepEqual(want, decisions) {
			t.Fatalf("%s: decisions differ", name)
		}
	}
}

func TestParseRefuses(t *testing.T) {
	t.Parallel()
	const head = "apiVersion: policy/v1\nid: a\n"
	yaml := map[string]string{
		"unknown field":    head + "ruls: []\n",
		"duplicate key":    head + "id: b\n",
		"second document":  head + "---\nid: b\n",
		"empty":            "",
		"anchor":           head + "params: {a: &x 1}\n",
		"alias":            head + "params: {a: &x 1, b: *x}\n",
		"merge key":        head + "params:\n  <<: {a: 1}\n",
		"non-string key":   head + "params: {1: a}\n",
		"explicit tag":     head + "params: {a: !!str 1}\n",
		"date":             head + "params: {a: 2024-01-01}\n",
		"octal":            head + "params: {a: 010}\n",
		"hexadecimal":      head + "params: {a: 0x1F}\n",
		"infinity":         head + "params: {a: .inf}\n",
		"not a number":     head + "params: {a: .nan}\n",
		"underscore":       head + "params: {a: 1_000}\n",
		"no apiVersion":    "id: a\n",
		"other apiVersion": "apiVersion: policy/v2\nid: a\n",
		"no id":            "apiVersion: policy/v1\n",
		"wrong type":       "apiVersion: policy/v1\nid: 5\n",
		"bool condition":   head + "rules: [{id: r, when: true, result: {effect: allow}}]\n",
		"unknown effect":   head + "rules: [{id: r, result: {effect: maybe}}]\n",
		"too large":        head + "description: " + strings.Repeat("a", 1<<20),
	}
	for name, doc := range yaml {
		t.Run("yaml "+name, func(t *testing.T) {
			t.Parallel()
			if _, err := policy.ParseYAML([]byte(doc)); !errors.Is(err, policy.ErrInvalidPolicy) {
				t.Errorf("error %v", err)
			}
		})
	}
	json := map[string]string{
		"unknown field":  `{"apiVersion":"policy/v1","id":"a","ruls":[]}`,
		"duplicate key":  `{"apiVersion":"policy/v1","id":"a","id":"b"}`,
		"other case":     `{"apiVersion":"policy/v1","ID":"a"}`,
		"second value":   `{"apiVersion":"policy/v1","id":"a"}{}`,
		"not an object":  `[]`,
		"too large":      `{"apiVersion":"policy/v1","id":"a","name":"` + strings.Repeat("a", 1<<20) + `"}`,
		"unknown nested": `{"apiVersion":"policy/v1","id":"a","rules":[{"id":"r","wen":"x"}]}`,
	}
	for name, doc := range json {
		t.Run("json "+name, func(t *testing.T) {
			t.Parallel()
			if _, err := policy.ParseJSON([]byte(doc)); !errors.Is(err, policy.ErrInvalidPolicy) {
				t.Errorf("error %v", err)
			}
		})
	}
}

func TestParseFS(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{
		"p/b.yaml": {Data: []byte("apiVersion: policy/v1\nid: b\n")},
		"p/a.json": {Data: []byte(`{"apiVersion":"policy/v1","id":"a"}`)},
		"p/c.yml":  {Data: []byte("apiVersion: policy/v1\nid: c\nlabels: {x: y}\n")},
		"dup.yaml": {Data: []byte("apiVersion: policy/v1\nid: a\n")},
		"bad.txt":  {Data: []byte("")},
		"bad.yaml": {Data: []byte("]")},
	}
	got, err := policy.ParseFS(fsys, "p/*", "p/a.json")
	if err != nil || len(got) != 3 || got[0].ID != "a" || got[1].ID != "b" || got[2].ID != "c" {
		t.Fatalf("%v, %v", got, err)
	}
	for name, patterns := range map[string][]string{
		"no patterns": nil, "no match": {"none/*"}, "bad pattern": {"["}, "unknown type": {"bad.txt"},
		"bad file": {"bad.yaml"}, "duplicate id": {"p/a.json", "dup.yaml"}, "a directory": {"p"},
	} {
		if _, err := policy.ParseFS(fsys, patterns...); !errors.Is(err, policy.ErrInvalidPolicy) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestDigestTellsChangesApart(t *testing.T) {
	t.Parallel()
	a, b := repositoryGo(), repositoryGo()
	b.Rules[0].Result.Reason = "changed"
	da, err := grant(a).Digest()
	if err != nil {
		t.Fatal(err)
	}
	db, err := grant(b).Digest()
	if err != nil || da == db {
		t.Fatalf("%s %s %v", da, db, err)
	}
	guard := grant(a)
	guard.Layers[0].Mode = policy.Guard
	if dg, err := guard.Digest(); err != nil || dg == da {
		t.Fatalf("mode is not covered: %v", err)
	}
	b.Params = map[string]any{"c": make(chan int)}
	if _, err := grant(b).Digest(); !errors.Is(err, policy.ErrInvalidPolicy) {
		t.Fatal(err)
	}
	if _, err := b.Digest(); !errors.Is(err, policy.ErrInvalidPolicy) {
		t.Fatal(err)
	}
}
