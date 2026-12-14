package humakit

import (
	"encoding/base64"
	"encoding/json"

	"github.com/aurimasniekis/go-x/apperr"
)

// Page limits used by [PageParams.Size].
const (
	// DefaultLimit is the page size when the request sets none.
	DefaultLimit = 50
	// MaxLimit is the largest page size a request may ask for.
	MaxLimit = 200
)

// PageParams are the cursor pagination query parameters: embed them in an
// operation's input struct.
type PageParams struct {
	Cursor string `query:"cursor" doc:"Opaque cursor from the next_cursor of a previous page"`
	Limit  int    `query:"limit" minimum:"1" maximum:"200" default:"50" doc:"Maximum number of items"`
}

// Size returns the page size: Limit, [DefaultLimit] when it is not positive
// and at most [MaxLimit].
func (p PageParams) Size() int {
	if p.Limit <= 0 {
		return DefaultLimit
	}
	return min(p.Limit, MaxLimit)
}

// After decodes Cursor with [DecodeCursor].
func (p PageParams) After() (key, id string, err error) { return DecodeCursor(p.Cursor) }

// Page is a page of items and the cursor of the next one. It is safe to
// share once built.
type Page[T any] struct {
	// Items are the items of this page; never null in JSON.
	Items []T `json:"items"`
	// NextCursor is the cursor to pass to get the next page; empty on the
	// last page.
	NextCursor string `json:"next_cursor,omitempty" doc:"Cursor of the next page; absent on the last page"`
}

// Paginate builds a [Page] from rows fetched with a limit of size+1. When more
// than size rows came back, the page keeps the first size and NextCursor
// encodes the position of the last kept one, from cursorOf. A size below 1
// is treated as [DefaultLimit].
func Paginate[T any](rows []T, size int, cursorOf func(T) (key, id string)) Page[T] {
	if size < 1 {
		size = DefaultLimit
	}
	page := Page[T]{Items: []T{}}
	if len(rows) > size {
		page.Items = append(page.Items, rows[:size]...)
		page.NextCursor = EncodeCursor(cursorOf(rows[size-1]))
		return page
	}
	page.Items = append(page.Items, rows...)
	return page
}

// cursor is the decoded position: the sort key and ID of the last item.
type cursor struct {
	K string `json:"k"`
	I string `json:"i"`
}

// EncodeCursor returns an opaque cursor positioned after the item with the
// given sort key and ID. The id must not be empty. Cursors are not
// authenticated: a client can make one up, so treat the decoded values as
// untrusted input.
func EncodeCursor(key, id string) string {
	b, _ := json.Marshal(cursor{K: key, I: id})
	return base64.RawURLEncoding.EncodeToString(b)
}

// DecodeCursor returns the sort key and ID in a cursor made by
// [EncodeCursor]; the empty cursor is the first page and returns empty
// values. A cursor that is malformed, was modified or has no ID returns an
// error matching [apperr.ErrInvalid].
func DecodeCursor(s string) (key, id string, err error) {
	if s == "" {
		return "", "", nil
	}
	b, derr := base64.RawURLEncoding.DecodeString(s)
	var c cursor
	if derr != nil || json.Unmarshal(b, &c) != nil || c.I == "" || EncodeCursor(c.K, c.I) != s {
		return "", "", apperr.New(apperr.CodeInvalid, "invalid cursor")
	}
	return c.K, c.I, nil
}
