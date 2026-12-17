---
title: Server interoperability
weight: 30
summary: "Workarounds for CalDAV servers: the VALUE=TEXT parameter of go-ical and the unquoted getetag of go-webdav."
---

## VALUE=TEXT on SEQUENCE and TZOFFSET*

go-ical's `Props.SetText` and `Prop.SetText` mark a property as text with a
`VALUE=TEXT` parameter unless text is the default type of the property. For
`SEQUENCE` (integer) and `TZOFFSETFROM` / `TZOFFSETTO` (UTC offset) that
produces lines such as `SEQUENCE;VALUE=TEXT:2`, which some servers reject;
Radicale is one of them.

Use [`ical.SetText`](../props.go) instead of `Props.SetText` for these
properties. It sets the escaped text without the parameter and behaves like
go-ical for all other properties. `VTimezone` already does this.

## Unquoted getetag from go-webdav

go-webdav returns the `getetag` property of a multistatus response as the
server sent it, and some servers send it without the quotes that the HTTP
entity-tag syntax requires. A client that compares or sends it back (for
example in `If-Match`) should normalize it: strip surrounding quotes, and
remember that a weak tag starts with `W/`. This module does not talk to
servers, so it does not change this; it is documented here because it shows
up together with the problem above.
