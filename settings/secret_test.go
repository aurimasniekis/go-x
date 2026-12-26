package settings_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/settings"
)

func TestSecretChangeJSON(t *testing.T) {
	t.Parallel()
	type body struct {
		P settings.SecretChange `json:"p"`
	}
	for _, c := range []struct {
		name, in string
		want     settings.SecretChange
		bad      bool
	}{
		{name: "absent", in: `{}`},
		{name: "null", in: `{"p":null}`},
		{name: "empty", in: `{"p":""}`},
		{name: "text", in: `{"p":"new"}`, want: settings.Replace("new")},
		{name: "clear", in: `{"p": {"clear": true}}`, want: settings.Clear()},
		{name: "clear false", in: `{"p":{"clear":false}}`, bad: true},
		{name: "extra member", in: `{"p":{"clear":true,"x":1}}`, bad: true},
		{name: "empty object", in: `{"p":{}}`, bad: true},
		{name: "number", in: `{"p":12345}`, bad: true},
		{name: "array", in: `{"p":["canary"]}`, bad: true},
		{name: "bool", in: `{"p":true}`, bad: true},
		{name: "placeholder", in: `{"p":"[REDACTED]"}`, bad: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var got body
			err := json.Unmarshal([]byte(c.in), &got)
			if c.bad {
				wantErr(t, err, settings.ErrInvalid)
				if apperr.CodeOf(err) != apperr.CodeInvalid || strings.Contains(err.Error(), "canary") {
					t.Fatal(err)
				}
				return
			}
			must(t, err)
			if !reflect.DeepEqual(got.P, c.want) {
				t.Fatalf("got %+v", got.P)
			}
		})
	}
}

func TestSecretChangeMarshalAndMap(t *testing.T) {
	t.Parallel()
	b, err := json.Marshal([]settings.SecretChange{{}, settings.Clear(), settings.Replace("canary")})
	must(t, err)
	if string(b) != `[null,{"clear":true},"[REDACTED]"]` {
		t.Fatalf("marshal = %s", b)
	}
	var m map[string]settings.SecretChange
	must(t, json.Unmarshal([]byte(`{"a":null,"b":{"clear":true}}`), &m))
	if len(m) != 2 || !reflect.DeepEqual(m["a"], settings.SecretChange{}) || !reflect.DeepEqual(m["b"], settings.Clear()) {
		t.Fatalf("map = %+v", m)
	}
}

func FuzzSecretChangeJSON(f *testing.F) {
	for _, s := range []string{`null`, `""`, `"x"`, `{"clear":true}`, `{"clear":1}`, `[]`, `"[REDACTED]"`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		var c settings.SecretChange
		if err := c.UnmarshalJSON(data); err != nil {
			wantErr(t, err, settings.ErrInvalid)
			return
		}
		b, err := c.MarshalJSON()
		must(t, err)
		if s := string(b); s != "null" && s != `{"clear":true}` && s != `"[REDACTED]"` {
			t.Fatalf("marshal = %s", s)
		}
	})
}

func TestETag(t *testing.T) {
	t.Parallel()
	for _, v := range []settings.Version{0, 1, 42, 1<<63 - 1} {
		got, err := settings.ParseETag(v.ETag())
		must(t, err)
		if got != v {
			t.Fatalf("round trip of %d = %d", v, got)
		}
	}
	for _, c := range []struct {
		in   string
		code apperr.Code
	}{
		{"", apperr.CodePreconditionRequired},
		{"1", apperr.CodePrecondition},
		{`""`, apperr.CodePrecondition},
		{`"`, apperr.CodePrecondition},
		{`"-1"`, apperr.CodePrecondition},
		{`"+1"`, apperr.CodePrecondition},
		{`"01"`, apperr.CodePrecondition},
		{`W/"1"`, apperr.CodePrecondition},
		{`"1", "2"`, apperr.CodePrecondition},
		{`*`, apperr.CodePrecondition},
		{`"9223372036854775808"`, apperr.CodePrecondition},
	} {
		_, err := settings.ParseETag(c.in)
		wantErr(t, err, settings.ErrVersion)
		if apperr.CodeOf(err) != c.code {
			t.Errorf("ParseETag(%q) code = %s", c.in, apperr.CodeOf(err))
		}
	}
}

func FuzzParseETag(f *testing.F) {
	for _, s := range []string{"", `"0"`, `"12"`, `W/"1"`, `"-0"`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		v, err := settings.ParseETag(s)
		if err != nil {
			wantErr(t, err, settings.ErrVersion)
			return
		}
		if v < 0 || v.ETag() != s {
			t.Fatalf("ParseETag(%q) = %d", s, v)
		}
	})
}
