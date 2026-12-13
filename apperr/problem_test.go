package apperr_test

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
)

func TestProblemMarshal(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		p    apperr.Problem
		want string
	}{
		{"empty", apperr.Problem{}, `{}`},
		{
			"standard members in order",
			apperr.Problem{
				Type: "about:blank", Title: "Not Found", Status: 404, Detail: "no such widget",
				Instance: "/widgets/7", Code: apperr.CodeNotFound,
			},
			`{"type":"about:blank","title":"Not Found","status":404,"detail":"no such widget","instance":"/widgets/7","code":"not_found"}`,
		},
		{
			"fields",
			apperr.Problem{Status: 422, Code: apperr.CodeInvalid, Errors: []apperr.FieldError{{Field: "name", Message: "is required"}}},
			`{"status":422,"code":"validation_failed","errors":[{"field":"name","message":"is required"}]}`,
		},
		{
			"extensions sorted, reserved names skipped, retry-after not in body",
			apperr.Problem{
				Status:     429,
				Extensions: map[string]any{"limit": 10, "action": "/login", "status": 1, "code": "x"},
				RetryAfter: time.Second,
			},
			`{"status":429,"action":"/login","limit":10}`,
		},
		{"extensions only", apperr.Problem{Extensions: map[string]any{"a": true}}, `{"a":true}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := json.Marshal(tt.p) // a value: the value receiver must apply
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tt.want {
				t.Errorf("Marshal =\n%s\nwant\n%s", got, tt.want)
			}
		})
	}
}

func TestProblemMarshalBadExtension(t *testing.T) {
	t.Parallel()

	p := &apperr.Problem{Extensions: map[string]any{"f": math.Inf(1)}}
	if _, err := json.Marshal(p); err == nil {
		t.Fatal("Marshal accepted +Inf")
	}
	rec := httptest.NewRecorder()
	if err := p.Write(rec); err == nil {
		t.Fatal("Write accepted an unencodable problem")
	}
	if rec.Body.Len() != 0 {
		t.Errorf("Write sent %q", rec.Body)
	}
	if err := p.WriteEnvelope(rec); err == nil {
		t.Fatal("WriteEnvelope accepted an unencodable problem")
	}
}

func TestProblemUnmarshal(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		in      string
		want    apperr.Problem
		wantErr bool
	}{
		{"not an object", `[1]`, apperr.Problem{}, true},
		{"invalid", `{`, apperr.Problem{}, true},
		{"null is a no-op", `null`, apperr.Problem{Detail: "stale"}, false},
		{
			"full",
			`{"type":"https://example.com/e#conflict","title":"Conflict","status":409,"detail":"taken","instance":"/x","code":"conflict","errors":[{"field":"name","message":"taken"}],"hint":"rename","n":2}`,
			apperr.Problem{
				Type: "https://example.com/e#conflict", Title: "Conflict", Status: 409, Detail: "taken", Instance: "/x",
				Code: apperr.CodeConflict, Errors: []apperr.FieldError{{Field: "name", Message: "taken"}},
				Extensions: map[string]any{"hint": "rename", "n": 2.0},
			},
			false,
		},
		{
			"wrong types are ignored",
			`{"type":1,"title":false,"status":"404","detail":{},"instance":[],"code":7,"errors":"bad"}`,
			apperr.Problem{},
			false,
		},
		{"empty errors", `{"errors":[]}`, apperr.Problem{}, false},
		{"huge extension number dropped", `{"big":1e400,"ok":1}`, apperr.Problem{Extensions: map[string]any{"ok": 1.0}}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := apperr.Problem{Detail: "stale", RetryAfter: time.Minute}
			err := json.Unmarshal([]byte(tt.in), &got)
			if (err != nil) != tt.wantErr {
				t.Fatalf("Unmarshal error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			tt.want.RetryAfter = time.Minute
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Unmarshal =\n%#v\nwant\n%#v", got, tt.want)
			}
		})
	}
}

func TestProblemUnmarshalNullKeepsValue(t *testing.T) {
	t.Parallel()

	p := apperr.Problem{Title: "kept", Status: 404}
	if err := json.Unmarshal([]byte(" null "), &p); err != nil {
		t.Fatal(err)
	}
	if p.Title != "kept" || p.Status != 404 {
		t.Errorf("null changed the problem: %+v", p)
	}
}

func TestProblemErr(t *testing.T) {
	t.Parallel()

	fields := []apperr.FieldError{{Field: "a", Message: "b"}}
	tests := []struct {
		name string
		p    apperr.Problem
		want apperr.Error
	}{
		{"code and detail", apperr.Problem{Code: "custom", Status: 400, Detail: "d", Title: "t"}, apperr.Error{Code: "custom", Message: "d"}},
		{"code from status", apperr.Problem{Status: 404, Title: "Not Found"}, apperr.Error{Code: apperr.CodeNotFound, Message: "Not Found"}},
		{"no status", apperr.Problem{}, apperr.Error{Code: apperr.CodeInternal}},
		{
			"fields and retry",
			apperr.Problem{Status: 429, Errors: fields, RetryAfter: 2 * time.Second},
			apperr.Error{Code: apperr.CodeRateLimited, Fields: fields, RetryAfter: 2 * time.Second},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := tt.p.Err()
			if got.Code != tt.want.Code || got.Message != tt.want.Message || got.RetryAfter != tt.want.RetryAfter ||
				got.Err != nil || !slices.Equal(got.Fields, tt.want.Fields) {
				t.Errorf("Err() = %#v, want %#v", *got, tt.want)
			}
		})
	}
}

func TestProblemEnvelope(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		p    apperr.Problem
		want string
	}{
		{"plain", apperr.Problem{Code: apperr.CodeNotFound, Detail: "no such widget"}, `{"error":{"code":"not_found","message":"no such widget"}}`},
		{"title fallback", apperr.Problem{Code: apperr.CodeInternal, Title: "Internal Server Error"}, `{"error":{"code":"internal_error","message":"Internal Server Error"}}`},
		{
			"fields and extensions",
			apperr.Problem{
				Code: apperr.CodeInvalid, Detail: "bad", Errors: []apperr.FieldError{{Field: "n", Message: "m"}},
				Extensions: map[string]any{"request_id": "r1"},
			},
			`{"error":{"code":"validation_failed","message":"bad","details":{"fields":[{"field":"n","message":"m"}],"request_id":"r1"}}}`,
		},
		{
			"fields only",
			apperr.Problem{Code: apperr.CodeInvalid, Errors: []apperr.FieldError{{Field: "n", Message: "m"}}},
			`{"error":{"code":"validation_failed","message":"","details":{"fields":[{"field":"n","message":"m"}]}}}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := json.Marshal(tt.p.Envelope())
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tt.want {
				t.Errorf("Envelope =\n%s\nwant\n%s", got, tt.want)
			}
		})
	}
}

