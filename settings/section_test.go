package settings_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/keyring"
	"github.com/aurimasniekis/go-x/settings"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

func TestDefaultsAndRoundTrip(t *testing.T) {
	t.Parallel()
	db := newDB(t)
	s := mailSection(t, newKeyring(t))

	got, version, err := s.Get(t.Context(), db.Read())
	must(t, err)
	if version != 0 || !reflect.DeepEqual(got, mailDefaults()) {
		t.Fatalf("Get = %+v, %d", got, version)
	}
	got.Aliases["mutated"] = "x"
	got, _, err = s.Get(t.Context(), db.Read())
	must(t, err)
	if !reflect.DeepEqual(got, mailDefaults()) {
		t.Fatalf("defaults were shared: %+v", got)
	}

	// Zero values of omitempty fields override their defaults, and a removed
	// map entry stays removed.
	for i, want := range []mail{
		{Host: "a", Port: 1, Aliases: map[string]string{"web": "w"}},
		{},
	} {
		res, err := put(t, db, s, want, nil, settings.Version(i))
		must(t, err)
		if res.Version != settings.Version(i+1) {
			t.Fatalf("version = %d", res.Version)
		}
		got, version, err = s.Get(t.Context(), db.Read())
		must(t, err)
		if version != res.Version || !reflect.DeepEqual(got, want) {
			t.Fatalf("Get = %+v, %d, want %+v", got, version, want)
		}
	}
}

func TestNewFieldGetsDefault(t *testing.T) {
	t.Parallel()
	db := newDB(t)
	type v1 struct {
		Host  string `json:"host"`
		Gone  string `json:"gone"`
		Value int
	}
	type v2 struct {
		Host  string  `json:"host"`
		Limit int     `json:"limit"`
		Ptr   *string `json:"ptr"`
		Value int
	}
	old := settings.MustDefine("app", v1{}, nil)
	_, err := put(t, db, old, v1{Host: "h", Gone: "g", Value: 3}, nil, 0)
	must(t, err)
	def := "d"
	next := settings.MustDefine("app", v2{Limit: 10, Ptr: &def}, nil)
	got, version, err := next.Get(t.Context(), db.Read())
	must(t, err)
	if got.Host != "h" || got.Value != 3 || got.Limit != 10 || got.Ptr == nil || *got.Ptr != "d" || version != 1 {
		t.Fatalf("Get = %+v, %d", got, version)
	}
	// A nil pointer stays nil although the default is not.
	got.Ptr = nil
	res, err := put(t, db, next, got, nil, version)
	must(t, err)
	if !slices.Equal(res.Changed, []string{"ptr"}) {
		t.Fatalf("Changed = %v", res.Changed)
	}
	got, _, err = next.Get(t.Context(), db.Read())
	must(t, err)
	if got.Ptr != nil {
		t.Fatalf("Ptr = %v", *got.Ptr)
	}
}

type embedded struct {
	Name string `json:"name,omitempty"`
}

func TestEmbeddedFields(t *testing.T) {
	t.Parallel()
	type conf struct {
		embedded
		skipped string
		Skip    string `json:"-"`
		On      bool   `json:",omitzero"`
	}
	db := newDB(t)
	s := settings.MustDefine("e", conf{Name: "n", On: true}, nil)
	_, err := put(t, db, s, conf{skipped: "x", Skip: "y"}, nil, 0)
	must(t, err)
	got, _, err := s.Get(t.Context(), db.Read())
	must(t, err)
	if got != (conf{}) {
		t.Fatalf("Get = %+v", got)
	}
}

