package core

import (
	"context"
	"fmt"

	"github.com/aurimasniekis/go-x/hostexec"
)

// AddMachineRequest adds another machine to the core: the core dials it,
// checks that hc answers there, and keeps it under a name.
type AddMachineRequest struct {
	// Target is how ssh reaches it: an alias, "user@host",
	// "user@host:2222". Set Target or Via.
	Target string
	// Via reaches it with this command instead of ssh: a command line
	// given a shell line to run there as its last argument, which passes
	// bytes both ways untouched and asks nothing. Needs Name. MachineVia
	// builds one from a hostexec.Host.
	Via string
	// Name is what to call it here; default the target's host.
	Name string
	// Session is the hc session there; default its default.
	Session string
	// Temporary hides it from interactive pickers and sidebars (short-lived
	// sandboxes).
	Temporary bool
}

// MachineVia returns a request that adds the target of h under name,
// reached through h.Via: an SSH host or a container. herdr-core then
// starts hc there with "herdr-core connect", autostarting a core that
// inherits that environment.
//
// Errors: ErrInvalid when h is nil or name is empty; an error wrapping
// errors.ErrUnsupported when h is the local machine or a container whose
// engine runs on another Host.
func MachineVia(h *hostexec.Host, name string) (AddMachineRequest, error) {
	if h == nil || name == "" {
		return AddMachineRequest{}, fmt.Errorf("core: machine via: %w: need a host and a name", ErrInvalid)
	}
	via, err := h.Via()
	if err != nil {
		return AddMachineRequest{}, fmt.Errorf("core: machine via %s: %w", h, err)
	}
	return AddMachineRequest{Via: via, Name: name}, nil
}

// AddMachine adds another machine (machine.add) and returns it. The core
// dials it before answering.
//
// Errors: a *Error with KindInvalidParams, KindNameTaken,
// KindAlreadyAdded, KindUnreachable, KindHCMissing, KindIncompatible or
// KindDenied; ErrUnsupported.
func (c *Client) AddMachine(ctx context.Context, req AddMachineRequest) (*Machine, error) {
	var m Machine
	if err := c.do(ctx, "machine.add", machineAddParams(req), &m); err != nil {
		return nil, err
	}
	return &m, nil
}

// Machines returns the machines this core has added and the state of the
// line to each (machine.list).
//
// Errors: a *Error with KindDenied; ErrUnsupported.
func (c *Client) Machines(ctx context.Context) ([]MachineView, error) {
	var r machineListResult
	if err := c.do(ctx, "machine.list", emptyParams{}, &r); err != nil {
		return nil, err
	}
	if r.Machines == nil {
		r.Machines = []MachineView{}
	}
	return r.Machines, nil
}

// ConnectMachine dials a machine now instead of at its next retry (after
// "hc machine login" in a terminal) and reports its line
// (machine.connect).
//
// Errors: a *Error with KindMachineUnknown or KindDenied; ErrUnsupported.
func (c *Client) ConnectMachine(ctx context.Context, name string) (*MachineView, error) {
	var m MachineView
	if err := c.do(ctx, "machine.connect", machineParams{Machine: name}, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

// RenameMachine gives a machine a new name on this core; addresses with
// the old name stop working (machine.rename).
//
// Errors: a *Error with KindInvalidParams, KindNameTaken,
// KindMachineUnknown or KindDenied; ErrUnsupported.
func (c *Client) RenameMachine(ctx context.Context, name, newName string) (*Machine, error) {
	var m Machine
	if err := c.do(ctx, "machine.rename", machineRenameParams{Machine: name, NewName: newName}, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

// RemoveMachine forgets an SSH machine, or revokes a network device
// (admins only); its terminals keep running there (machine.rm). With
// sshOnly true, only the SSH entry named name is removed, even when a
// network device has the same name; with false, name may be an SSH
// machine or a network device.
//
// Experimental: sshOnly is in herdr-core's unreleased schema (0.1.23);
// older cores ignore it.
//
// Errors: a *Error with KindMachineUnknown, KindInvalidParams,
// KindDenied or KindUnavailable; ErrUnsupported.
func (c *Client) RemoveMachine(ctx context.Context, name string, sshOnly bool) error {
	return c.do(ctx, "machine.rm", machineRmParams{Machine: name, SSHOnly: sshOnly}, &removeResult{})
}