func TestProblemWrite(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		p          apperr.Problem
		envelope   bool
		wantStatus int
		wantType   string
		wantRetry  string
	}{
		{"problem", apperr.Problem{Status: 404, Code: apperr.CodeNotFound}, false, 404, apperr.ProblemMediaType, ""},
		{"envelope", apperr.Problem{Status: 409, Code: apperr.CodeConflict}, true, 409, apperr.EnvelopeMediaType, ""},
		{"zero status", apperr.Problem{}, false, 500, apperr.ProblemMediaType, ""},
		{"bogus status", apperr.Problem{Status: 1000}, false, 500, apperr.ProblemMediaType, ""},
		{"status 100", apperr.Problem{Status: 100}, false, 500, apperr.ProblemMediaType, ""},
		{"status 200", apperr.Problem{Status: 200}, true, 500, apperr.EnvelopeMediaType, ""},
		{"status 999", apperr.Problem{Status: 999}, false, 500, apperr.ProblemMediaType, ""},
		{"retry whole seconds", apperr.Problem{Status: 429, RetryAfter: 3 * time.Second}, false, 429, apperr.ProblemMediaType, "3"},
		{"retry rounds up", apperr.Problem{Status: 503, RetryAfter: 1500 * time.Millisecond}, true, 503, apperr.EnvelopeMediaType, "2"},
		{"retry under a second", apperr.Problem{Status: 503, RetryAfter: time.Millisecond}, false, 503, apperr.ProblemMediaType, "1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			var err error
			if tt.envelope {
				err = tt.p.WriteEnvelope(rec)
			} else {
				err = tt.p.Write(rec)
			}
			if err != nil {
				t.Fatal(err)
			}
			res := rec.Result()
			checkHeaders(t, res, tt.wantStatus, tt.wantType, tt.wantRetry)
			if !json.Valid(rec.Body.Bytes()) {
				t.Errorf("body is not JSON: %q", rec.Body)
			}
			if !tt.envelope {
				var body struct{ Status int }
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Status != tt.wantStatus {
					t.Errorf("body status = %d (%v), want %d", body.Status, err, tt.wantStatus)
				}
			}
		})
	}
}