func TestSecrets(t *testing.T) {
	t.Parallel()
	db := newDB(t)
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	s := mailSection(t, newKeyring(t), settings.WithClock(func() time.Time { return now }))

	_, err := s.Secret(t.Context(), db.Read(), "password")
	wantErr(t, err, settings.ErrSecretNotSet)
	if apperr.CodeOf(err) != apperr.CodeNotFound {
		t.Fatal(apperr.CodeOf(err))
	}

	steps := []struct {
		name    string
		secrets map[string]settings.SecretChange
		changed []string
		want    string
	}{
		{"replace", map[string]settings.SecretChange{"password": settings.Replace("hunter2-secret")}, []string{"password"}, "hunter2-secret"},
		{"empty keeps", map[string]settings.SecretChange{"password": settings.Replace("")}, nil, "hunter2-secret"},
		{"zero keeps", map[string]settings.SecretChange{"password": {}}, nil, "hunter2-secret"},
		{"absent keeps", nil, nil, "hunter2-secret"},
		{"same value counts", map[string]settings.SecretChange{"password": settings.Replace("hunter2-secret")}, []string{"password"}, "hunter2-secret"},
		{"replaced", map[string]settings.SecretChange{"password": settings.Replace("next-secret")}, []string{"password"}, "next-secret"},
		{"clear", map[string]settings.SecretChange{"password": settings.Clear(), "token": settings.Clear()}, []string{"password"}, ""},
	}
	for i, step := range steps {
		res, err := put(t, db, s, mailDefaults(), step.secrets, settings.Version(i))
		must(t, err)
		if !slices.Equal(res.Changed, step.changed) || res.Version != settings.Version(i+1) {
			t.Fatalf("%s: result = %+v", step.name, res)
		}
		set, err := s.SecretsSet(t.Context(), db.Read())
		must(t, err)
		if !maps.Equal(set, map[string]bool{"password": step.want != "", "token": false}) {
			t.Fatalf("%s: SecretsSet = %v", step.name, set)
		}
		got, err := s.Secret(t.Context(), db.Read(), "password")
		if step.want == "" {
			wantErr(t, err, settings.ErrSecretNotSet)
			continue
		}
		must(t, err)
		if got.Reveal() != step.want {
			t.Fatalf("%s: wrong secret", step.name)
		}
	}

	var updated int64
	must(t, db.Read().QueryRowContext(t.Context(), "SELECT updated_at FROM settings_sections").Scan(&updated))
	if updated != now.UnixMilli() {
		t.Fatalf("updated_at = %d", updated)
	}
}

func TestSecretsNeverLeak(t *testing.T) {
	t.Parallel()
	const secret = "s3cr3t-value"
	db := newDB(t)
	s := mailSection(t, newKeyring(t))
	changes := map[string]settings.SecretChange{"password": settings.Replace(secret)}
	res, err := put(t, db, s, mailDefaults(), changes, 0)
	must(t, err)

	values, _, err := s.Get(t.Context(), db.Read())
	must(t, err)
	got, err := s.Secret(t.Context(), db.Read(), "password")
	must(t, err)
	_, staleErr := put(t, db, s, mailDefaults(), changes, 0)
	_, unknownErr := put(t, db, s, mailDefaults(), map[string]settings.SecretChange{secret: settings.Replace(secret)}, 1)
	_, nameErr := s.Secret(t.Context(), db.Read(), secret)

	var logs strings.Builder
	slog.New(slog.NewJSONHandler(&logs, nil)).Info("x", "change", changes["password"], "changes", changes, "secret", got, "result", res)
	var stored string
	must(t, db.Read().QueryRowContext(t.Context(), "SELECT value || (SELECT hex(sealed) FROM settings_secrets) FROM settings_sections").Scan(&stored))
	out := []string{logs.String(), stored, fmt.Sprintf("%v %+v %#v %s", changes, changes, changes, got)}
	for _, v := range []any{values, changes, got, res} {
		b, err := json.Marshal(v)
		must(t, err)
		out = append(out, string(b))
	}
	for _, e := range []error{staleErr, unknownErr, nameErr} {
		if e == nil {
			t.Fatal("want an error")
		}
		out = append(out, e.Error())
	}
	for _, o := range out {
		if strings.Contains(o, secret) {
			t.Errorf("secret leaked into %q", o)
		}
	}
	wantErr(t, unknownErr, settings.ErrUnknownSecret)
	wantErr(t, nameErr, settings.ErrUnknownSecret)
}

func TestLostUpdate(t *testing.T) {
	t.Parallel()
	db := newDB(t)
	s := mailSection(t, newKeyring(t))

	_, err := put(t, db, s, mailDefaults(), nil, 3)
	wantErr(t, err, settings.ErrVersion)
	_, err = put(t, db, s, mailDefaults(), nil, 0)
	must(t, err)
	for _, v := range []settings.Version{0, 2, -1} {
		_, err = put(t, db, s, mail{}, map[string]settings.SecretChange{"token": settings.Replace("t")}, v)
		wantErr(t, err, settings.ErrVersion)
		if apperr.CodeOf(err) != apperr.CodePrecondition {
			t.Fatal(apperr.CodeOf(err))
		}
	}
	got, version, err := s.Get(t.Context(), db.Read())
	must(t, err)
	if version != 1 || got.Host != "localhost" {
		t.Fatalf("Get = %+v, %d", got, version)
	}
}

