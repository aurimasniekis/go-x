package sqlusers

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Action says what a recorded write did. See [WithRecord].
type Action string

// The actions of [Recorded]. The comment of each names the methods that record
// it and the field of Recorded it fills besides Action.
const (
	// ActionAccountCreated: [Service.Create], [Service.CreateFirst] and
	// [Store.CreateFederated]. Account.
	ActionAccountCreated Action = "account.created"
	// ActionAccountUpdated: a [Service.Update] that neither disables nor
	// enables. Account.
	ActionAccountUpdated Action = "account.updated"
	// ActionAccountDisabled: a [Service.Update] that disables, whatever else
	// it changes. Account.
	ActionAccountDisabled Action = "account.disabled"
	// ActionAccountEnabled: a [Service.Update] that enables, whatever else it
	// changes. Account.
	ActionAccountEnabled Action = "account.enabled"
	// ActionAccountDeleted: [Service.Delete]. Account, as it was before.
	ActionAccountDeleted Action = "account.deleted"
	// ActionEmailVerified: [Store.MarkEmailVerified]. Account.
	ActionEmailVerified Action = "account.email_verified"
	// ActionPasswordChanged: [Store.ReplacePasswordHash], which is the user's
	// own password change in auth/webapi. Account.
	ActionPasswordChanged Action = "account.password_changed"
	// ActionPasswordRehashed: a [Store.ReplacePasswordHash] whose new Argon2id
	// hash has other parameters than the old one, which is how auth/webapi
	// upgrades a hash at sign-in. The password is the same. Account.
	ActionPasswordRehashed Action = "account.password_rehashed"
	// ActionTwoFactorStarted: [Store.BeginTOTP] stored a pending secret;
	// two-factor authentication is still off. Account.
	ActionTwoFactorStarted Action = "two_factor.started"
	// ActionTwoFactorEnabled: [Store.EnableTOTP]. Account.
	ActionTwoFactorEnabled Action = "two_factor.enabled"
	// ActionTwoFactorDisabled: [Store.DisableTOTP]. Account.
	ActionTwoFactorDisabled Action = "two_factor.disabled"
	// ActionTwoFactorReset: a [Service.ResetTwoFactor] on an account that had
	// a second factor. Account.
	ActionTwoFactorReset Action = "two_factor.reset"
	// ActionAccessEnded: a [Service.ResetTwoFactor] with [WithEndAccess] on an
	// account that had no second factor, so that only its access ended.
	// Account.
	ActionAccessEnded Action = "account.access_ended"
	// ActionSessionsEnded: a [Service.ResetTwoFactor] without [WithEndAccess]
	// on an account that had no second factor, so that only its sessions
	// ended. Account.
	ActionSessionsEnded Action = "account.sessions_ended"
	// ActionRecoveryCodesReplaced: [Store.ReplaceRecoveryCodes]. Account.
	ActionRecoveryCodesReplaced Action = "recovery_codes.replaced"
	// ActionRecoveryCodeUsed: [Store.UseRecoveryCode]. Account.
	ActionRecoveryCodeUsed Action = "recovery_codes.used"
	// ActionIdentityLinked: [Store.LinkIdentity]. Account and Identity.
	ActionIdentityLinked Action = "identity.linked"
	// ActionIdentityUnlinked: [Store.UnlinkIdentity]. Account and Identity.
	ActionIdentityUnlinked Action = "identity.unlinked"
	// ActionGroupCreated: [Service.CreateGroup]. Group.
	ActionGroupCreated Action = "group.created"
	// ActionGroupUpdated: [Service.UpdateGroup]. Group.
	ActionGroupUpdated Action = "group.updated"
	// ActionGroupMembersChanged: [Service.ChangeMembers]. Group, Added and
	// Removed.
	ActionGroupMembersChanged Action = "group.members_changed"
	// ActionGroupDeleted: [Service.DeleteGroup]. Group, as it was before, and
	// Removed, its members.
	ActionGroupDeleted Action = "group.deleted"
)

// Recorded is one write, as the function of [WithRecord] sees it. Exactly one
// of Account and Group is set. It holds no password, password hash, TOTP
// secret or recovery code, so it can be logged and marshaled; it does hold
// personal data, such as the e-mail address.
type Recorded struct {
	Action Action `json:"action"`
	// Account is the account after the write, or before it for
	// [ActionAccountDeleted]. It is nil for the group actions.
	Account *Account `json:"account,omitempty"`
	// Group is the group after the write, or before it for
	// [ActionGroupDeleted]. It is nil for the account actions.
	Group *Group `json:"group,omitempty"`
	// PasswordChanged is true when the write set a new password: an account
	// created with one, a [Change].Password or [ActionPasswordChanged].
	PasswordChanged bool `json:"password_changed"`
	// AccessEnded is true when the write ended all access of the account: its
	// sessions, its API tokens (with [WithTokens]) and what the [WithRevoke]
	// functions end. That is a disable, an enable, a delete, and a call with
	// [Change].EndAccess or [WithEndAccess]. It is false when only the
	// sessions ended.
	AccessEnded bool `json:"access_ended"`
	// RevokedTokens is how many API tokens the write revoked through
	// [WithTokens], as [TokenRevoker].RevokeOwnerTx reports it. It is 0
	// without that option, when there was nothing to revoke and for a write
	// that did not end access. A [*token.Manager] counts every token that was
	// not revoked before, expired ones included. Tokens that a [WithRevoke]
	// function ends are not counted.
	RevokedTokens int64 `json:"revoked_tokens"`
	// Identity is the SSO identity linked or unlinked, else nil. The identity
	// that [Store.CreateFederated] links to its new account is here too.
	Identity *IdentityRef `json:"identity,omitempty"`
	// Added and Removed are the IDs of the accounts that
	// [ActionGroupMembersChanged] added to and removed from the group, sorted.
	// Removed also lists the members of a deleted group. Memberships changed
	// through an account show in Account.Groups only.
	Added   []string `json:"added,omitempty"`
	Removed []string `json:"removed,omitempty"`
}

