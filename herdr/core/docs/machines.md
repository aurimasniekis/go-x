---
title: Other machines
weight: 50
summary: "Let one core run terminals on SSH hosts and containers, choose between that and dialing each core, and use the experimental device network methods."
---

There are two ways to work with terminals on another machine:

- **Dial that machine's core** with `DialCommand` over a
  `hostexec.Host` (see [connecting](connecting.md)). Your program holds
  one connection per machine, and each core knows only its own
  terminals.
- **Add the machine to a core** with `AddMachine`. The core keeps the
  line to it, and its terminals appear in that core's `List` as
  `machine/t7`. Every method that takes `On` (`Run`, `Exec`, the file
  and document methods, `List`) reaches it through the one Client, and
  terminal methods accept the `machine/t7` addresses.

Adding is better when people or agents use the same core (they see
every machine in one place) or when you work with many machines. Dialing directly is better for a short,
self-contained job against one host, and it is the only option when
there is no core on your side.

## Adding a machine

An SSH target is given as ssh would take it:

```go
m, err := c.AddMachine(ctx, core.AddMachineRequest{
    Target: "deploy@build.example.com", // or an alias, or user@host:2222
    Name:   "build-1",                  // default: the target's host
})
if err != nil {
    return err
}
fmt.Println(m.Name, m.Host, m.Version)
```

The core dials the machine before answering and checks that hc answers
there. Errors are `*core.Error` values: `KindUnreachable` (no line),
`KindHCMissing` (herdr-core is not installed there),
`KindIncompatible`, `KindNameTaken` or `KindAlreadyAdded`. `Session`
picks the hc session on the far side; `Temporary` hides short-lived
machines such as sandboxes from interactive pickers and sidebars.

### Containers and custom transports: MachineVia

The core can reach a machine through any command that runs a shell line
there (given as the command's last argument) and passes bytes both ways
untouched. `MachineVia` builds that command from a `hostexec.Host`, so
the core reaches a container or SSH host exactly as your program's Host
does:

```go
box, err := hostexec.Docker("sandbox")
if err != nil {
    return err
}
req, err := core.MachineVia(box, "sandbox") // Via: "docker exec -i sandbox /bin/sh -c"
if err != nil {
    return err
}
req.Temporary = true
if _, err := c.AddMachine(ctx, req); err != nil {
    return err
}

r, err := c.Run(ctx, core.RunRequest{On: "sandbox", Argv: []string{"make", "test"}, Wait: true})
if err != nil {
    return err
}
fmt.Println(r.Address) // sandbox/t1
```

The via command runs **on the core's machine**, so the container's
engine must be reachable from there. `MachineVia` fails with
`ErrInvalid` without a Host or a name, and with an error wrapping
`errors.ErrUnsupported` for the local machine (nothing to add) or a
container whose engine runs on another Host (the command would only
work from that Host). For SSH Hosts the via command reuses the Host's
ssh options but not its private shared connection, so it keeps working
after `Host.Close`.

Through a via command, herdr-core starts hc on the target with
`herdr-core connect`, which **starts a core there if none runs**, with
that command's environment (see [autostart](connecting.md)). In a
throwaway container that is usually what you want; on a shared host,
start its core deliberately first.

## Keeping track of machines

```go
ms, err := c.Machines(ctx)
if err != nil {
    return err
}
for _, m := range ms {
    if m.State != core.MachineConnected {
        fmt.Println(m.Name, m.State, m.Why)
    }
}
```

`MachineView` adds the line's `State`, `Why` (for any state but
connected) and `SinceMS`:

| State | What to do |
| ----- | ---------- |
| `MachineConnecting`, `MachineUnreachable` | The core retries; `ConnectMachine` dials now. |
| `MachineNeedsLogin` | A person runs `hc machine login NAME` in a terminal (it is interactive), then call `ConnectMachine`. |
| `MachineNeedsUpdate` | Update hc there: `CLI.UpdateMachine(ctx, name)` (see [running cores](running-cores.md)). |
| `MachineBlocked`, `MachineInboundOnly` | Device network states: see below. |

`List` leaves out machines that do not answer within a few seconds
rather than waiting on them, so a terminal missing from a list may just
be behind a slow line. Methods aimed at a machine whose line is down
can fail with `KindUnavailable`; a name the core does not know fails
with `KindMachineUnknown`.

`RenameMachine` changes the name, and with it every `machine/tN`
address: the old addresses stop working. `RemoveMachine` forgets the
machine; its terminals **keep running** there, and its own core still
knows them.

## Experimental: device networks

herdr-core 0.1.23 lists a device network API in its **unreleased**
schema: cores that join a network reach each other through a hosted
control plane and relays, without SSH. This package wraps it, and every
identifier involved is marked "Experimental:": it follows an upstream
feature that is not part of the released API and may change or go away
in any release of this module. Check that the core offers a method
before relying on it:

```go
if !c.HasMethod("network.status") {
    return errors.New("this core has no device network support")
}
st, err := c.NetworkStatus(ctx)
if err != nil {
    return err
}
if !st.Joined {
    login, err := c.StartNetworkLogin(ctx, "", "") // default control plane and name
    if err != nil {
        return err
    }
    fmt.Printf("Open %s and enter %s\n", login.URL, login.UserCode)
    done, err := c.WaitNetworkLogin(ctx) // until approved, or ctx ends
    if err != nil {
        return err
    }
    fmt.Println("joined", done.NetworkID, "as", done.Name)
}
```

| Method | Wraps |
| ------ | ----- |
| `NetworkStatus` | `network.status`: membership, relays, sync state, members, local blocks |
| `StartNetworkLogin`, `WaitNetworkLogin`, `CancelNetworkLogin` | the hosted login; local connections only |
| `LeaveNetwork` | forgets the credentials; local terminals keep running |
| `CreateNetworkInvite`, `NetworkInvites`, `CancelNetworkInvites` | single-use, 10-minute invitations (admins) |
| `SetNetworkRelays` | the self-hosted relay list |
| `MachineAccess` | a device's inbound and outbound scopes, admin role and expiry (admins) |
| `BlockMachine(ctx, name, unblock)` | with `unblock` false, blocks a device on this core; with `unblock` true, allows it again |

Network members appear in `Machines` with `Network` set and the
experimental `MachineView` fields (`Key`, `Admin`, `Inbound`,
`Outbound`, `ExpiresAt`, `ShadowsNetwork`). `RemoveMachine` revokes a
network device (admins only); its `sshOnly` argument, also experimental,
removes only the SSH entry when `true`, even when a device has the same
name (`false` removes whichever kind of machine has the name), and
older cores ignore it. `ListRequest.On` and the attach `SizeControl` option
are experimental in the same way.

Network invitations carry tokens (`NetworkInvite.Token`): treat them as
secrets, and do not log them.
