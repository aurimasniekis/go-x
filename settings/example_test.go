package settings_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/aurimasniekis/go-x/keyring"
	"github.com/aurimasniekis/go-x/settings"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

type smtp struct {
	Host string `json:"host"`
	Port int    `json:"port"`
}

// exampleSealer stands in for the sealer of a keyring loaded from the
// application's key store. Never put a real key in source code.
func exampleSealer() settings.Sealer {
	kek, err := keyring.NewLocalWrapper(bytes.Repeat([]byte{0x5c}, keyring.KEKSize))
	if err != nil {
		panic(err)
	}
	kr, err := keyring.Load(context.Background(), keyring.NewMemoryStore(), kek, []keyring.Purpose{"settings"})
	if err != nil {
		panic(err)
	}
	return kr.Sealer("settings")
}

func exampleSection() *settings.Section[smtp] {
	return settings.MustDefine("smtp", smtp{Host: "localhost", Port: 25},
		func(v smtp) error {
			if v.Port < 1 || v.Port > 65535 {
				return errors.New("port must be between 1 and 65535")
			}
			return nil
		},
		settings.Secrets(exampleSealer(), "password"))
}

// exampleDB returns an installed database in a new temporary directory; the
// operating system cleans it up.
func exampleDB() *sqlitedb.DB {
	dir, err := os.MkdirTemp("", "settings-example-")
	if err != nil {
		panic(err)
	}
	db, err := sqlitedb.Open(context.Background(), filepath.Join(dir, "app.db"))
	if err != nil {
		panic(err)
	}
	if err := settings.Install(context.Background(), db); err != nil {
		panic(err)
	}
	return db
}

// Declare a section, save values and a secret in one transaction, and read
// them back.
func Example() {
	ctx := context.Background()
	db := exampleDB()
	defer func() { _ = db.Close() }()
	section := exampleSection()

	values, version, err := section.Get(ctx, db.Read())
	fmt.Println(values, version, err)

	values.Host = "mail.example.com"
	var res settings.Result
	err = db.Tx(ctx, "smtp.save", func(tx *sqlitedb.Tx) error {
		res, err = section.Put(ctx, tx, values,
			map[string]settings.SecretChange{"password": settings.Replace("s3cret")}, version)
		return err
	})
	fmt.Println(res.Version, res.Changed, err)

	values, version, err = section.Get(ctx, db.Read())
	fmt.Println(values, version, err)
	password, err := section.Secret(ctx, db.Read(), "password")
	fmt.Println(password, password.Reveal() == "s3cret", err)
	// Output:
	// {localhost 25} 0 <nil>
	// 1 [host password] <nil>
	// {mail.example.com 25} 1 <nil>
	// [REDACTED] true <nil>
}

// Define checks the section once, at start-up.
func ExampleDefine() {
	type login struct {
		User     string `json:"user"`
		Password string `json:"password"`
	}
	_, err := settings.Define("login", login{}, nil, settings.Secrets(exampleSealer(), "password"))
	fmt.Println(errors.Is(err, settings.ErrInvalidOption))
	// Output: true
}

// MustDefine suits package-level declarations.
func ExampleMustDefine() {
	type ui struct {
		Theme string `json:"theme"`
	}
	section := settings.MustDefine("ui", ui{Theme: "light"}, nil)
	fmt.Println(section != nil)
	// Output: true
}

// A version that is no longer current is refused, so a slow editor cannot
// overwrite a newer save.
func ExampleSection_Put() {
	ctx := context.Background()
	db := exampleDB()
	defer func() { _ = db.Close() }()
	section := exampleSection()

	save := func(port int, ifVersion settings.Version) error {
		return db.Tx(ctx, "smtp.save", func(tx *sqlitedb.Tx) error {
			_, err := section.Put(ctx, tx, smtp{Host: "localhost", Port: port}, nil, ifVersion)
			return err
		})
	}
	fmt.Println(save(587, 0))
	fmt.Println(errors.Is(save(465, 0), settings.ErrVersion))
	fmt.Println(errors.Is(save(0, 1), settings.ErrInvalid))
	// Output:
	// <nil>
	// true
	// true
}

// SecretsSet tells a form which secrets to show as stored, and lets an
// application require one.
func ExampleSection_SecretsSet() {
	ctx := context.Background()
	db := exampleDB()
	defer func() { _ = db.Close() }()

	set, err := exampleSection().SecretsSet(ctx, db.Read())
	fmt.Println(set, err)
	// Output: map[password:false] <nil>
}

// A secret that was never stored is not an empty string.
func ExampleSection_Secret() {
	ctx := context.Background()
	db := exampleDB()
	defer func() { _ = db.Close() }()

	_, err := exampleSection().Secret(ctx, db.Read(), "password")
	fmt.Println(errors.Is(err, settings.ErrSecretNotSet))
	// Output: true
}

// Get returns the defaults and version 0 until something is stored.
func ExampleSection_Get() {
	ctx := context.Background()
	db := exampleDB()
	defer func() { _ = db.Close() }()

	values, version, err := exampleSection().Get(ctx, db.Read())
	fmt.Println(values, version, err)
	// Output: {localhost 25} 0 <nil>
}

// Decode the secret changes of a request body.
func ExampleSecretChange() {
	var body map[string]settings.SecretChange
	err := json.Unmarshal([]byte(`{"password":"","token":{"clear":true},"key":"new"}`), &body)
	fmt.Println(err)
	out, _ := json.Marshal(body)
	fmt.Println(string(out))
	// Output:
	// <nil>
	// {"key":"[REDACTED]","password":null,"token":{"clear":true}}
}

// An empty value keeps the stored secret.
func ExampleReplace() {
	out, _ := json.Marshal([]settings.SecretChange{settings.Replace(""), settings.Replace("new")})
	fmt.Println(string(out))
	// Output: [null,"[REDACTED]"]
}

// Only Clear removes a stored secret.
func ExampleClear() {
	out, _ := json.Marshal(settings.Clear())
	fmt.Println(string(out))
	// Output: {"clear":true}
}

// Send the version as the ETag of a response.
func ExampleVersion_ETag() {
	fmt.Println(settings.Version(3).ETag())
	// Output: "3"
}

// Read the version back from the If-Match header of an update.
func ExampleParseETag() {
	v, err := settings.ParseETag(`"3"`)
	fmt.Println(v, err)
	_, err = settings.ParseETag("")
	fmt.Println(errors.Is(err, settings.ErrVersion))
	// Output:
	// 3 <nil>
	// true
}

// Install creates the tables; call it on every start.
func ExampleInstall() {
	ctx := context.Background()
	db := exampleDB()
	defer func() { _ = db.Close() }()

	fmt.Println(settings.Install(ctx, db))
	fmt.Println(settings.Verify(ctx, db))
	// Output:
	// <nil>
	// <nil>
}

// SchemaFor gives the SQL for other table names, for a migration.
func ExampleSchemaFor() {
	ddl, err := settings.SchemaFor(settings.WithTables(settings.Tables{Secrets: "app_secrets"}))
	fmt.Println(bytes.Contains([]byte(ddl), []byte("app_secrets")), err)
	// Output: true <nil>
}
