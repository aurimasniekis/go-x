package config_test

import (
	"errors"
	"flag"
	"io"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/config"
)

func TestRegisterFlags(t *testing.T) {
	t.Parallel()
	fs := flag.NewFlagSet("app", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	values, err := config.RegisterFlags[testConfig](fs, "APP")
	if err != nil {
		t.Fatal(err)
	}
	if fs.Lookup("db.password") != nil || fs.Lookup("routes") != nil {
		t.Error("secret or YAML-only key has a flag")
	}
	f := fs.Lookup("http.addr")
	if f == nil || f.Usage != "Address to listen on. (default :8080) [$APP_HTTP_ADDR]" {
		t.Fatalf("http.addr flag = %+v", f)
	}
	if err := fs.Parse([]string{"-debug", "-http.addr", ":1", "-tags=a,b"}); err != nil {
		t.Fatal(err)
	}
	if values["debug"] != "true" || values["http.addr"] != ":1" || f.Value.String() != ":1" {
		t.Errorf("values = %v", values)
	}
	got, err := config.Load[testConfig](config.Options{Flags: values})
	if err != nil {
		t.Fatal(err)
	}
	if !got.Config.Debug || got.Config.HTTP.Addr != ":1" || len(got.Config.Tags) != 2 {
		t.Errorf("config = %+v", got.Config)
	}
	if err := fs.Parse([]string{"-db.pool", "many"}); err == nil || !strings.Contains(err.Error(), "invalid integer") {
		t.Errorf("Parse(bad value) = %v", err)
	}
}

func TestRegisterFlagsErrors(t *testing.T) {
	t.Parallel()
	fs := flag.NewFlagSet("app", flag.ContinueOnError)
	fs.String("debug", "", "taken")
	if _, err := config.RegisterFlags[testConfig](fs, ""); err == nil {
		t.Error("RegisterFlags with a clash: no error")
	}
	if fs.Lookup("name") != nil {
		t.Error("RegisterFlags defined flags despite the clash")
	}
	if _, err := config.RegisterFlags[int](fs, ""); !errors.Is(err, config.ErrSchema) {
		t.Errorf("RegisterFlags[int] = %v", err)
	}
	// The zero flag value prints nothing, as flag.PrintDefaults expects.
	var out strings.Builder
	fs2 := flag.NewFlagSet("app", flag.ContinueOnError)
	fs2.SetOutput(&out)
	if _, err := config.RegisterFlags[testConfig](fs2, ""); err != nil {
		t.Fatal(err)
	}
	fs2.PrintDefaults()
	if !strings.Contains(out.String(), "-http.addr value") {
		t.Errorf("PrintDefaults = %s", out.String())
	}
}
