package logger_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"

	"github.com/aurimasniekis/go-x/logger"
	"github.com/aurimasniekis/go-x/redact"
)

// dropTime keeps example output stable by removing the timestamp.
func dropTime(groups []string, a slog.Attr) slog.Attr {
	if len(groups) == 0 && a.Key == slog.TimeKey {
		return slog.Attr{}
	}
	return a
}

// Build the process logger from flag or environment strings, then log with
// correlation attributes carried in the context.
func Example() {
	log, _, err := logger.New(os.Stdout, logger.Config{Level: "info", Format: "json"},
		logger.WithService("billing", "1.4.0"),
		logger.WithReplaceAttr(dropTime), // only to keep this output stable
	)
	if err != nil {
		panic(err)
	}
	ctx := logger.WithAttrs(context.Background(), slog.String("request_id", "req-42"))
	log.InfoContext(ctx, "charge created", "amount", 1200)
	// Output: {"level":"INFO","msg":"charge created","service":"billing","version":"1.4.0","amount":1200,"request_id":"req-42"}
}

// ParseLevel accepts "warning" as well as "warn" and reports unknown names.
func ExampleParseLevel() {
	l, _ := logger.ParseLevel("Warning")
	_, err := logger.ParseLevel("loud")
	fmt.Println(l)
	fmt.Println(err)
	// Output:
	// WARN
	// logger: invalid level: "loud"
}

// Context attributes stay at the top level even when the logger has opened a group.
func ExampleWithAttrs() {
	log, _, _ := logger.New(os.Stdout, logger.Config{Format: "text"}, logger.WithReplaceAttr(dropTime))
	ctx := logger.WithAttrs(context.Background(), slog.String("job", "nightly"))
	log.WithGroup("db").InfoContext(ctx, "query", "rows", 3)
	// Output: level=INFO msg=query job=nightly db.rows=3
}

// WithECS renames the built-in keys; WithReplaceAttr can still rewrite attributes first.
func ExampleWithECS() {
	mask := func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == "password" {
			return slog.String("password", "[redacted]")
		}
		return dropTime(nil, a)
	}
	log, _, _ := logger.New(os.Stdout, logger.Config{}, logger.WithECS(), logger.WithReplaceAttr(mask))
	log.Warn("login failed", "password", "hunter2")
	// Output: {"log.level":"warn","message":"login failed","password":"[redacted]"}
}

// WithRedactor hides secrets by key name and by value shape.
func ExampleWithRedactor() {
	log, _, _ := logger.New(os.Stdout, logger.Config{},
		logger.WithRedactor(&redact.Redactor{}), logger.WithReplaceAttr(dropTime))
	log.Info("login", "password", "hunter2", "user", "ann")
	// Output: {"level":"INFO","msg":"login","password":"[REDACTED]","user":"ann"}
}

// Err builds the standard error attribute.
func ExampleErr() {
	log, _, _ := logger.New(os.Stdout, logger.Config{}, logger.WithReplaceAttr(dropTime))
	log.Error("open failed", logger.Err(os.ErrNotExist))
	// Output: {"level":"ERROR","msg":"open failed","error":"file does not exist"}
}

// Discard gives code a non-nil logger that never writes.
func ExampleDiscard() {
	logger.Discard().Info("nobody sees this")
	// Output:
}

// ParseLevelLenient never fails: an unknown name becomes info.
func ExampleParseLevelLenient() {
	fmt.Println(logger.ParseLevelLenient("loud"), logger.ParseLevelLenient("debug"))
	// Output: INFO DEBUG
}

// WithErrorKey renames the attribute made by Err.
func ExampleWithErrorKey() {
	log, _, _ := logger.New(os.Stdout, logger.Config{}, logger.WithErrorKey("error.message"), logger.WithReplaceAttr(dropTime))
	log.Error("failed", logger.Err(errors.New("disk full")))
	// Output: {"level":"ERROR","msg":"failed","error.message":"disk full"}
}

// WithMaxCorrelationLen caps context values without splitting a character.
func ExampleWithMaxCorrelationLen() {
	log, _, _ := logger.New(os.Stdout, logger.Config{}, logger.WithMaxCorrelationLen(4), logger.WithReplaceAttr(dropTime))
	ctx := logger.WithAttrs(context.Background(), slog.String("request_id", "abéé"))
	log.InfoContext(ctx, "hi")
	// Output: {"level":"INFO","msg":"hi","request_id":"abé"}
}

// WithLenientLevel lets New accept an unknown level and use info.
func ExampleWithLenientLevel() {
	_, lv, err := logger.New(nil, logger.Config{Level: "loud"}, logger.WithLenientLevel())
	fmt.Println(lv.Level(), err)
	// Output: INFO <nil>
}
