package audit

import "context"

type (
	actorKey struct{}
	metaKey  struct{}
)

// WithActor returns a copy of ctx that carries a as the acting identity.
// Authentication middleware calls it once it knows who the caller is; a
// [Recorder] then attributes events recorded under the context to a.
func WithActor(ctx context.Context, a Actor) context.Context {
	return context.WithValue(ctx, actorKey{}, a)
}

// ActorFrom returns the actor stored by [WithActor], and whether there was
// one.
func ActorFrom(ctx context.Context) (Actor, bool) {
	a, ok := ctx.Value(actorKey{}).(Actor)
	return a, ok
}

// WithMeta returns a copy of ctx that carries request metadata for a
// [Recorder]. The non-empty fields of m replace those already on ctx and
// the others are kept, so separate middlewares can each add what they know
// (a request ID, then the client address).
func WithMeta(ctx context.Context, m Meta) context.Context {
	return context.WithValue(ctx, metaKey{}, m.merge(MetaFrom(ctx)))
}

// MetaFrom returns the request metadata stored by [WithMeta], or the zero
// Meta.
func MetaFrom(ctx context.Context) Meta {
	m, _ := ctx.Value(metaKey{}).(Meta)
	return m
}
