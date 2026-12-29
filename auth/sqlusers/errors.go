package sqlusers

import (
	"errors"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Errors returned by this package; test with [errors.Is]. A [Service] wraps
// each in an [apperr.Error] whose code is named here, so the HTTP status
// follows. No error contains a password or an e-mail address.
var (
	// ErrInvalidOption means an unusable argument or option: a nil database,
	// a bad table name, a [Policy] that does not fit the [Store], a missing
	// required [ServiceOption], or a disabled account for
	// [Service.CreateFirst] (that one with apperr.CodeInvalid).
	ErrInvalidOption = errors.New("sqlusers: invalid option")
	// ErrNotFound means there is no such account or group, or none with an ID
	// named in the input (apperr.CodeNotFound).
	ErrNotFound = errors.New("sqlusers: not found")
	// ErrUsernameTaken means another account has the username
	// (apperr.CodeAlreadyExists).
	ErrUsernameTaken = errors.New("sqlusers: username is taken")
	// ErrGroupNameTaken means another group has the name
	// (apperr.CodeAlreadyExists).
	ErrGroupNameTaken = errors.New("sqlusers: group name is taken")
	// ErrInvalidUsername means a username that is not 2 to 64 characters of
	// a-z, 0-9, dot, dash and underscore (apperr.CodeInvalid).
	ErrInvalidUsername = errors.New("sqlusers: invalid username")
	// ErrInvalidGroupName means a group name that is empty, longer than 64
	// characters or holds a control or format character (apperr.CodeInvalid).
	ErrInvalidGroupName = errors.New("sqlusers: invalid group name")
	// ErrInvalidDisplayName means a display name longer than 200 characters
	// (apperr.CodeInvalid).
	ErrInvalidDisplayName = errors.New("sqlusers: invalid display name")
	// ErrInvalidDescription means a group description longer than 1000
	// characters (apperr.CodeInvalid).
	ErrInvalidDescription = errors.New("sqlusers: invalid group description")
	// ErrEmailChanged means [Store.MarkEmailVerified] was given an address the
	// account no longer has (apperr.CodeConflict).
	ErrEmailChanged = errors.New("sqlusers: the e-mail address has changed")
	// ErrInvalidEmail means an e-mail address that is not a bare address
	// (apperr.CodeInvalid).
	ErrInvalidEmail = errors.New("sqlusers: invalid e-mail address")
	// ErrUnknownRole means a role that is not in [Policy].Roles and that the
	// account or group does not already hold directly (apperr.CodeInvalid).
	ErrUnknownRole = errors.New("sqlusers: unknown role")
	// ErrPasswordRequired means an empty password where one is needed: in
	// [Service.CreateFirst], in [Change].Password, with [Change].EndAccess, or
	// as the new hash of [Store.ReplacePasswordHash] (apperr.CodeInvalid).
	ErrPasswordRequired = errors.New("sqlusers: a password is required")
	// ErrNotAdmin means the caller is not an enabled administrator or
	// manager (see [Policy].Managers), or is a manager and the change concerns
	// an administrator or would delete the last account (apperr.CodeForbidden).
	ErrNotAdmin = errors.New("sqlusers: caller is not an administrator")
	// ErrOwnRole means the change would alter the caller's own effective
	// roles (apperr.CodeForbidden).
	ErrOwnRole = errors.New("sqlusers: the change would alter your own roles")
	// ErrLastAdmin means the change would leave no usable administrator
	// (apperr.CodeConflict).
	ErrLastAdmin = errors.New("sqlusers: the last administrator cannot be removed")
	// ErrUsersExist means [Service.CreateFirst] was called when an account
	// already exists (apperr.CodeConflict).
	ErrUsersExist = errors.New("sqlusers: accounts already exist")
	// ErrVersion means the object changed since the version given was read
	// (apperr.CodePrecondition), or no version was given
	// (apperr.CodePreconditionRequired).
	ErrVersion = errors.New("sqlusers: version does not match")
	// ErrReload means the change was saved but the RBAC engine could not be
	// reloaded and still has the old grants (apperr.CodeInternal).
	ErrReload = errors.New("sqlusers: saved, but permissions were not reloaded")

	// ErrTableMissing means a table does not exist. It is
	// [sqlitedb.ErrTableMissing].
	ErrTableMissing = sqlitedb.ErrTableMissing
	// ErrSchemaMismatch means a table exists with other columns. It is
	// [sqlitedb.ErrSchemaMismatch].
	ErrSchemaMismatch = sqlitedb.ErrSchemaMismatch
)

// fail wraps a sentinel in an apperr code with a message for the client.
func fail(code apperr.Code, sentinel error, message string) error {
	return apperr.Wrap(code, sentinel, "%s", message)
}

func errNoAccount() error { return fail(apperr.CodeNotFound, ErrNotFound, "no such account") }

func errUsersExist() error { return fail(apperr.CodeConflict, ErrUsersExist, "accounts already exist") }

func errNoGroup() error { return fail(apperr.CodeNotFound, ErrNotFound, "no such group") }