func TestParallelFirstWrites(t *testing.T) {
	t.Parallel()
	db := newDB(t)
	s := mailSection(t, newKeyring(t))
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() {
			_, errs[i] = put(t, db, s, mail{Port: i}, nil, 0)
		})
	}
	wg.Wait()
	if (errs[0] == nil) == (errs[1] == nil) {
		t.Fatalf("errors = %v", errs)
	}
	wantErr(t, errors.Join(errs...), settings.ErrVersion)
}

// The insert and the update refuse a row that changed after it was read.
func TestWriteIsConditional(t *testing.T) {
	t.Parallel()
	db := newDB(t)
	s := mailSection(t, newKeyring(t))
	for _, c := range []struct {
		version settings.Version
		race    string
	}{
		{0, "INSERT INTO settings_sections VALUES ('mail', '{}', 1, 0)"},
		{1, "UPDATE settings_sections SET version = 9"},
	} {
		err := db.Tx(t.Context(), "test.race", func(tx *sqlitedb.Tx) error {
			_, err := s.Put(t.Context(), racingQ{Querier: tx, race: c.race}, mailDefaults(), nil, c.version)
			return err
		})
		wantErr(t, err, settings.ErrVersion)
		if c.version == 0 {
			_, err = put(t, db, s, mailDefaults(), nil, 0)
			must(t, err)
		}
	}
}

func TestSwappedRowsFailToOpen(t *testing.T) {
	t.Parallel()
	db := newDB(t)
	s := mailSection(t, newKeyring(t))
	_, err := put(t, db, s, mailDefaults(), map[string]settings.SecretChange{
		"password": settings.Replace("one"), "token": settings.Replace("two"),
	}, 0)
	must(t, err)
	_, err = db.Write().ExecContext(t.Context(), `UPDATE settings_secrets SET sealed =
		(SELECT sealed FROM settings_secrets AS o WHERE o.id <> settings_secrets.id)`)
	must(t, err)
	_, err = s.Secret(t.Context(), db.Read(), "password")
	wantErr(t, err, settings.ErrSecretUnreadable)
	wantErr(t, err, keyring.ErrDecrypt)
	if apperr.CodeOf(err) != apperr.CodeInternal {
		t.Fatal(apperr.CodeOf(err))
	}
}

// The layout the rotation guide gives to sqlkeystore.ResealColumns: the id
// column, the sealed column and keyring.AAD("settings", id).
func TestSecretsSurviveReseal(t *testing.T) {
	t.Parallel()
	db := newDB(t)
	kr := newKeyring(t)
	s := mailSection(t, kr)
	_, err := put(t, db, s, mailDefaults(), map[string]settings.SecretChange{"password": settings.Replace("p")}, 0)
	must(t, err)
	_, err = kr.Rotate(t.Context(), "settings")
	must(t, err)

	var id string
	var sealed []byte
	must(t, db.Read().QueryRowContext(t.Context(), "SELECT id, sealed FROM settings_secrets").Scan(&id, &sealed))
	if id != "mail/password" {
		t.Fatalf("id = %q", id)
	}
	sealed, err = kr.Reseal("settings", keyring.AAD("settings", id), sealed)
	must(t, err)
	_, err = db.Write().ExecContext(t.Context(), "UPDATE settings_secrets SET sealed = ? WHERE id = ?", sealed, id)
	must(t, err)
	got, err := s.Secret(t.Context(), db.Read(), "password")
	must(t, err)
	if got.Reveal() != "p" {
		t.Fatal("wrong secret")
	}
}

func TestValidate(t *testing.T) {
	t.Parallel()
	db := newDB(t)
	errPort := errors.New("port out of range")
	s := settings.MustDefine("mail", mail{}, func(m mail) error {
		switch {
		case m.Port < 0:
			return errPort
		case m.Host == "":
			return &apperr.Error{Code: apperr.CodeInvalid, Fields: []apperr.FieldError{{Field: "host", Message: "required"}}}
		}
		return nil
	})
	_, err := put(t, db, s, mail{Port: -1}, nil, 0)
	wantErr(t, err, settings.ErrInvalid)
	wantErr(t, err, errPort)
	_, err = put(t, db, s, mail{}, nil, 0)
	wantErr(t, err, settings.ErrInvalid)
	ae, ok := errors.AsType[*apperr.Error](err)
	if !ok || len(ae.Fields) != 1 || ae.Code != apperr.CodeInvalid {
		t.Fatalf("error = %#v", err)
	}
	_, version, err := s.Get(t.Context(), db.Read())
	must(t, err)
	if version != 0 {
		t.Fatal("refused values were stored")
	}
}

