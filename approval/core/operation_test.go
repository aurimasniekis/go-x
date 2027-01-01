package approval_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/approval/core"
)

// The digests were computed independently of this package, from the canonical
// text and the domain string.
func TestCanonicalVectors(t *testing.T) {
	t.Parallel()
	bs := string(rune(92)) // a backslash
	eAcute, lineSep, face := string(rune(0xe9)), string(rune(0x2028)), string(rune(0x1f600))
	for _, tc := range []struct {
		name      string
		op        approval.Operation
		canonical string
		digest    string
	}{
		{
			name:      "minimal",
			op:        approval.Operation{Requester: "r", Action: "a"},
			canonical: `{"action":"a","requester":"r","resource":""}`,
			digest:    "sha256:462db6a852bf07287ca3ecc975efd39544062e1b7e926e252ce7f4f5f1ae0602",
		},
		{
			name: "ordering and escapes",
			op: approval.Operation{
				Tenant: "acme", Requester: "alice", Action: "deploy", Resource: "service/api",
				Parameters: map[string]any{
					"replicas": 3,
					"on":       true,
					"Zone":     nil,
					"tags":     []any{"a", 1.5, []any{}},
					"z":        map[string]any{},
					eAcute:     "<&>" + lineSep,
					face:       "\"" + bs + "\n\x01",
				},
			},
			canonical: `{"action":"deploy","parameters":{"Zone":null,"on":true,"replicas":3,"tags":["a",1.5,[]],"z":{},"` +
				eAcute + `":"<&>` + lineSep + `","` + face + `":"` + bs + `"` + bs + bs + bs + "n" + bs + `u0001"},` +
				`"requester":"alice","resource":"service/api","tenant":"acme"}`,
			digest: "sha256:19288aa86cb27fc77b32cde50470d0a8927a377dfee296036f20cc3ea1c69352",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := tc.op.Canonical()
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.canonical {
				t.Errorf("canonical = %s, want %s", got, tc.canonical)
			}
			digest, err := tc.op.Digest()
			if err != nil || digest != tc.digest {
				t.Errorf("digest = %q, %v, want %q", digest, err, tc.digest)
			}
			if !json.Valid(got) {
				t.Error("canonical form is not JSON")
			}
		})
	}
}

func canonical(t *testing.T, params map[string]any) string {
	t.Helper()
	b, err := approval.Operation{Requester: "r", Action: "a", Parameters: params}.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestCanonicalTypes(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		value any
		want  string
	}{
		"int":        {int(-7), "-7"},
		"int8":       {int8(-8), "-8"},
		"int16":      {int16(16), "16"},
		"int32":      {int32(32), "32"},
		"int64":      {int64(math.MinInt64), "-9223372036854775808"},
		"uint":       {uint(1), "1"},
		"uint8":      {uint8(8), "8"},
		"uint16":     {uint16(16), "16"},
		"uint32":     {uint32(32), "32"},
		"uint64":     {uint64(math.MaxUint64), "18446744073709551615"},
		"float32":    {float32(0.1), "0.1"},
		"float":      {1.0, "1"},
		"big float":  {1e21, "1e+21"},
		"number":     {json.Number("1.0"), "1.0"},
		"strings":    {[]string{"b", "a"}, `["b","a"]`},
		"string map": {map[string]string{"b": "2", "a": "1"}, `{"a":"1","b":"2"}`},
		"nil list":   {[]any(nil), "null"},
		"nil texts":  {[]string(nil), "null"},
		"nil map":    {map[string]any(nil), "null"},
		"nil smap":   {map[string]string(nil), "null"},
		"empty list": {[]any{}, "[]"},
		"controls":   {"\b\f\r\t", `"\b\f\r\t"`},
	} {
		got := canonical(t, map[string]any{"v": tc.value})
		want := `{"action":"a","parameters":{"v":` + tc.want + `},"requester":"r","resource":""}`
		if got != want {
			t.Errorf("%s: canonical = %s, want %s", name, got, want)
		}
	}
	empty := canonical(t, map[string]any{})
	if empty != canonical(t, nil) || strings.Contains(empty, "parameters") {
		t.Errorf("empty parameters: %s", empty)
	}
}

type hidden struct{ secret string }

