package session_test

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-x/auth/session"
)

// A password prompt before a sensitive action: the confirmation is
// recorded on the session, so the cookie and the CSRF token that other
// tabs hold keep working.
func ExampleManager_Reauthenticate() {
	ctx := context.Background()
	now, advance := fixedClock()
	m, err := session.NewManager(session.NewMemoryStore(), session.WithClock(now))
	if err != nil {
		fmt.Println(err)
		return
	}
	token, s, err := m.Create(ctx, session.CreateInput{UserID: "alice", Method: "password"})
	if err != nil {
		fmt.Println(err)
		return
	}
	csrf := m.CSRFToken(s)

	advance(10 * time.Minute)
	fmt.Println(errors.Is(m.RequireRecent(s, false), session.ErrReauthRequired))

	// The application checked the password again.
	s, err = m.Reauthenticate(ctx, token, session.ReauthInput{Reauthenticated: true})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("recent:", m.RequireRecent(s, false))
	fmt.Println("same CSRF token:", m.CSRFToken(s) == csrf)
	// Output:
	// true
	// recent: <nil>
	// same CSRF token: true
}

// An upload link stores the ID of the session that made it and stops
// working when that session ends.
func ExampleManager_ValidateID() {
	ctx := context.Background()
	m, err := session.NewManager(session.NewMemoryStore())
	if err != nil {
		fmt.Println(err)
		return
	}
	token, s, err := m.Create(ctx, session.CreateInput{UserID: "alice"})
	if err != nil {
		fmt.Println(err)
		return
	}
	linkSessionID := s.ID // saved with the link by the server

	owner, err := m.ValidateID(ctx, linkSessionID)
	fmt.Println(owner.UserID, err)

	if err := m.Revoke(ctx, token, session.ReasonLogout); err != nil {
		fmt.Println(err)
		return
	}
	_, err = m.ValidateID(ctx, linkSessionID)
	fmt.Println(err)
	// Output:
	// alice <nil>
	// session: unauthorized
}

// Keeping ended sessions for 30 days: they stay refused, and Purge
// deletes them afterwards.
func ExampleWithRetention() {
	ctx := context.Background()
	now, advance := fixedClock()
	m, err := session.NewManager(session.NewMemoryStore(), session.WithClock(now),
		session.WithRetention(30*24*time.Hour))
	if err != nil {
		fmt.Println(err)
		return
	}
	token, _, err := m.Create(ctx, session.CreateInput{UserID: "alice"})
	if err != nil {
		fmt.Println(err)
		return
	}
	if err := m.Revoke(ctx, token, session.ReasonLogout); err != nil {
		fmt.Println(err)
		return
	}
	for _, days := range []int{29, 1} {
		advance(time.Duration(days) * 24 * time.Hour)
		n, err := m.Purge(ctx)
		fmt.Println("deleted:", n, err)
	}
	// Output:
	// deleted: 0 <nil>
	// deleted: 1 <nil>
}