type level int

func (l level) MarshalText() ([]byte, error) { return []byte("fixed-text"), nil }

func TestUnencodableValues(t *testing.T) {
	t.Parallel()
	db := newDB(t)
	type conf struct {
		Ratio float64
		Level level
	}
	_, err := settings.Define("c", conf{}, nil)
	wantErr(t, err, settings.ErrInvalidOption) // Level does not decode

	type ratio struct{ Ratio float64 }
	s := settings.MustDefine("r", ratio{}, nil)
	_, err = put(t, db, s, ratio{Ratio: nan()}, nil, 0)
	wantErr(t, err, settings.ErrInvalid)
}

func TestStoredValueNoLongerDecodes(t *testing.T) {
	t.Parallel()
	db := newDB(t)
	s := mailSection(t, newKeyring(t))
	for i, stored := range []string{`{"port":"stored-text"}`, `{"aliases":{"a":1}}`} {
		_, err := db.Write().ExecContext(t.Context(), "INSERT OR REPLACE INTO settings_sections VALUES ('mail', ?, 4, 0)", stored)
		must(t, err)
		_, version, err := s.Get(t.Context(), db.Read())
		wantErr(t, err, settings.ErrInvalid)
		if version != 4 || strings.Contains(err.Error(), "stored-text") || apperr.CodeOf(err) != apperr.CodeInternal {
			t.Fatalf("case %d: %d, %v", i, version, err)
		}
		_, err = put(t, db, s, mailDefaults(), nil, version)
		must(t, err)
	}
	// A value that is not an object reads as the defaults.
	_, err := db.Write().ExecContext(t.Context(), "UPDATE settings_sections SET value = 'nonsense'")
	must(t, err)
	got, _, err := s.Get(t.Context(), db.Read())
	must(t, err)
	if !reflect.DeepEqual(got, mailDefaults()) {
		t.Fatalf("Get = %+v", got)
	}
}

func TestPutNeedsTransaction(t *testing.T) {
	t.Parallel()
	db := newDB(t)
	s := mailSection(t, newKeyring(t))
	_, err := s.Put(t.Context(), db.Write(), mailDefaults(), nil, 0)
	wantErr(t, err, settings.ErrInvalidOption)

	tx, err := db.Write().BeginTx(t.Context(), nil)
	must(t, err)
	_, err = s.Put(t.Context(), tx, mail{Host: "x"}, map[string]settings.SecretChange{"token": settings.Replace("t")}, 0)
	must(t, err)
	must(t, tx.Rollback())
	set, err := s.SecretsSet(t.Context(), db.Read())
	must(t, err)
	_, version, err := s.Get(t.Context(), db.Read())
	must(t, err)
	if version != 0 || set["token"] {
		t.Fatalf("rollback left %d, %v", version, set)
	}
}

func TestFailures(t *testing.T) {
	t.Parallel()
	db := newDB(t)
	kr := newKeyring(t)
	s := mailSection(t, kr)
	changes := map[string]settings.SecretChange{"password": settings.Replace("p"), "token": settings.Clear()}
	for _, match := range []string{"SELECT value", "INSERT INTO settings_sections", "INSERT INTO settings_secrets", "DELETE FROM"} {
		err := db.Tx(t.Context(), "test.fault", func(tx *sqlitedb.Tx) error {
			_, err := s.Put(t.Context(), faultQ{tx, match}, mailDefaults(), changes, 0)
			return err
		})
		if err == nil {
			t.Fatalf("%s: no error", match)
		}
	}
	_, _, err := s.Get(t.Context(), faultQ{db.Read(), "SELECT"})
	if err == nil {
		t.Fatal("Get: no error")
	}
	_, err = s.Secret(t.Context(), faultQ{db.Read(), "SELECT"}, "password")
	if err == nil {
		t.Fatal("Secret: no error")
	}
	_, err = s.SecretsSet(t.Context(), faultQ{db.Read(), "SELECT"})
	wantErr(t, err, errFault)

	bad := settings.MustDefine("mail", mail{}, nil, settings.Secrets(failingSealer{}, "password"))
	_, err = put(t, db, bad, mail{}, map[string]settings.SecretChange{"password": settings.Replace("p")}, 0)
	wantErr(t, err, errFault)
	_, version, err := bad.Get(t.Context(), db.Read())
	must(t, err)
	if version != 0 {
		t.Fatal("a failed seal wrote values")
	}

	plain := settings.MustDefine("plain", mail{}, nil)
	set, err := plain.SecretsSet(t.Context(), db.Read())
	must(t, err)
	if len(set) != 0 {
		t.Fatal(set)
	}
}

