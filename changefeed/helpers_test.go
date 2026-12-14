package changefeed_test

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	_ "modernc.org/sqlite" // the SQLite driver sqlitedb opens

	"github.com/aurimasniekis/go-x/changefeed"
	"github.com/aurimasniekis/go-x/pubsub"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

// env is a database with the schema installed, a bus and a recorder.
type env struct {
	db  *sqlitedb.DB
	bus *pubsub.Bus[changefeed.Change]
	rec *changefeed.Recorder
}

func newEnv(t *testing.T, opts ...changefeed.RecorderOption) *env {
	t.Helper()
	db := sqlitetest.Open(t)
	if err := changefeed.Install(t.Context(), db.Write()); err != nil {
		t.Fatal(err)
	}
	bus := pubsub.New[changefeed.Change]()
	return &env{db: db, bus: bus, rec: changefeed.NewRecorder(bus, opts...)}
}

// record commits one change per entry in a single transaction.
func (e *env) record(t *testing.T, changes ...changefeed.Change) {
	t.Helper()
	err := e.db.Tx(t.Context(), "record", func(tx *sqlitedb.Tx) error {
		for _, c := range changes {
			if _, err := e.rec.Record(t.Context(), tx, c); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// openBare opens a database without the schema.
func openBare(tb testing.TB) *sqlitedb.DB {
	tb.Helper()
	return sqlitetest.Open(tb)
}

func ch(id string) changefeed.Change {
	return changefeed.Change{Type: "doc", ID: id, Action: changefeed.Created}
}

// frame is one parsed SSE frame.
type frame struct {
	Event, ID, Data, Comment string
}

type stream struct {
	t    *testing.T
	sc   *bufio.Scanner
	resp *http.Response
}

// connect opens a stream to a server running h. The stream is closed when
// the test ends.
func connect(t *testing.T, h http.Handler, query string, header map[string]string) *stream {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/?"+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return &stream{t: t, sc: bufio.NewScanner(resp.Body), resp: resp}
}

// next reads the next frame, failing the test when the stream ends.
func (s *stream) next() frame {
	s.t.Helper()
	var f frame
	seen := false
	for s.sc.Scan() {
		line := s.sc.Text()
		if line == "" {
			if seen {
				return f
			}
			continue
		}
		seen = true
		switch k, v, _ := strings.Cut(line, ": "); k {
		case "event":
			f.Event = v
		case "id":
			f.ID = v
		case "data":
			f.Data = v
		case "":
			f.Comment = v
		}
	}
	s.t.Fatalf("stream ended: %v", s.sc.Err())
	return f
}

// nextEvent skips comment-only frames.
func (s *stream) nextEvent() frame {
	s.t.Helper()
	for {
		if f := s.next(); f.Event != "" {
			return f
		}
	}
}
