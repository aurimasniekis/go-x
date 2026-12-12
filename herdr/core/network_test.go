package core_test

import (
	"context"
	"errors"
	"testing"

	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/herdr/core/internal/fakecore"
)

func TestNetworkMethods(t *testing.T) {
	t.Parallel()
	runGolden(t, []golden{
		{
			name: "status", method: "network.status",
			call:   func(ctx context.Context, c *core.Client) (any, error) { return c.NetworkStatus(ctx) },
			params: `{}`,
			result: `{"joined":true,"network_id":"n","members":[{"name":"a","key":"k","fingerprint":"f","admin":true,"blocked":false,"is_self":true,"inbound":"everyone","outbound":"everyone"}]}`,
			check: func(t *testing.T, got any) {
				t.Helper()
				if s := as[*core.NetworkStatus](t, got); !s.Joined || len(s.Members) != 1 || !s.Members[0].IsSelf {
					t.Fatalf("%+v", s)
				}
			},
		},
		{
			name: "leave", method: "network.leave",
			call:   func(ctx context.Context, c *core.Client) (any, error) { return c.LeaveNetwork(ctx) },
			params: `{}`,
			result: `{"left":true}`,
		},
		{
			name: "login start", method: "network.login.start",
			call: func(ctx context.Context, c *core.Client) (any, error) {
				return c.StartNetworkLogin(ctx, "https://cloud.example", "laptop")
			},
			params: `{"cloud_url":"https://cloud.example","name":"laptop"}`,
			result: `{"url":"https://cloud.example/x","user_code":"ABCD","expires_in_secs":600}`,
			check: func(t *testing.T, got any) {
				t.Helper()
				if r := as[*core.NetworkLoginStart](t, got); r.UserCode != "ABCD" {
					t.Fatalf("%+v", r)
				}
			},
		},
		{
			name: "login wait", method: "network.login.wait",
			call:   func(ctx context.Context, c *core.Client) (any, error) { return c.WaitNetworkLogin(ctx) },
			params: `{}`,
			result: `{"cloud_url":"u","name":"n","network_id":"i"}`,
		},
		{
			name: "login cancel", method: "network.login.cancel",
			call:   func(ctx context.Context, c *core.Client) (any, error) { return c.CancelNetworkLogin(ctx) },
			params: `{}`,
			result: `{"cancelled":true}`, //nolint:misspell // the core spells its field this way
			check: func(t *testing.T, got any) {
				t.Helper()
				if !as[bool](t, got) {
					t.Fatal("not canceled")
				}
			},
		},
		{
			name: "invite create", method: "network.invite.create",
			call: func(ctx context.Context, c *core.Client) (any, error) {
				return c.CreateNetworkInvite(ctx, core.NetworkInviteRequest{Admin: new(false), Inbound: "nobody", TTL: "7d"})
			},
			params: `{"admin":false,"inbound":"nobody","ttl":"7d"}`,
			result: `{"id":"i","token":"t","admin":false,"expires_at":5}`,
		},
		{
			name: "invite list", method: "network.invite.list",
			call:   func(ctx context.Context, c *core.Client) (any, error) { return c.NetworkInvites(ctx) },
			params: `{}`,
			result: `{"invites":[{"id":"i","admin":false,"inbound":"x","outbound":"y","invite_expires_at":5}]}`,
			check: func(t *testing.T, got any) {
				t.Helper()
				if r := as[[]core.PendingInvite](t, got); len(r) != 1 || r[0].ID != "i" {
					t.Fatalf("%+v", r)
				}
			},
		},
		{
			name: "invite cancel", method: "network.invite.cancel",
			call:   func(ctx context.Context, c *core.Client) (any, error) { return c.CancelNetworkInvites(ctx, "ab") },
			params: `{"id":"ab"}`,
			result: `{"cancelled":2}`, //nolint:misspell // the core spells its field this way
			check: func(t *testing.T, got any) {
				t.Helper()
				if r := as[*core.NetworkInviteCancelResult](t, got); r.Canceled != 2 {
					t.Fatalf("%+v", r)
				}
			},
		},
		{
			name: "relays", method: "network.relays",
			call: func(ctx context.Context, c *core.Client) (any, error) {
				return c.SetNetworkRelays(ctx, nil, "")
			},
			params: `{"relays":[]}`,
			result: `{"relays":[],"rev":3}`,
		},
		{
			name: "access", method: "machine.access",
			call: func(ctx context.Context, c *core.Client) (any, error) {
				return c.MachineAccess(ctx, core.MachineAccessRequest{Machine: "a", Outbound: "off", NoExpiry: true})
			},
			params: `{"machine":"a","outbound":"off","no_expiry":true}`,
			result: `{"name":"a","key":"k","admin":false,"inbound":"x","outbound":"off","rev":4}`,
		},
		{
			name: "block", method: "machine.block",
			call:   func(ctx context.Context, c *core.Client) (any, error) { return c.BlockMachine(ctx, "a", true) },
			params: `{"machine":"a","off":true}`,
			result: `{"key":"k","blocked":false}`,
		},
	})
}

func TestNetworkErrors(t *testing.T) {
	t.Parallel()
	c, _ := newClient(t, fakecore.Hello{}, func(f *fakecore.Core, r fakecore.Request) bool {
		_ = f.ReplyError(r, fakecore.RPCError{Kind: "denied", Message: "no"})
		return true
	})
	calls := []func() error{
		func() error { _, err := c.NetworkStatus(t.Context()); return err },
		func() error { _, err := c.LeaveNetwork(t.Context()); return err },
		func() error { _, err := c.StartNetworkLogin(t.Context(), "", ""); return err },
		func() error { _, err := c.WaitNetworkLogin(t.Context()); return err },
		func() error { _, err := c.CancelNetworkLogin(t.Context()); return err },
		func() error { _, err := c.CreateNetworkInvite(t.Context(), core.NetworkInviteRequest{}); return err },
		func() error { _, err := c.NetworkInvites(t.Context()); return err },
		func() error { _, err := c.CancelNetworkInvites(t.Context(), ""); return err },
		func() error { _, err := c.SetNetworkRelays(t.Context(), nil, ""); return err },
		func() error { _, err := c.MachineAccess(t.Context(), core.MachineAccessRequest{}); return err },
		func() error { _, err := c.BlockMachine(t.Context(), "a", false); return err },
	}
	for i, call := range calls {
		if err := call(); core.KindOf(err) != core.KindDenied {
			t.Errorf("call %d: %v", i, err)
		}
	}
	old, _ := newClient(t, fakecore.Hello{Methods: []string{"hello"}}, nil)
	if _, err := old.NetworkStatus(t.Context()); !errors.Is(err, core.ErrUnsupported) {
		t.Errorf("unsupported: %v", err)
	}
}