func TestWriterBadStatusHook(t *testing.T) {
	t.Parallel()

	for _, status := range []int{100, 200, 999} {
		pw := apperr.ProblemWriter{Status: func(apperr.Code) int { return status }}
		rec := httptest.NewRecorder()
		if err := pw.Write(rec, nil, apperr.New(apperr.CodeNotFound, "x")); err != nil {
			t.Fatal(err)
		}
		var body struct{ Status int }
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if rec.Code != 500 || body.Status != 500 {
			t.Errorf("hook %d: sent %d, body status %d, want 500 both", status, rec.Code, body.Status)
		}
	}
}

func TestProblemDecodeRFCErrors(t *testing.T) {
	t.Parallel()

	var p apperr.Problem
	in := `{"errors":[{"detail":"must be >= 18","pointer":"#/age"},{"field":"name","message":"required"},{}]}`
	if err := json.Unmarshal([]byte(in), &p); err != nil {
		t.Fatal(err)
	}
	want := []apperr.FieldError{{Field: "age", Message: "must be >= 18"}, {Field: "name", Message: "required"}}
	if !slices.Equal(p.Errors, want) {
		t.Errorf("Errors = %v, want %v", p.Errors, want)
	}
}

func TestEnvelopeFieldsAndCode(t *testing.T) {
	t.Parallel()

	p := apperr.Problem{Status: 404, Extensions: map[string]any{"fields": "mine"}, Errors: []apperr.FieldError{{Field: "a", Message: "b"}}}
	env := p.Envelope()
	if env.Error.Details["fields"] != "mine" {
		t.Errorf("fields extension overwritten: %v", env.Error.Details)
	}
	if env.Error.Code != apperr.CodeNotFound {
		t.Errorf("Code = %q, want not_found", env.Error.Code)
	}
}

func TestWriteDropsContentLength(t *testing.T) {
	t.Parallel()

	rec := httptest.NewRecorder()
	rec.Header().Set("Content-Length", "3")
	p := apperr.Problem{Status: 404}
	if err := p.Write(rec); err != nil {
		t.Fatal(err)
	}
	if got := rec.Header().Get("Content-Length"); got != "" {
		t.Errorf("Content-Length = %q, want none", got)
	}
}

func TestProblemWriteError(t *testing.T) {
	t.Parallel()

	p := &apperr.Problem{Status: 404}
	if err := p.Write(failingWriter{httptest.NewRecorder()}); !errors.Is(err, errWrite) {
		t.Errorf("Write error = %v, want errWrite", err)
	}
}

var errWrite = errors.New("connection reset")

type failingWriter struct{ *httptest.ResponseRecorder }

func (failingWriter) Write([]byte) (int, error) { return 0, errWrite }

func checkHeaders(t *testing.T, res *http.Response, status int, mediaType, retry string) {
	t.Helper()
	if res.StatusCode != status {
		t.Errorf("status = %d, want %d", res.StatusCode, status)
	}
	for k, want := range map[string]string{
		"Content-Type":           mediaType,
		"Cache-Control":          "no-store",
		"X-Content-Type-Options": "nosniff",
		"Retry-After":            retry,
	} {
		if got := res.Header.Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
}
