package apperr_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/aurimasniekis/go-x/apperr"
)

func TestValidation(t *testing.T) {
	t.Parallel()

	type add struct{ field, msg string }
	tests := []struct {
		name    string
		adds    []add
		wantMsg string
	}{
		{"none", nil, ""},
		{"one", []add{{"name", "is required"}}, "name: is required"},
		{"whole input", []add{{"", "body is empty"}}, "body is empty"},
		{"two", []add{{"name", "is required"}, {"port", "out of range"}}, "name: is required (and 1 more problem)"},
		{"three", []add{{"a", "x"}, {"b", "y"}, {"c", "z"}}, "a: x (and 2 more problems)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var v apperr.Validation
			for _, a := range tt.adds {
				v.Add(a.field, "%s", a.msg)
			}
			if v.Len() != len(tt.adds) {
				t.Errorf("Len() = %d, want %d", v.Len(), len(tt.adds))
			}
			err := v.Err()
			if tt.wantMsg == "" {
				if err != nil {
					t.Fatalf("Err() = %v, want nil", err)
				}
				return
			}
			e, ok := errors.AsType[*apperr.Error](err)
			if !ok {
				t.Fatalf("Err() = %T, want *apperr.Error", err)
			}
			if e.Code != apperr.CodeInvalid || e.Message != tt.wantMsg {
				t.Errorf("Err() = %q %q, want validation_failed %q", e.Code, e.Message, tt.wantMsg)
			}
			if len(e.Fields) != len(tt.adds) {
				t.Fatalf("Fields = %v", e.Fields)
			}
			for i, a := range tt.adds {
				if e.Fields[i] != (apperr.FieldError{Field: a.field, Message: a.msg}) {
					t.Errorf("Fields[%d] = %v, want %v", i, e.Fields[i], a)
				}
			}
		})
	}
}

func TestValidationCap(t *testing.T) {
	t.Parallel()

	var v apperr.Validation
	total := apperr.MaxValidationFields + 5
	for range total {
		v.Add("f", "bad")
	}
	if v.Len() != total {
		t.Errorf("Len = %d, want %d", v.Len(), total)
	}
	var ae *apperr.Error
	if !errors.As(v.Err(), &ae) {
		t.Fatal("Err is not an *Error")
	}
	if len(ae.Fields) != apperr.MaxValidationFields+1 {
		t.Fatalf("len(Fields) = %d, want %d", len(ae.Fields), apperr.MaxValidationFields+1)
	}
	if last := ae.Fields[len(ae.Fields)-1]; last.Field != "" || last.Message != "5 more problems omitted" {
		t.Errorf("last entry = %+v", last)
	}
	if want := "f: bad (and 104 more problems)"; ae.Message != want {
		t.Errorf("Message = %q, want %q", ae.Message, want)
	}
}

func TestValidationCheck(t *testing.T) {
	t.Parallel()

	var v apperr.Validation
	if !v.Check(true, "name", "is required") {
		t.Error("Check(true) = false")
	}
	if v.Check(false, "port", "must be below %d", 65536) {
		t.Error("Check(false) = true")
	}
	err := v.Err()
	v.Add("late", "added after Err")
	e, _ := errors.AsType[*apperr.Error](err)
	want := []apperr.FieldError{{Field: "port", Message: "must be below 65536"}}
	if e == nil || !slices.Equal(e.Fields, want) {
		t.Errorf("Err().Fields = %v, want %v", e, want)
	}
}