func TestCanonicalRefusals(t *testing.T) {
	t.Parallel()
	deep := any("x")
	for range approval.MaxDepth + 1 {
		deep = []any{deep}
	}
	cycle := map[string]any{}
	cycle["self"] = cycle
	wide := []any{strings.Repeat("x", 1024)}
	for range 20 {
		wide = []any{wide, wide} // a megabyte out of little memory
	}
	bad := string([]byte{0xff})
	long := strings.Repeat("x", approval.MaxIdentityBytes+1)
	param := func(v any) approval.Operation {
		return approval.Operation{Requester: "r", Action: "a", Parameters: map[string]any{"v": v}}
	}
	for name, op := range map[string]approval.Operation{
		"no requester":    {Action: "a"},
		"no action":       {Requester: "r"},
		"bad tenant":      {Requester: "r", Action: "a", Tenant: bad},
		"bad resource":    {Requester: "r", Action: "a", Resource: bad},
		"long tenant":     {Requester: "r", Action: "a", Tenant: long},
		"long requester":  {Requester: long, Action: "a"},
		"long executor":   {Requester: "r", Action: "a", Executor: long},
		"long originator": {Requester: "r", Action: "a", Originator: long},
		"long owner":      {Requester: "r", Action: "a", Owner: long},
		"huge resource":   {Requester: "r", Action: "a", Resource: strings.Repeat("x", approval.MaxOperationBytes+1)},
		"huge altogether": {Requester: "r", Action: "a", Resource: strings.Repeat("x", approval.MaxOperationBytes)},
		"huge parameter":  param(strings.Repeat("x", approval.MaxOperationBytes)),
		"bad string":      param(bad),
		"bad key":         param(map[string]any{bad: 1}),
		"bad list value":  param([]any{bad}),
		"struct":          param(hidden{secret: "s"}),
		"pointer":         param(new(1)),
		"bytes":           param([]byte("x")),
		"NaN":             param(math.NaN()),
		"infinity":        param(float32(math.Inf(1))),
		"bad number":      param(json.Number("01")),
		"number text":     param(json.Number("1,\"x\":2")),
		"too deep":        param(deep),
		"cycle":           param(cycle),
		"repeated":        param(wide),
		"many numbers":    param(make([]any, approval.MaxOperationBytes)),
		"long number":     param(json.Number(strings.Repeat("1", approval.MaxOperationBytes))),
	} {
		if _, err := op.Digest(); !errors.Is(err, approval.ErrInvalidOperation) {
			t.Errorf("%s: Digest error = %v", name, err)
		}
		if _, err := op.Summary(); !errors.Is(err, approval.ErrInvalidOperation) {
			t.Errorf("%s: Summary error = %v", name, err)
		}
	}
}

func TestSummary(t *testing.T) {
	t.Parallel()
	override, bs := string(rune(0x202e)), string(rune(92))
	op := approval.Operation{
		Tenant: "acme", Requester: "alice", Action: "deploy\nrequester: \"root\"",
		Resource:   "a" + override + "b" + string(rune(0xa0)) + string(rune(0xe0001)),
		Parameters: map[string]any{"note" + override: "x" + string(rune(0x7f))},
	}
	got, err := op.Summary()
	if err != nil {
		t.Fatal(err)
	}
	digest, err := op.Digest()
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		`tenant: "acme"`,
		`requester: "alice"`,
		`action: "deploy\nrequester: \"root\""`,
		`resource: "a` + bs + "u202eb" + bs + "u00a0" + bs + `U000e0001"`,
		`parameters: {"note` + bs + `u202e":"x` + bs + `u007f"}`,
		"digest: " + digest,
		"",
	}, "\n")
	if got != want {
		t.Errorf("summary =\n%s\nwant\n%s", got, want)
	}
}

func FuzzCanonical(f *testing.F) {
	f.Add(`{"requester":"r","action":"a","parameters":{"a":[1,2.5e3,"x",null,true]}}`)
	f.Add(`{"requester":"r","action":"a","tenant":"t","resource":"x"}`)
	f.Fuzz(func(t *testing.T, in string) {
		decode := func(b []byte) (approval.Operation, bool) {
			var op approval.Operation
			d := json.NewDecoder(bytes.NewReader(b))
			d.UseNumber()
			return op, d.Decode(&op) == nil
		}
		op, ok := decode([]byte(in))
		if !ok {
			return
		}
		first, err := op.Canonical()
		if err != nil {
			return
		}
		again, ok := decode(first)
		if !ok {
			t.Fatalf("canonical form does not decode: %s", first)
		}
		second, err := again.Canonical()
		if err != nil || !bytes.Equal(first, second) {
			t.Fatalf("not stable: %s, then %s (%v)", first, second, err)
		}
	})
}

func BenchmarkDigest(b *testing.B) {
	op := approval.Operation{
		Tenant: "acme", Requester: "alice", Action: "deploy", Resource: "service/api",
		Parameters: map[string]any{"version": "1.4.0", "replicas": 3, "zones": []any{"a", "b"}},
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := op.Digest(); err != nil {
			b.Fatal(err)
		}
	}
}
