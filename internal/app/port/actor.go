package port

import (
	"context"

	"github.com/alejandrogmota/scrumboard-api/internal/domain"
)

// Who made a change, and through which door, travel in the context so the
// services can stamp the card's history without every command growing two
// more fields that only the history reads.

type actorKey struct{}
type originKey struct{}

// WithActor records who is making the request ("mcp", or whatever a client
// names itself). It is informational: there are no per-client tokens yet, so
// it cannot be used to decide anything.
func WithActor(ctx context.Context, actor string) context.Context {
	return context.WithValue(ctx, actorKey{}, actor)
}

// ActorFrom is the actor in ctx, or domain.UnknownAuthor.
func ActorFrom(ctx context.Context) string {
	if a, ok := ctx.Value(actorKey{}).(string); ok && a != "" {
		return a
	}
	return domain.UnknownAuthor
}

// WithOrigin marks every write made with ctx as coming from somewhere that
// matters more than the operation itself: the offline queue stamps its
// writes "sync", whatever they were.
func WithOrigin(ctx context.Context, op domain.RevisionOp) context.Context {
	return context.WithValue(ctx, originKey{}, op)
}

// RevisionOpFor is op, unless ctx carries an origin that overrides it.
func RevisionOpFor(ctx context.Context, op domain.RevisionOp) domain.RevisionOp {
	if o, ok := ctx.Value(originKey{}).(domain.RevisionOp); ok && o != "" {
		return o
	}
	return op
}