func TestSecretOnlySection(t *testing.T) {
	t.Parallel()
	db := newDB(t)
	s := settings.MustDefine("api", struct{}{}, nil, settings.Secrets(newKeyring(t).Sealer("settings"), "key"))
	res, err := put(t, db, s, struct{}{}, map[string]settings.SecretChange{"key": settings.Replace("k")}, 0)
	must(t, err)
	if !slices.Equal(res.Changed, []string{"key"}) || res.Version != 1 {
		t.Fatalf("result = %+v", res)
	}
}

type selfCoded struct{}

func (selfCoded) MarshalJSON() ([]byte, error) { return []byte("{}"), nil }

func TestDefineErrors(t *testing.T) {
	t.Parallel()
	sealer := newKeyring(t).Sealer("settings")
	secrets := settings.Secrets(sealer, "password")
	def := func(name string, opts ...settings.Option) error {
		_, err := settings.Define(name, mail{}, nil, opts...)
		return err
	}
	of := func(v any) error {
		var err error
		switch v := v.(type) {
		case string:
			_, err = settings.Define("s", v, nil)
		case *mail:
			_, err = settings.Define("s", v, nil)
		case selfCoded:
			_, err = settings.Define("s", v, nil)
		case time.Time:
			_, err = settings.Define("s", v, nil)
		}
		return err
	}
	type direct struct{ Password string }
	type nested struct {
		SMTP []struct {
			P string `json:"PassWord"`
		}
	}
	type Inner struct{ A string }
	type pointerEmbed struct{ *Inner }
	type badEmbed struct{ pointerEmbed }
	type inline struct {
		M map[string]string `json:",embed"`
	}
	type channel struct{ C chan int }
	type Password string
	type embeddedName struct{ Password }
	_, embeddedErr := settings.Define("s", embeddedName{}, nil, secrets)
	_, directErr := settings.Define("s", direct{}, nil, secrets)
	_, nestedErr := settings.Define("s", nested{}, nil, secrets)
	_, pointerErr := settings.Define("s", badEmbed{}, nil)
	_, inlineErr := settings.Define("s", inline{}, nil)
	_, channelErr := settings.Define("s", channel{}, nil)
	for name, err := range map[string]error{
		"empty name":      def(""),
		"slash in name":   def("a/b"),
		"nil sealer":      def("s", settings.Secrets(nil, "a")),
		"no secrets":      def("s", settings.Secrets(sealer)),
		"bad secret":      def("s", settings.Secrets(sealer, "a/b")),
		"repeated secret": def("s", settings.Secrets(sealer, "a", "A")),
		"two options":     def("s", settings.Secrets(sealer, "a"), settings.Secrets(sealer, "b")),
		"nil clock":       def("s", settings.WithClock(nil)),
		"bad table":       def("s", settings.WithTables(settings.Tables{Secrets: "a b"})),
		"string":          of(""),
		"pointer":         of(&mail{}),
		"marshaler":       of(selfCoded{}),
		"time":            of(time.Time{}),
		"direct field":    directErr,
		"embedded field":  embeddedErr,
		"nested field":    nestedErr,
		"pointer embed":   pointerErr,
		"inline":          inlineErr,
		"channel":         channelErr,
	} {
		if !errors.Is(err, settings.ErrInvalidOption) {
			t.Errorf("%s: error = %v", name, err)
		}
	}
	must(t, def("s", nil))
	defer func() {
		if recover() == nil {
			t.Error("MustDefine did not panic")
		}
	}()
	settings.MustDefine("", mail{}, nil)
}
