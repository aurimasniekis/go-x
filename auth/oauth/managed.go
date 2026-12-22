package oauth

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

// managedWriter is the part of a [ManagedClientStore] a change goes through.
type managedWriter interface {
	InsertClient(ctx context.Context, c Client) error
	UpdateClient(ctx context.Context, c Client) error
	DeleteClient(ctx context.Context, id string) error
}

// managedTxView is a [ManagedClientStore] bound to one transaction.
type managedTxView struct {
	st ManagedClientStore
	q  Querier
}

// InsertClient calls InsertClientTx.
func (v managedTxView) InsertClient(ctx context.Context, c Client) error {
	return v.st.InsertClientTx(ctx, v.q, c)
}

// UpdateClient calls UpdateClientTx.
func (v managedTxView) UpdateClient(ctx context.Context, c Client) error {
	return v.st.UpdateClientTx(ctx, v.q, c)
}

// DeleteClient calls DeleteClientTx.
func (v managedTxView) DeleteClient(ctx context.Context, id string) error {
	return v.st.DeleteClientTx(ctx, v.q, id)
}

// errNoManagedClients is returned by the management methods of a server
// without [WithManagedClients].
func errNoManagedClients(op string) error {
	return fmt.Errorf("oauth: %s: managed clients are not enabled (WithManagedClients): %w", op, errors.ErrUnsupported)
}

// redacted returns c without its secret digests, sharing no memory with it.
func redacted(c Client) Client {
	c.RedirectURIs = slices.Clone(c.RedirectURIs)
	c.Scopes = slices.Clone(c.Scopes)
	// Without the digests only the method says that a secret is required.
	if hasDigest(c) && !c.Confidential() {
		c.AuthMethod = authSecretBasic
	}
	c.SecretDigest, c.OldSecretDigest = nil, nil
	return c
}

// cleanManaged validates the editable fields of a managed client and returns
// them normalized.
func (s *Server[S]) cleanManaged(in ManagedClient) (ManagedClient, error) {
	name, uris, p := cleanMetadata(in.Name, in.URI, in.RedirectURIs, "", nil, nil, false, s.cfg.redirectHosts, s.cfg.localhost)
	if p != nil {
		if p.code == CodeInvalidRedirectURI {
			return ManagedClient{}, fmt.Errorf("%w: %w: %s", ErrInvalidOption, ErrInvalidRedirectURI, p.reason)
		}
		return ManagedClient{}, fmt.Errorf("%w: %s", ErrInvalidOption, p.reason)
	}
	for _, sc := range in.Scopes {
		if _, ok := s.scopeNames[sc]; !ok {
			return ManagedClient{}, fmt.Errorf("%w: unknown scope %q", ErrInvalidOption, sc)
		}
	}
	var scopes []string
	if len(in.Scopes) > 0 {
		scopes = dedupe(in.Scopes)
	}
	return ManagedClient{Name: name, URI: in.URI, RedirectURIs: uris, Scopes: scopes, NoRefresh: in.NoRefresh}, nil
}

// CreateClient stores a new client that the application manages and returns
// it. A confidential one gets a secret, returned as secret; this is the only
// time it exists in clear text. A public one gets "". Whether a client is
// public or confidential is fixed at creation; [Server.RotateClientSecret]
// replaces the secret of a confidential one.
//
// The method does not check who is asking: authorize the caller first.
//
// It returns an error wrapping [errors.ErrUnsupported] without
// [WithManagedClients], or for a confidential client with a store that does
// not implement [ClientSecretStore]; one wrapping [ErrInvalidOption] (and
// [ErrInvalidRedirectURI] for a bad redirect URI) for invalid fields; and
// store errors wrapped. With [WithTransactor] it runs in one transaction.
func (s *Server[S]) CreateClient(ctx context.Context, in ManagedClient, confidential bool) (c Client, secret string, err error) {
	if in, err = s.checkCreate(in, confidential); err != nil {
		return Client{}, "", err
	}
	err = s.atomically(ctx, "oauth.create_client", func(ch change[S]) (err error) {
		c, secret, err = ch.createClient(ctx, in, confidential)
		return err
	})
	if err != nil {
		return Client{}, "", fmt.Errorf("oauth: create client: %w", err)
	}
	return c, secret, nil
}

// CreateClientTx is [Server.CreateClient] in the caller's transaction. It
// returns [ErrTxUnsupported] when the store does not implement [TxStore], and
// the errors of CreateClient; on an error roll the transaction back. Give the
// secret to the client only after the commit.
func (s *Server[S]) CreateClientTx(ctx context.Context, q TxQuerier, in ManagedClient, confidential bool) (c Client, secret string, err error) {
	ch, err := s.within(q)
	if err != nil {
		return Client{}, "", err
	}
	if in, err = s.checkCreate(in, confidential); err != nil {
		return Client{}, "", err
	}
	if c, secret, err = ch.createClient(ctx, in, confidential); err != nil {
		return Client{}, "", fmt.Errorf("oauth: create client: %w", err)
	}
	return c, secret, nil
}

