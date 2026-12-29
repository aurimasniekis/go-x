package sqlusers

import (
	"context"
	"errors"
	"fmt"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Op names a write of a [Service]. See [Write].
type Op string

// The operations of [Write], one for each method of [Service] that writes.
const (
	OpCreate         Op = "create"           // [Service.Create]
	OpCreateFirst    Op = "create_first"     // [Service.CreateFirst]
	OpUpdate         Op = "update"           // [Service.Update]
	OpDelete         Op = "delete"           // [Service.Delete]
	OpResetTwoFactor Op = "reset_two_factor" // [Service.ResetTwoFactor]
	OpCreateGroup    Op = "create_group"     // [Service.CreateGroup]
	OpUpdateGroup    Op = "update_group"     // [Service.UpdateGroup]
	OpChangeMembers  Op = "change_members"   // [Service.ChangeMembers]
	OpDeleteGroup    Op = "delete_group"     // [Service.DeleteGroup]
)

// Write is the write that a function of [WithConfirm] decides about. It is a
// plain value.
type Write struct {
	Op Op
	// TargetID is the ID of the account or, for the group operations, the
	// group, as given to the method: it may not exist. Empty for the
	// operations that create.
	TargetID string
	// ProfileOnly is true for a [Service.Update] that sets only DisplayName
	// or Email. The Service leaves those to the route guard and does not
	// check that the caller is an administrator or manager.
	ProfileOnly bool
	// HasCaller is false for a system call. CallerID is what [WithCaller]
	// returned; it can be empty for a caller who is no administrator.
	HasCaller bool
	CallerID  string
}

// WithConfirm calls f first in the transaction of every write of the
// [Service], [Service.CreateFirst] and system calls included, before anything
// is read or changed in it, and also when the write will change nothing. An
// error stops the write, rolls back and reaches the caller, wrapped; give it
// an apperr code, or an API answers 500. Several add up and run in the order
// given.
//
// The session or API token of a request that auth/webapi authenticated is
// confirmed before f without this option (see [webapi.CallerCheck]). Use it
// for other callers, such as auth/oauth access tokens, and for rules of the
// application. f can only refuse: the rules of the Service apply after it.
//
// f must read through tx. It must not write this module's tables, and it must
// not call the [Store], the [Service] or anything else that opens a
// transaction on the same database: that waits for the transaction f is in.
// [Service.GetTx] with tx is the exception: it reads in that transaction. f
// can run more than once when the database is busy. By default there is none.
func WithConfirm(f func(ctx context.Context, tx *sqlitedb.Tx, w Write) error) ServiceOption {
	return func(s *Service) {
		if f != nil {
			s.confirms = append(s.confirms, f)
		}
	}
}

// confirm comes first in the transaction of every write: the session or token
// of the request, then the functions of [WithConfirm].
func (c *change) confirm(w Write) error {
	if check, ok := webapi.CallerCheckFrom(c.ctx); ok {
		err := check(c.ctx, c.tx)
		if errors.Is(err, webapi.ErrSessionEnded) {
			return apperr.Wrap(apperr.CodeUnauthenticated, err, "your session or token has ended")
		}
		if err != nil {
			return fmt.Errorf("check caller: %w", err)
		}
	}
	for _, f := range c.s.confirms {
		if err := f(c.ctx, c.tx, w); err != nil {
			return fmt.Errorf("confirm: %w", err)
		}
	}
	return nil
}
