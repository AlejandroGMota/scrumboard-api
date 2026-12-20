package service

import (
	"context"
	"errors"
	"strings"

	"github.com/alejandrogmota/scrumboard-api/internal/app/port"
	"github.com/alejandrogmota/scrumboard-api/internal/domain"
)

// Card implements port.CardService. The move half lives in move.go.
type Card struct{ d Deps }

var _ port.CardService = (*Card)(nil)

func NewCard(d Deps) *Card { return &Card{d: d} }

// Create appends the card to its column, after checking the WIP limit. That
// check is the project's only real business rule, and it is enforced inside
// the same transaction as the insert: reading the count outside it would let
// two concurrent creates both see room for one.
func (s *Card) Create(ctx context.Context, cmd port.CreateCardCmd) (*domain.Card, bool, error) {
	col, err := s.d.Columns.Get(ctx, cmd.ColumnID)
	if err != nil {
		return nil, false, err
	}
	if cmd.ID != "" {
		existing, err := s.d.Cards.GetAny(ctx, cmd.ID)
		switch {
		case err == nil:
			if existing.Deleted() ||
				existing.ColumnID != cmd.ColumnID ||
				existing.Title != normalise(cmd.Title) ||
				existing.Description != cmd.Description ||
				existing.Label != cmd.Label {
				return nil, false, domain.ErrConflict
			}
			return existing, false, nil
		case !errors.Is(err, domain.ErrNotFound):
			return nil, false, err
		}
	}

	id := cmd.ID
	if id == "" {
		id = s.d.IDs.New()
	}

	var created *domain.Card
	err = s.d.Tx.WithTx(ctx, func(ctx context.Context) error {
		// The column is read again inside the transaction: it may have been
		// deleted, or its WIP limit changed, since the lookup above. Without
		// this a card can land in a column no board shows any more.
		live, err := s.d.Columns.Get(ctx, cmd.ColumnID)
		if err != nil {
			return err
		}
		siblings, err := s.d.Cards.ListByColumn(ctx, cmd.ColumnID)
		if err != nil {
			return err
		}
		if err := live.CanAccept(len(siblings)); err != nil {
			return err
		}
		c, err := domain.NewCard(id, cmd.ColumnID, cmd.Title, cmd.Description, cmd.Label, len(siblings), s.d.Clock.Now())
		if err != nil {
			return err
		}
		if err := s.d.Cards.Create(ctx, c); err != nil {
			return err
		}
		if err := s.record(ctx, c, domain.RevCreate); err != nil {
			return err
		}
		created = c
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	s.publish(ctx, domain.EventCardCreated, created, col.BoardID, cmd.OpID)
	return created, true, nil
}

// Get returns one live card. It is what lets a client read the version it is
// about to edit without downloading the whole board.
func (s *Card) Get(ctx context.Context, id string) (*domain.Card, error) {
	return s.d.Cards.Get(ctx, id)
}

// Update applies a partial patch. The read, the version check and the write
// share one transaction: with the check outside it, two callers could both
// pass it against the same version and the second would still overwrite the
// first.
func (s *Card) Update(ctx context.Context, cmd port.UpdateCardCmd) (*domain.Card, error) {
	return s.modify(ctx, cmd.ID, cmd.OpID, domain.RevUpdate, func(c *domain.Card) (bool, error) {
		if cmd.ExpectedUpdatedAt != nil && !c.UpdatedAt.Equal(*cmd.ExpectedUpdatedAt) {
			current := *c
			return false, &domain.StaleCardError{Current: &current}
		}
		return c.Apply(cmd.Patch, s.d.Clock.Now())
	})
}

// AppendDescription adds text at the end of the description, on a new line
// when there is already text that does not end in one. Unlike a PATCH of the
// whole description, it cannot erase what another caller wrote in between:
// the concatenation happens here, on the stored copy, inside the transaction.
func (s *Card) AppendDescription(ctx context.Context, cmd port.AppendCardCmd) (*domain.Card, error) {
	if strings.TrimSpace(cmd.Text) == "" {
		return nil, domain.Invalid("text", "must not be empty")
	}
	return s.modify(ctx, cmd.ID, cmd.OpID, domain.RevAppend, func(c *domain.Card) (bool, error) {
		desc := c.Description
		if desc != "" && !strings.HasSuffix(desc, "\n") {
			desc += "\n"
		}
		desc += cmd.Text
		return c.Apply(domain.CardPatch{Description: &desc}, s.d.Clock.Now())
	})
}

// Edit replaces exact pieces of the description, in order and all or
// nothing (domain.ApplyEdits). The edits are applied to the copy read inside
// the transaction, so an edit to one part of the card cannot erase a change
// another caller made to a different part a moment earlier; an edit whose
// old_text is no longer there gets a 409 with the stored card instead.
func (s *Card) Edit(ctx context.Context, cmd port.EditCardCmd) (*domain.Card, error) {
	return s.modify(ctx, cmd.ID, cmd.OpID, domain.RevEdit, func(c *domain.Card) (bool, error) {
		desc, err := domain.ApplyEdits(c.Description, cmd.Edits)
		if err != nil {
			var conflict *domain.EditConflictError
			if errors.As(err, &conflict) {
				current := *c
				conflict.Current = &current
			}
			return false, err
		}
		return c.Apply(domain.CardPatch{Description: &desc}, s.d.Clock.Now())
	})
}

// Revert brings back the title, description and label of an earlier version.
// It writes them as a new version, so reverting can itself be reverted.
func (s *Card) Revert(ctx context.Context, cmd port.RevertCardCmd) (*domain.Card, error) {
	if cmd.Version < 1 {
		return nil, domain.Invalid("version", "must be 1 or more")
	}
	// Read before the transaction: versions are never changed once written,
	// and the pool's single connection belongs to the transaction once it
	// starts, so a read on the outer context inside it would wait forever.
	old, err := s.d.Revisions.Get(ctx, cmd.ID, cmd.Version)
	if err != nil {
		return nil, err
	}
	return s.modify(ctx, cmd.ID, cmd.OpID, domain.RevRevert, func(c *domain.Card) (bool, error) {
		return c.Apply(domain.CardPatch{
			Title:       &old.Title,
			Description: &old.Description,
			Label:       &old.Label,
		}, s.d.Clock.Now())
	})
}

// Revisions lists the history of a live card, oldest first.
func (s *Card) Revisions(ctx context.Context, id string) ([]domain.CardRevision, error) {
	if _, err := s.d.Cards.Get(ctx, id); err != nil {
		return nil, err
	}
	return s.d.Revisions.List(ctx, id)
}

// Revision reads one version of a live card, with its full text.
func (s *Card) Revision(ctx context.Context, id string, version int) (*domain.CardRevision, error) {
	if _, err := s.d.Cards.Get(ctx, id); err != nil {
		return nil, err
	}
	return s.d.Revisions.Get(ctx, id, version)
}

// record adds the card as it is now to its history. It runs inside the
// transaction of the write it records: a write without its version, or a
// version without its write, cannot happen.
func (s *Card) record(ctx context.Context, c *domain.Card, op domain.RevisionOp) error {
	return s.d.Revisions.Add(ctx, domain.RevisionOf(c, port.RevisionOpFor(ctx, op), port.ActorFrom(ctx), c.UpdatedAt))
}

// modify is the read-change-write cycle shared by every write to a card's
// content. change mutates the card and reports whether anything changed; when
// nothing did, there is no write, no version and no event.
func (s *Card) modify(ctx context.Context, id, opID string, op domain.RevisionOp, change func(*domain.Card) (bool, error)) (*domain.Card, error) {
	var (
		c       *domain.Card
		changed bool
	)
	err := s.d.Tx.WithTx(ctx, func(ctx context.Context) error {
		var err error
		if c, err = s.d.Cards.Get(ctx, id); err != nil {
			return err
		}
		if changed, err = change(c); err != nil || !changed {
			return err
		}
		if err := s.d.Cards.Update(ctx, c); err != nil {
			return err
		}
		return s.record(ctx, c, op)
	})
	if err != nil {
		return nil, err
	}
	if !changed {
		return c, nil
	}
	boardID, err := s.boardOf(ctx, c.ColumnID)
	if err != nil {
		return nil, err
	}
	s.publish(ctx, domain.EventCardUpdated, c, boardID, opID)
	return c, nil
}

// Delete is soft, idempotent, and compacts the column it leaves behind: a gap
// in the positions would be invisible until the next move produced a tie.
func (s *Card) Delete(ctx context.Context, cmd port.DeleteCardCmd) error {
	c, err := s.d.Cards.GetAny(ctx, cmd.ID)
	if err != nil {
		return err
	}
	if c.Deleted() {
		return nil
	}
	boardID, err := s.boardOf(ctx, c.ColumnID)
	if err != nil {
		return err
	}

	now := s.d.Clock.Now()
	if err := s.d.Tx.WithTx(ctx, func(ctx context.Context) error {
		if err := s.d.Cards.SoftDelete(ctx, cmd.ID, now); err != nil {
			return err
		}
		remaining, err := s.d.Cards.ListByColumn(ctx, c.ColumnID)
		if err != nil {
			return err
		}
		return s.d.Cards.SetPositions(ctx, compactCards(remaining))
	}); err != nil {
		return err
	}
	c.DeletedAt = &now
	s.publish(ctx, domain.EventCardDeleted, c, boardID, cmd.OpID)
	return nil
}

// boardOf resolves a column id to its board, including columns that have been
// soft-deleted: a card event still has to say which board it belongs to.
func (s *Card) boardOf(ctx context.Context, columnID string) (string, error) {
	col, err := s.d.Columns.GetAny(ctx, columnID)
	if err != nil {
		return "", err
	}
	return col.BoardID, nil
}

func (s *Card) publish(ctx context.Context, t domain.EventType, c *domain.Card, boardID, opID string) {
	s.d.Events.Publish(ctx, domain.Event{
		Type:    t,
		BoardID: boardID,
		At:      s.d.Clock.Now(),
		OpID:    opID,
		Payload: c,
	})
}