func (s *Server[S]) checkCreate(in ManagedClient, confidential bool) (ManagedClient, error) {
	if !s.cfg.managed {
		return ManagedClient{}, errNoManagedClients("create client")
	}
	if _, ok := s.st.(ClientSecretStore); confidential && !ok {
		return ManagedClient{}, fmt.Errorf("oauth: create client: the store does not implement ClientSecretStore: %w", errors.ErrUnsupported)
	}
	out, err := s.cleanManaged(in)
	if err != nil {
		return ManagedClient{}, fmt.Errorf("oauth: create client: %w", err)
	}
	return out, nil
}

// managedClientID returns the ID of a new managed client, from the generator
// of [WithClientIDs] when there is one.
func (s *Server[S]) managedClientID(confidential bool) (string, error) {
	if s.cfg.newClientID == nil {
		if confidential {
			return s.fmtConfidential.New(nil)
		}
		return s.fmtClient.New(nil)
	}
	id, err := s.cfg.newClientID()
	if err != nil {
		return "", err
	}
	_, static := s.static[id]
	metadata := s.cimd != nil && looksLikeURL(id)
	// The server's own formats are reserved: they say how a client is treated.
	if id == "" || len(id) > maxClientIDURLLen || !printable(id) || static || metadata || s.issuedID(id) || !s.stored(id) {
		return "", fmt.Errorf("%w: the client ID generator returned an unusable ID", ErrInvalidOption)
	}
	return id, nil
}

// createClient stores a new client from validated fields.
func (c change[S]) createClient(ctx context.Context, in ManagedClient, confidential bool) (Client, string, error) {
	s := c.s
	id, err := s.managedClientID(confidential)
	if err != nil {
		return Client{}, "", fmt.Errorf("client id: %w", err)
	}
	cl := Client{
		ID: id, Name: in.Name, URI: in.URI, RedirectURIs: in.RedirectURIs, Scopes: in.Scopes,
		NoRefresh: in.NoRefresh, CreatedAt: s.now(), Managed: true,
	}
	var secret string
	if confidential {
		cl.AuthMethod = authSecretBasic
		if secret, cl.SecretDigest, err = s.newSecret(s.fmtSecret); err != nil {
			return Client{}, "", fmt.Errorf("client secret: %w", err)
		}
	}
	if err := c.managed.InsertClient(ctx, cl); err != nil {
		return Client{}, "", fmt.Errorf("insert client: %w", err)
	}
	if err := c.changed(ctx, Event{Type: EventClientCreated, ClientID: id}); err != nil {
		return Client{}, "", err
	}
	return redacted(cl), secret, nil
}

// UpdateClient replaces the editable fields of a managed client with in and
// returns the client. It never changes its secret, so it is safe while the
// secret is rotated. Grants keep their scopes: narrowing a client's scopes
// does not end grants; to apply it to them, also call [Server.RevokeGrants]
// with [GrantSelector.ClientID]. A consent already waiting gets no grant when
// its redirect URI or one of its scopes was removed, and its grant takes the
// client's NoRefresh as it is when the user decides.
//
// The method does not check who is asking: authorize the caller first.
//
// It returns an error wrapping [ErrNotFound] when there is no managed client
// with this ID (self-registered, static and metadata-document clients cannot
// be updated), and otherwise the errors of [Server.CreateClient]. With
// [WithTransactor] it runs in one transaction.
func (s *Server[S]) UpdateClient(ctx context.Context, id string, in ManagedClient) (Client, error) {
	in, err := s.checkUpdate(in)
	if err != nil {
		return Client{}, err
	}
	var out Client
	err = s.atomically(ctx, "oauth.update_client", func(c change[S]) (err error) {
		out, err = c.updateClient(ctx, id, in)
		return err
	})
	if err != nil {
		return Client{}, fmt.Errorf("oauth: update client: %w", err)
	}
	return out, nil
}

// UpdateClientTx is [Server.UpdateClient] in the caller's transaction. It
// returns [ErrTxUnsupported] when the store does not implement [TxStore], and
// the errors of UpdateClient; on an error roll the transaction back.
func (s *Server[S]) UpdateClientTx(ctx context.Context, q TxQuerier, id string, in ManagedClient) (Client, error) {
	c, err := s.within(q)
	if err != nil {
		return Client{}, err
	}
	if in, err = s.checkUpdate(in); err != nil {
		return Client{}, err
	}
	out, err := c.updateClient(ctx, id, in)
	if err != nil {
		return Client{}, fmt.Errorf("oauth: update client: %w", err)
	}
	return out, nil
}

func (s *Server[S]) checkUpdate(in ManagedClient) (ManagedClient, error) {
	if !s.cfg.managed {
		return ManagedClient{}, errNoManagedClients("update client")
	}
	out, err := s.cleanManaged(in)
	if err != nil {
		return ManagedClient{}, fmt.Errorf("oauth: update client: %w", err)
	}
	return out, nil
}

// managedClient returns the managed client with this ID, or ErrNotFound.
func (c change[S]) managedClient(ctx context.Context, id string) (Client, error) {
	if !c.s.stored(id) {
		return Client{}, notFound("managed client")
	}
	cl, err := c.st.Client(ctx, id)
	if err != nil {
		return Client{}, fmt.Errorf("get client: %w", err)
	}
	if !cl.Managed {
		return Client{}, notFound("managed client")
	}
	return cl, nil
}