// IdentityRef names an SSO identity.
type IdentityRef struct {
	Issuer  string `json:"issuer"`
	Subject string `json:"subject"`
}

type recordFunc = func(ctx context.Context, tx *sqlitedb.Tx, c Recorded) error

// WithRecord calls f for every write that changes an account, a group, a
// membership, a role or an identity link, in the transaction of that write,
// so that an audit entry, a change feed or an outgoing event is saved if and
// only if the change is. It covers the writes of the [Store] and of every
// [Service] on it. [Install], [Verify] and [SchemaFor] ignore it. Several add
// up and run in the order given; by default there is none.
//
// f is called once per write, after the change, the rules of the [Service], the
// revocation of sessions and tokens and the functions of [WithRevoke]. Only the
// [webapi.ChangeRecord] of a write of the [Store] runs later. An error rolls all of that back and reaches the
// caller, wrapped. A call that changes nothing, or that is refused, does not
// call f. [Store.AdvanceTOTPStep], which only remembers the last one-time code
// used, never does.
//
// ctx is the context the caller gave the method, so f finds who made the
// change there, for example with webapi.PrincipalFrom, audit.ActorFrom or a
// value of the application's own. Not every write has a signed-in caller: an
// SSO sign-up and a rehash at sign-in are made by the person signing in, who
// is c.Account.
//
// Through tx f may read and write its own tables, and register
// [sqlitedb.Tx.AfterCommit] to act once the change is durable. It must not
// write this module's tables, and it must not call the [Store], the [Service]
// or anything else that opens a transaction on the same database: that waits
// for the transaction f is in. [Service.GetTx] with tx is the exception: it
// reads in that transaction. f can run more than once when the database is
// busy, so effects outside tx belong in AfterCommit.
func WithRecord(f func(ctx context.Context, tx *sqlitedb.Tx, c Recorded) error) Option {
	return func(c *config) {
		if f == nil {
			return
		}
		var all []recordFunc
		if c.records != nil {
			all = *c.records
		}
		all = append(all, f)
		c.records = &all
	}
}

// entry is what a write did, as its transaction function reports it. The zero
// entry means that nothing is recorded.
type entry struct {
	action Action
	// userID or groupID is loaded after the write.
	userID, groupID string
	// account and group are loaded before a delete.
	account  *Account
	group    *Group
	password bool
	// accessEnded is set by change.endAccess.
	accessEnded bool
	// revokedTokens is set by change.endAccess too.
	revokedTokens int64
	identity      *IdentityRef
	added         []string
	removed       []string
	// stored names the account that the write created, for
	// [webapi.ChangeRecord].
	stored webapi.Stored
}

// recording reports whether there is anyone to tell, to spare the reads.
func (s *Store) recording() bool { return s.cfg.records != nil }

// record calls the functions of [WithRecord] in the transaction of a write.
func (s *Store) record(ctx context.Context, tx *sqlitedb.Tx, q renamed, e entry) error {
	if e.action == "" || !s.recording() {
		return nil
	}
	for _, f := range *s.cfg.records {
		// Each function gets values of its own.
		c := Recorded{Action: e.action, PasswordChanged: e.password, AccessEnded: e.accessEnded, RevokedTokens: e.revokedTokens, Added: slices.Clone(e.added), Removed: slices.Clone(e.removed)}
		if e.identity != nil {
			c.Identity = new(*e.identity)
		}
		switch {
		case e.account != nil:
			c.Account = new(*e.account)
		case e.group != nil:
			c.Group = new(*e.group)
		case e.userID != "":
			a, err := account(ctx, q, e.userID)
			if err != nil {
				return err
			}
			c.Account = &a
		default:
			g, err := group(ctx, q, e.groupID)
			if err != nil {
				return err
			}
			c.Group = &g
		}
		if err := f(ctx, tx, c); err != nil {
			return fmt.Errorf("record: %w", err)
		}
	}
	return nil
}

// isRehash reports whether the two are Argon2id hashes with different
// parameters or lengths. The Store cannot know the password, but auth/webapi
// replaces a hash that has other parameters before it lets the user change the
// password, so its own changes keep them.
func isRehash(oldHash, newHash string) bool {
	params := func(h string) (string, bool) {
		p := strings.Split(h, "$")
		if len(p) != 6 || p[1] != "argon2id" {
			return "", false
		}
		return fmt.Sprint(p[2], p[3], len(p[4]), len(p[5])), true
	}
	was, ok1 := params(oldHash)
	is, ok2 := params(newHash)
	return ok1 && ok2 && was != is
}
