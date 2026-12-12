package core

import "context"

// This file holds herdr-core's device network API (network.*,
// machine.access and machine.block). herdr-core lists it in its unreleased
// schema at version 0.1.23: it is not part of the released API and may
// change or go away. Every identifier here is Experimental.

// NetworkStatus is this core's device network membership.
//
// Experimental: herdr-core's network API is unreleased (0.1.23) and may
// change.
type NetworkStatus struct {
	// Joined reports whether this core is a member of a network.
	Joined bool `json:"joined"`
	// NetworkID names the network.
	NetworkID string `json:"network_id,omitempty"`
	// Mode, SyncState, SyncError and RelayState describe the membership's
	// state in the core's own words.
	Mode       string `json:"mode,omitempty"`
	SyncState  string `json:"sync_state,omitempty"`
	SyncError  string `json:"sync_error,omitempty"`
	RelayState string `json:"relay_state,omitempty"`
	// Admin reports whether this device is an admin.
	Admin bool `json:"admin,omitempty"`
	// OwnKey, OwnName and Fingerprint identify this device.
	OwnKey      string `json:"own_key,omitempty"`
	OwnName     string `json:"own_name,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
	// CloudURL is the control plane in use.
	CloudURL string `json:"cloud_url,omitempty"`
	// Equivocated reports conflicting network state.
	Equivocated bool `json:"equivocated,omitempty"`
	// Rev is the network document revision.
	Rev *uint64 `json:"rev,omitempty"`
	// TicketExp is when this device's ticket expires, in Unix seconds.
	TicketExp *int64 `json:"ticket_exp,omitempty"`
	// Relays lists relay URLs.
	Relays []string `json:"relays,omitempty"`
	// Members lists the network's devices.
	Members []NetworkMember `json:"members,omitempty"`
	// Blocked lists devices blocked on this core.
	Blocked []NetworkBlockedMember `json:"blocked,omitempty"`
	// Shadowed lists network members hidden by SSH machines of the same
	// core.
	Shadowed []NetworkShadowedMember `json:"shadowed,omitempty"`
}

// NetworkMember is one device of a network.
//
// Experimental: herdr-core's network API is unreleased (0.1.23) and may
// change.
type NetworkMember struct {
	Name        string `json:"name"`
	Key         string `json:"key"`
	Fingerprint string `json:"fingerprint"`
	CoreID      string `json:"core_id,omitempty"`
	Admin       bool   `json:"admin"`
	Blocked     bool   `json:"blocked"`
	IsSelf      bool   `json:"is_self"`
	Inbound     string `json:"inbound"`
	Outbound    string `json:"outbound"`
	ExpiresAt   *int64 `json:"expires_at,omitempty"`
}

// NetworkBlockedMember is a device blocked on this core.
//
// Experimental: herdr-core's network API is unreleased (0.1.23) and may
// change.
type NetworkBlockedMember struct {
	Key  string `json:"key"`
	Name string `json:"name,omitempty"`
}

// NetworkShadowedMember is a network member hidden by an SSH machine.
//
// Experimental: herdr-core's network API is unreleased (0.1.23) and may
// change.
type NetworkShadowedMember struct {
	Machine string `json:"machine"`
	Member  string `json:"member"`
}

// NetworkLeaveResult is the answer to LeaveNetwork.
//
// Experimental: herdr-core's network API is unreleased (0.1.23) and may
// change.
type NetworkLeaveResult struct {
	Left      bool   `json:"left"`
	NetworkID string `json:"network_id,omitempty"`
	OwnKey    string `json:"own_key,omitempty"`
	Note      string `json:"note,omitempty"`
}

// NetworkLoginStart is a pending hosted login: open URL and enter
// UserCode.
//
// Experimental: herdr-core's network API is unreleased (0.1.23) and may
// change.
type NetworkLoginStart struct {
	URL           string `json:"url"`
	UserCode      string `json:"user_code"`
	ExpiresInSecs int64  `json:"expires_in_secs"`
}

// NetworkLogin is a completed hosted login.
//
// Experimental: herdr-core's network API is unreleased (0.1.23) and may
// change.
type NetworkLogin struct {
	CloudURL  string `json:"cloud_url"`
	Name      string `json:"name"`
	NetworkID string `json:"network_id"`
}

// NetworkInviteRequest creates an invitation for another device.
//
// Experimental: herdr-core's network API is unreleased (0.1.23) and may
// change.
type NetworkInviteRequest struct {
	// Admin makes the invited device an admin; nil leaves the default.
	Admin *bool `json:"admin,omitempty"`
	// Hidden hides the device.
	Hidden bool `json:"hidden,omitempty"`
	// Inbound and Outbound set its access scopes.
	Inbound  string `json:"inbound,omitempty"`
	Outbound string `json:"outbound,omitempty"`
	// TTL is how long the device's membership lasts, such as "7d".
	TTL string `json:"ttl,omitempty"`
}

// NetworkInvite is a created invitation.
//
// Experimental: herdr-core's network API is unreleased (0.1.23) and may
// change.
type NetworkInvite struct {
	ID        string `json:"id"`
	Token     string `json:"token"`
	Admin     bool   `json:"admin"`
	ExpiresAt int64  `json:"expires_at"`
	QRSVG     string `json:"qr_svg,omitempty"`
	OSWarning string `json:"os_warning,omitempty"`
}

// PendingInvite is an active invitation.
//
// Experimental: herdr-core's network API is unreleased (0.1.23) and may
// change.
type PendingInvite struct {
	ID              string `json:"id"`
	Admin           bool   `json:"admin"`
	Inbound         string `json:"inbound"`
	Outbound        string `json:"outbound"`
	InviteExpiresAt int64  `json:"invite_expires_at"`
	ExpiresAtPolicy *int64 `json:"expires_at_policy,omitempty"`
	Joined          string `json:"joined,omitempty"`
}

// NetworkInviteCancelResult is the answer to CancelNetworkInvites.
//
// Experimental: herdr-core's network API is unreleased (0.1.23) and may
// change.
type NetworkInviteCancelResult struct {
	Canceled int    `json:"cancelled"` //nolint:misspell // the core spells its field this way
	Note     string `json:"note,omitempty"`
}

// RelayEndpoint is a self-hosted relay.
//
// Experimental: herdr-core's network API is unreleased (0.1.23) and may
// change.
type RelayEndpoint struct {
	URL      string `json:"url"`
	CASHA256 string `json:"ca_sha256,omitempty"`
	QADPort  *int   `json:"qad_port,omitempty"`
}

// NetworkRelaysResult is the answer to SetNetworkRelays.
//
// Experimental: herdr-core's network API is unreleased (0.1.23) and may
// change.
type NetworkRelaysResult struct {
	Relays []RelayEndpoint `json:"relays"`
	Rev    uint64          `json:"rev"`
}

// MachineAccessRequest updates a network device's access.
//
// Experimental: herdr-core's network API is unreleased (0.1.23) and may
// change.
type MachineAccessRequest struct {
	// Machine is the device's name or key prefix.
	Machine string `json:"machine"`
	// Inbound is who may connect to it: everyone, nobody, or names/keys.
	Inbound string `json:"inbound,omitempty"`
	// Outbound is who it may connect to: everyone, off, or names/keys.
	Outbound string `json:"outbound,omitempty"`
	// Admin promotes or demotes it; nil leaves it.
	Admin *bool `json:"admin,omitempty"`
	// Extend sets a new expiry from now, such as "2h".
	Extend string `json:"extend,omitempty"`
	// NoExpiry removes the expiry.
	NoExpiry bool `json:"no_expiry,omitempty"`
}

// NetworkAccessResult is a device's access after MachineAccess.
//
// Experimental: herdr-core's network API is unreleased (0.1.23) and may
// change.
type NetworkAccessResult struct {
	Name      string `json:"name"`
	Key       string `json:"key"`
	Admin     bool   `json:"admin"`
	Inbound   string `json:"inbound"`
	Outbound  string `json:"outbound"`
	ExpiresAt *int64 `json:"expires_at,omitempty"`
	Rev       uint64 `json:"rev"`
}

// NetworkBlockResult is a device's block state after BlockMachine.
//
// Experimental: herdr-core's network API is unreleased (0.1.23) and may
// change.
type NetworkBlockResult struct {
	Key     string `json:"key"`
	Blocked bool   `json:"blocked"`
}

type networkLoginStartParams struct {
	CloudURL string `json:"cloud_url,omitempty"`
	Name     string `json:"name,omitempty"`
}

type networkLoginCancelResult struct {
	Canceled bool `json:"cancelled"` //nolint:misspell // the core spells its field this way
}

type networkInviteListResult struct {
	Invites []PendingInvite `json:"invites"`
}

type networkInviteCancelParams struct {
	ID string `json:"id,omitempty"`
}

type networkRelaysParams struct {
	Relays     []RelayEndpoint `json:"relays"`
	ClaimToken string          `json:"claim_token,omitempty"`
}

type machineBlockParams struct {
	Machine string `json:"machine"`
	Off     bool   `json:"off,omitempty"`
}

// NetworkStatus returns this core's network membership, relays, sync
// state, members and local blocks (network.status). Errors: *Error with
// KindDenied or KindInternal; ErrUnsupported.
//
// Experimental: herdr-core's network API is unreleased (0.1.23) and may
// change.
func (c *Client) NetworkStatus(ctx context.Context) (*NetworkStatus, error) {
	var r NetworkStatus
	if err := c.do(ctx, "network.status", emptyParams{}, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// LeaveNetwork forgets this core's network credentials and disconnects
// its network peers; local terminals keep running (network.leave).
// Errors: *Error with KindDenied, KindUnavailable or KindInternal;
// ErrUnsupported.
//
// Experimental: herdr-core's network API is unreleased (0.1.23) and may
// change.
func (c *Client) LeaveNetwork(ctx context.Context) (*NetworkLeaveResult, error) {
	var r NetworkLeaveResult
	if err := c.do(ctx, "network.leave", emptyParams{}, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// StartNetworkLogin starts a hosted login and returns the browser URL and
// code (network.login.start). cloudURL and name may be empty for the
// defaults. Local connections only. Errors: *Error with KindDenied,
// KindInvalidParams, KindConfig, KindConflict, KindUnavailable or
// KindCancelled; ErrUnsupported.
//
// Experimental: herdr-core's network API is unreleased (0.1.23) and may
// change.
func (c *Client) StartNetworkLogin(ctx context.Context, cloudURL, name string) (*NetworkLoginStart, error) {
	var r NetworkLoginStart
	p := networkLoginStartParams{CloudURL: cloudURL, Name: name}
	if err := c.do(ctx, "network.login.start", p, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// WaitNetworkLogin waits for the pending hosted login's approval and
// enrolls this device (network.login.wait). Canceling ctx aborts the wait.
// Errors: *Error with KindDenied, KindNotFound, KindConflict,
// KindUnavailable, KindCancelled or KindInternal; ErrUnsupported.
//
// Experimental: herdr-core's network API is unreleased (0.1.23) and may
// change.
func (c *Client) WaitNetworkLogin(ctx context.Context) (*NetworkLogin, error) {
	var r NetworkLogin
	if err := c.do(ctx, "network.login.wait", emptyParams{}, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// CancelNetworkLogin cancels the pending hosted login and reports whether
// there was one (network.login.cancel). Errors: *Error with KindDenied;
// ErrUnsupported.
//
// Experimental: herdr-core's network API is unreleased (0.1.23) and may
// change.
func (c *Client) CancelNetworkLogin(ctx context.Context) (bool, error) {
	var r networkLoginCancelResult
	if err := c.do(ctx, "network.login.cancel", emptyParams{}, &r); err != nil {
		return false, err
	}
	return r.Canceled, nil
}

// CreateNetworkInvite creates a single-use, 10-minute invitation for
// another device (network.invite.create). Errors: *Error with KindDenied,
// KindInvalidParams, KindConflict, KindUnavailable or KindInternal;
// ErrUnsupported.
//
// Experimental: herdr-core's network API is unreleased (0.1.23) and may
// change.
func (c *Client) CreateNetworkInvite(ctx context.Context, req NetworkInviteRequest) (*NetworkInvite, error) {
	var r NetworkInvite
	if err := c.do(ctx, "network.invite.create", req, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// NetworkInvites lists the active invitations this admin core holds
// (network.invite.list). Errors: *Error with KindDenied or
// KindUnavailable; ErrUnsupported.
//
// Experimental: herdr-core's network API is unreleased (0.1.23) and may
// change.
func (c *Client) NetworkInvites(ctx context.Context) ([]PendingInvite, error) {
	var r networkInviteListResult
	if err := c.do(ctx, "network.invite.list", emptyParams{}, &r); err != nil {
		return nil, err
	}
	return r.Invites, nil
}

// CancelNetworkInvites cancels the pending invitation whose id starts
// with id, or all of them when id is empty (network.invite.cancel).
// Errors: *Error with KindDenied or KindUnavailable; ErrUnsupported.
//
// Experimental: herdr-core's network API is unreleased (0.1.23) and may
// change.
func (c *Client) CancelNetworkInvites(ctx context.Context, id string) (*NetworkInviteCancelResult, error) {
	var r NetworkInviteCancelResult
	if err := c.do(ctx, "network.invite.cancel", networkInviteCancelParams{ID: id}, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// SetNetworkRelays replaces the network's self-hosted relay list
// (network.relays). claimToken may be empty. Errors: *Error with
// KindDenied, KindInvalidParams, KindUnavailable or KindInternal;
// ErrUnsupported.
//
// Experimental: herdr-core's network API is unreleased (0.1.23) and may
// change.
func (c *Client) SetNetworkRelays(ctx context.Context, relays []RelayEndpoint, claimToken string) (*NetworkRelaysResult, error) {
	if relays == nil {
		relays = []RelayEndpoint{}
	}
	var r NetworkRelaysResult
	p := networkRelaysParams{Relays: relays, ClaimToken: claimToken}
	if err := c.do(ctx, "network.relays", p, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// MachineAccess updates a network device's scopes, admin role or expiry;
// admins only (machine.access). Errors: *Error with KindDenied,
// KindInvalidParams, KindUnavailable or KindInternal; ErrUnsupported.
//
// Experimental: herdr-core's network API is unreleased (0.1.23) and may
// change.
func (c *Client) MachineAccess(ctx context.Context, req MachineAccessRequest) (*NetworkAccessResult, error) {
	var r NetworkAccessResult
	if err := c.do(ctx, "machine.access", req, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// BlockMachine blocks a network device, given by name or key prefix, on
// this core (machine.block). With unblock false it blocks the device;
// with true it allows the device again under the network's access
// rules. Errors: *Error with KindDenied, KindInvalidParams,
// KindUnavailable or KindInternal; ErrUnsupported.
//
// Experimental: herdr-core's network API is unreleased (0.1.23) and may
// change.
func (c *Client) BlockMachine(ctx context.Context, machine string, unblock bool) (*NetworkBlockResult, error) {
	var r NetworkBlockResult
	if err := c.do(ctx, "machine.block", machineBlockParams{Machine: machine, Off: unblock}, &r); err != nil {
		return nil, err
	}
	return &r, nil
}
