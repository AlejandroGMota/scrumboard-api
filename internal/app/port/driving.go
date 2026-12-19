package port

import (
	"context"
	"time"

	"github.com/alejandrogmota/scrumboard-api/internal/domain"
)

// Every command carries an optional OpID: the client-generated id of the
// request that caused the change. It travels back out on the broadcast event
// so the originating device can ignore its own echo (00-scope.md §8), and it
// is the same id the offline queue uses for idempotency.

type CreateBoardCmd struct {
	ID   string // may be empty: the server generates one
	Name string
	OpID string
}

type UpdateBoardCmd struct {
	ID   string
	Name *string
	// LabelNames replaces the board's legend when non-nil. nil means "leave
	// it alone", so renaming a board does not silently wipe its meanings.
	LabelNames *map[string]string
	OpID       string
}

type DeleteBoardCmd struct {
	ID   string
	OpID string
}

type CreateColumnCmd struct {
	ID       string
	BoardID  string
	Name     string
	WIPLimit *int
	OpID     string
}

type UpdateColumnCmd struct {
	ID    string
	Patch domain.ColumnPatch
	OpID  string
}

type DeleteColumnCmd struct {
	ID   string
	OpID string
}

type ReorderColumnsCmd struct {
	BoardID string
	IDs     []string
	OpID    string
}

type CreateCardCmd struct {
	ID          string
	ColumnID    string
	Title       string
	Description string
	Label       string
	OpID        string
}

type UpdateCardCmd struct {
	ID    string
	Patch domain.CardPatch
	// ExpectedUpdatedAt, when set, is the updated_at of the copy the caller
	// edited. If the stored card no longer carries exactly that timestamp,
	// someone else changed it in between and the update is refused with a
	// *domain.StaleCardError instead of silently overwriting their change.
	// Nil keeps the old last-write-wins behaviour for existing clients.
	ExpectedUpdatedAt *time.Time
	OpID              string
}

// AppendCardCmd adds text to the end of a card's description. The read and
// the write happen in one transaction on the server, so two callers appending
// at the same time both keep their lines.
type AppendCardCmd struct {
	ID   string
	Text string
	OpID string
}

// EditCardCmd changes parts of a card's description by exact text, so two
// callers editing different parts of the same card both keep their change.
// See domain.ApplyEdits for the matching rules.
type EditCardCmd struct {
	ID    string
	Edits []domain.TextEdit
	OpID  string
}

// RevertCardCmd brings back the title, description and label a card had at
// Version, as a new version: the history is never rewritten.
type RevertCardCmd struct {
	ID      string
	Version int
	OpID    string
}

type DeleteCardCmd struct {
	ID   string
	OpID string
}

type MoveCardCmd struct {
	ID         string
	ToColumnID string
	ToIndex    int
	OpID       string
}

// BoardService is the inbound port for boards.
//
// Create returns created=false when the call was a repeat of one already
// applied with identical content: the handler answers 200 instead of 201 and
// nothing is duplicated (02-testing.md §4.2).
type BoardService interface {
	List(ctx context.Context) ([]domain.Board, error)
	Get(ctx context.Context, id string) (*domain.Board, error)
	Create(ctx context.Context, cmd CreateBoardCmd) (b *domain.Board, created bool, err error)
	Update(ctx context.Context, cmd UpdateBoardCmd) (*domain.Board, error)
	Delete(ctx context.Context, cmd DeleteBoardCmd) error
}

// ColumnService is the inbound port for columns.
type ColumnService interface {
	Create(ctx context.Context, cmd CreateColumnCmd) (c *domain.Column, created bool, err error)
	Update(ctx context.Context, cmd UpdateColumnCmd) (*domain.Column, error)
	Delete(ctx context.Context, cmd DeleteColumnCmd) error
	Reorder(ctx context.Context, cmd ReorderColumnsCmd) ([]domain.Column, error)
}

// CardService is the inbound port for cards. Move is the delicate one.
type CardService interface {
	Get(ctx context.Context, id string) (*domain.Card, error)
	Create(ctx context.Context, cmd CreateCardCmd) (c *domain.Card, created bool, err error)
	Update(ctx context.Context, cmd UpdateCardCmd) (*domain.Card, error)
	AppendDescription(ctx context.Context, cmd AppendCardCmd) (*domain.Card, error)
	Edit(ctx context.Context, cmd EditCardCmd) (*domain.Card, error)
	Revert(ctx context.Context, cmd RevertCardCmd) (*domain.Card, error)
	// Revisions lists a card's history, oldest first; Revision reads one.
	Revisions(ctx context.Context, id string) ([]domain.CardRevision, error)
	Revision(ctx context.Context, id string, version int) (*domain.CardRevision, error)
	Delete(ctx context.Context, cmd DeleteCardCmd) error
	Move(ctx context.Context, cmd MoveCardCmd) (*domain.Card, error)
}

// SyncService applies a batch queued while a client was offline. It never
// fails as a whole: each operation reports its own outcome.
type SyncService interface {
	Apply(ctx context.Context, ops []domain.Operation) ([]domain.OpResult, error)
}
