package auditchain_test

import (
	"bytes"
	"errors"
	"testing"

	"github.com/aurimasniekis/go-x/auditchain"
	"github.com/aurimasniekis/go-x/keyring"
)

func TestSealedDetails(t *testing.T) {
	t.Parallel()
	sealer := newKeyring(t)
	s, db := fill(t, 3, auditchain.WithSealer(sealer))

	// The database holds no plaintext of the details.
	var plain, sealed []byte
	if err := db.Read().QueryRowContext(t.Context(), "SELECT details, sealed FROM auditchain_events WHERE seq = 2").Scan(&plain, &sealed); err != nil {
		t.Fatal(err)
	}
	if string(plain) != "{}" || len(sealed) == 0 || bytes.Contains(sealed, []byte("hunter2")) {
		t.Fatalf("stored details = %q, sealed %x", plain, sealed)
	}

	// With the key the details come back; verify needs no key.
	recs, err := s.Query(t.Context(), auditchain.Filter{})
	if err != nil || len(recs) != 3 || recs[1].Event.Details["secret"] != "hunter2" || !recs[1].Sealed {
		t.Fatalf("Query = %+v, %v", recs, err)
	}
	other, err := auditchain.New(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}

	// Without the key the details are unreadable but the rest is listed.
	recs, err = other.Query(t.Context(), auditchain.Filter{})
	if err != nil || len(recs) != 3 || recs[1].Event.Details != nil || !recs[1].Sealed || recs[1].Event.Action != "thing.change" {
		t.Fatalf("Query without sealer = %+v, %v", recs, err)
	}
	if res := verify(t, other); !res.OK {
		t.Fatalf("Verify without key = %+v", res)
	}

	// A different key cannot open them.
	wrong, err := auditchain.New(t.Context(), db, auditchain.WithSealer(newKeyring(t)))
	if err != nil {
		t.Fatal(err)
	}
	recs, err = wrong.Query(t.Context(), auditchain.Filter{})
	if err != nil || len(recs) == 0 {
		t.Fatalf("Query with wrong key = %d records, %v; want the records with errors", len(recs), err)
	}
	for _, r := range recs {
		if !errors.Is(r.Err, keyring.ErrUnknownVersion) && !errors.Is(r.Err, keyring.ErrDecrypt) {
			t.Fatalf("record %d Err = %v, want a keyring error", r.Seq, r.Err)
		}
	}
}

func TestSealedDetailsAreBoundToTheEvent(t *testing.T) {
	t.Parallel()
	s, db := fill(t, 2, auditchain.WithSealer(newKeyring(t)))
	// Copy the sealed details of event 1 onto event 2 (and fix nothing else).
	exec(t, db, "UPDATE auditchain_events SET sealed = (SELECT sealed FROM auditchain_events WHERE seq = 1) WHERE seq = 2")
	if res := verify(t, s); res.OK || res.BrokenAt != 2 {
		t.Fatalf("Verify = %+v, want a break at 2", res)
	}
	recs, err := s.Query(t.Context(), auditchain.Filter{})
	if err != nil || len(recs) != 2 || recs[0].Err != nil || !errors.Is(recs[1].Err, keyring.ErrDecrypt) {
		t.Fatalf("Query = %+v, %v; want only event 2 to fail with ErrDecrypt", recs, err)
	}
}

func TestPlainDetailsWithoutSealer(t *testing.T) {
	t.Parallel()
	s, db := fill(t, 1)
	var plain string
	if err := db.Read().QueryRowContext(t.Context(), "SELECT details FROM auditchain_events").Scan(&plain); err != nil || plain != `{"n":0,"secret":"hunter2"}` {
		t.Fatalf("details = %q, %v", plain, err)
	}
	recs, err := s.Query(t.Context(), auditchain.Filter{})
	if err != nil || recs[0].Sealed || recs[0].Event.Details["secret"] != "hunter2" {
		t.Fatalf("Query = %+v, %v", recs, err)
	}
}
