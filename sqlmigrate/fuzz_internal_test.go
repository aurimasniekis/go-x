package sqlmigrate

import (
	"errors"
	"strconv"
	"strings"
	"testing"
)

func TestUpSection(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, in, want string
	}{
		{"plain", "SELECT 1;\n", "SELECT 1;\n"},
		{"up only", "-- +goose Up\nSELECT 1;\n", "SELECT 1;\n"},
		{"up down", "-- comment\n\n-- +goose Up\nSELECT 1;\n-- +goose Down\nSELECT 2;\n", "SELECT 1;\n"},
		{"case and spacing", "  --   +goose   up\nSELECT 1;\n--  +goose DOWN\n", "SELECT 1;\n"},
		{
			"statement blocks kept", "-- +goose Up\n-- +goose StatementBegin\nSELECT 1;\n-- +goose StatementEnd\n",
			"-- +goose StatementBegin\nSELECT 1;\n-- +goose StatementEnd\n",
		},
		{"crlf", "-- +goose Up\r\nSELECT 1;\r\n-- +goose Down\r\nSELECT 2;\r\n", "SELECT 1;\r\n"},
		{"no trailing newline", "-- +goose Up\nSELECT 1;", "SELECT 1;"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, _, err := upSection(tt.in)
			if err != nil || got != tt.want {
				t.Fatalf("upSection(%q) = %q, %v; want %q", tt.in, got, err, tt.want)
			}
		})
	}
}

func FuzzParseName(f *testing.F) {
	for _, s := range []string{"0001_init.sql", "1_a.up.sql", "0_x.sql", "12345678901234567890_x.sql", "_x.sql", "1.sql", "-1_x.sql"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, file string) {
		v, name, err := parseName(file)
		if err != nil {
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("error %v does not wrap ErrInvalid", err)
			}
			return
		}
		if v <= 0 || name == "" {
			t.Fatalf("parseName(%q) = %d, %q", file, v, name)
		}
		num, _, _ := strings.Cut(file, "_")
		if n, err := strconv.ParseInt(num, 10, 64); err != nil || n != v {
			t.Fatalf("parseName(%q) version %d, prefix %q", file, v, num)
		}
	})
}

func FuzzUpSection(f *testing.F) {
	for _, s := range []string{
		"SELECT 1;",
		"-- +goose Up\nSELECT 1;\n-- +goose Down\nSELECT 2;\n",
		"-- +goose Up\r\n-- +goose StatementBegin\r\nx\r\n-- +goose StatementEnd\r\n",
		"-- +goose NO TRANSACTION\n",
		"--",
		"",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, text string) {
		body, _, err := upSection(text)
		if err != nil {
			return
		}
		if !strings.Contains(text, body) {
			t.Fatalf("body %q is not part of the input", body)
		}
		if strings.TrimSpace(stripComments(body)) == "" {
			t.Fatalf("accepted a body without SQL: %q", body)
		}
		for line := range strings.Lines(body) {
			if cmd, ok := gooseCommand(line); ok {
				switch strings.ToLower(cmd) {
				case "statementbegin", "statementend", "no transaction":
				default:
					t.Fatalf("body keeps annotation %q", line)
				}
			}
		}
	})
}