func (c change[S]) updateClient(ctx context.Context, id string, in ManagedClient) (Client, error) {
	cl, err := c.managedClient(ctx, id)
	if err != nil {
		return Client{}, err
	}
	cl.Name, cl.URI, cl.RedirectURIs, cl.Scopes, cl.NoRefresh = in.Name, in.URI, in.RedirectURIs, in.Scopes, in.NoRefresh
	if err := c.managed.UpdateClient(ctx, redacted(cl)); err != nil {
		return Client{}, fmt.Errorf("update client: %w", err)
	}
	if err := c.changed(ctx, Event{Type: EventClientUpdated, ClientID: id}); err != nil {
		return Client{}, err
	}
	return redacted(cl), nil
}

// DeleteClient deletes a managed client and revokes its grants with the
// reason [RevokedClientDeleted], one [EventRevoked] each. Its codes and
// tokens stop working, and a consent waiting at that moment gets no grant.
//
// With [WithTransactor] it runs in one transaction. Without it the grants are
// revoked, the client is deleted and grants made in between are revoked; if it
// fails while the client still exists, call it again, and if the error says the
// client is deleted, use [Server.RevokeGrants] with its ID.
//
// The method does not check who is asking: authorize the caller first.
//
// It returns an error wrapping [ErrNotFound] when there is no managed client
// with this ID (self-registered, static and metadata-document clients cannot
// be deleted), one wrapping [errors.ErrUnsupported] without
// [WithManagedClients], and store errors wrapped.
func (s *Server[S]) DeleteClient(ctx context.Context, id string) error {
	if !s.cfg.managed {
		return errNoManagedClients("delete client")
	}
	err := s.atomically(ctx, "oauth.delete_client", func(c change[S]) error {
		return c.deleteClient(ctx, id)
	})
	if err != nil {
		return fmt.Errorf("oauth: delete client: %w", err)
	}
	return nil
}

// DeleteClientTx is [Server.DeleteClient] in the caller's transaction. It
// returns [ErrTxUnsupported] when the store does not implement [TxStore], and
// the errors of DeleteClient; on an error roll the transaction back.
func (s *Server[S]) DeleteClientTx(ctx context.Context, q TxQuerier, id string) error {
	c, err := s.within(q)
	if err != nil {
		return err
	}
	if !s.cfg.managed {
		return errNoManagedClients("delete client")
	}
	if err := c.deleteClient(ctx, id); err != nil {
		return fmt.Errorf("oauth: delete client: %w", err)
	}
	return nil
}

func (c change[S]) deleteClient(ctx context.Context, id string) error {
	if _, err := c.managedClient(ctx, id); err != nil {
		return err
	}
	sel := GrantSelector{ClientID: id}
	// Revoke first, so that a failure leaves the client there to try again.
	if _, err := c.revokeGrants(ctx, sel, RevokedClientDeleted); err != nil {
		return err
	}
	if err := c.managed.DeleteClient(ctx, id); err != nil {
		return fmt.Errorf("delete client: %w", err)
	}
	if err := c.changed(ctx, Event{Type: EventClientDeleted, ClientID: id}); err != nil {
		return err
	}
	// And again for a consent decided meanwhile. Without a transaction the
	// client is gone for good by now, so a caller that hangs up must not
	// stop this.
	if !c.inTx {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), revokeTimeout)
		defer cancel()
	}
	if _, err := c.revokeGrants(ctx, sel, RevokedClientDeleted); err != nil {
		if !c.inTx {
			return fmt.Errorf("the client is deleted, but revoking its late grants failed: %w", err)
		}
		return err
	}
	return nil
}

// FindClient returns the stored client with this ID, managed or
// self-registered, without secret digests. It returns an error wrapping
// [ErrNotFound] for an unknown ID (static and metadata-document clients are
// not stored), and store errors wrapped. The application authorizes the
// caller.
func (s *Server[S]) FindClient(ctx context.Context, id string) (Client, error) {
	c, err := s.st.Client(ctx, id)
	if err != nil {
		return Client{}, fmt.Errorf("oauth: find client: %w", err)
	}
	return redacted(c), nil
}

// FindClients returns stored clients, newest first, without secret digests,
// for administration. The application authorizes the caller. It returns an
// error wrapping [errors.ErrUnsupported] when the store does not implement
// [ManagedClientStore], and store errors wrapped. It does not need
// [WithManagedClients].
func (s *Server[S]) FindClients(ctx context.Context, f ClientFilter) ([]Client, error) {
	ms, ok := s.st.(ManagedClientStore)
	if !ok {
		return nil, fmt.Errorf("oauth: find clients: the store does not implement ManagedClientStore: %w", errors.ErrUnsupported)
	}
	found, err := ms.FindClients(ctx, f.normalized())
	if err != nil {
		return nil, fmt.Errorf("oauth: find clients: %w", err)
	}
	out := make([]Client, len(found))
	for i := range found {
		out[i] = redacted(found[i])
	}
	return out, nil
}
