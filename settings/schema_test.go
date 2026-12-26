package settings_test

import (
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/settings"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

func openDB(t *testing.T) *sqlitedb.DB {
	t.Helper()
	return sqlitetest.Open(t, sqlitetest.Exempt("settings.install"))
}

func TestCustomTables(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	tables := settings.WithTables(settings.Tables{Sections: "app_sections", Secrets: "app_secrets"})
	wantErr(t, settings.Verify(t.Context(), db, tables), settings.ErrTableMissing)
	ddl, err := settings.SchemaFor(tables)
	must(t, err)
	if strings.Contains(ddl, "settings_") {
		t.Fatal(ddl)
	}
	must(t, settings.Install(t.Context(), db, tables))
	must(t, settings.Install(t.Context(), db, tables))
	must(t, settings.Verify(t.Context(), db, tables))

	s := settings.MustDefine("mail", mail{}, nil, tables, settings.Secrets(newKeyring(t).Sealer("settings"), "password"))
	_, err = put(t, db, s, mail{}, map[string]settings.SecretChange{"password": settings.Replace("p")}, 0)
	must(t, err)
	got, err := s.Secret(t.Context(), db.Read(), "password")
	must(t, err)
	if got.Reveal() != "p" {
		t.Fatal("wrong secret")
	}
}

func TestSchemaMismatch(t *testing.T) {
	t.Parallel()
	for name, ddl := range map[string]string{
		"columns":    "CREATE TABLE settings_secrets (id TEXT PRIMARY KEY)",
		"not strict": strings.ReplaceAll(settings.Schema, " STRICT", ""),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := openDB(t)
			_, err := db.Write().ExecContext(t.Context(), ddl)
			must(t, err)
			wantErr(t, settings.Install(t.Context(), db), settings.ErrSchemaMismatch)
			err = settings.Verify(t.Context(), db)
			if err == nil {
				t.Fatal("Verify passed")
			}
		})
	}
}

func TestSchemaOptions(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	wantErr(t, settings.Install(t.Context(), nil), settings.ErrInvalidOption)
	wantErr(t, settings.Verify(t.Context(), nil), settings.ErrInvalidOption)
	for _, tables := range []settings.Tables{
		{Sections: "a b"},
		{Secrets: "1x"},
		{Sections: "one", Secrets: "ONE"},
	} {
		o := settings.WithTables(tables)
		_, err := settings.SchemaFor(o)
		wantErr(t, err, settings.ErrInvalidOption)
		wantErr(t, settings.Install(t.Context(), db, o), settings.ErrInvalidOption)
		wantErr(t, settings.Verify(t.Context(), db, o), settings.ErrInvalidOption)
	}
}
