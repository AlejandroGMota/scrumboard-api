package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/alejandrogmota/scrumboard-api/internal/app/port"
	"github.com/alejandrogmota/scrumboard-api/internal/domain"
)

// CardRevisionRepo stores the history of each card. Rows are only ever
// inserted: reverting adds a version, it never deletes one.
type CardRevisionRepo struct{ d *DB }

var _ port.CardRevisionRepository = (*CardRevisionRepo)(nil)

// Add numbers the version from what is stored, in the same statement as the
// insert. Within the caller's transaction (and with the single-connection
// pool) nothing can slip in between, and the primary key on (card_id,
// version) would refuse a duplicate if anything ever did.
func (r *CardRevisionRepo) Add(ctx context.Context, rev *domain.CardRevision) error {
	err := r.d.q(ctx).QueryRowContext(ctx,
		`INSERT INTO card_revisions (card_id, version, title, description, label, author, op, created_at)
		 VALUES (?, (SELECT COALESCE(MAX(version), 0) + 1 FROM card_revisions WHERE card_id = ?), ?, ?, ?, ?, ?, ?)
		 RETURNING version`,
		rev.CardID, rev.CardID, rev.Title, rev.Description, rev.Label, rev.Author, string(rev.Op), formatTime(rev.At),
	).Scan(&rev.Version)
	if err != nil {
		return fmt.Errorf("insert card revision: %w", err)
	}
	return nil
}

func (r *CardRevisionRepo) List(ctx context.Context, cardID string) ([]domain.CardRevision, error) {
	rows, err := r.d.q(ctx).QueryContext(ctx,
		`SELECT `+revisionColumns+` FROM card_revisions WHERE card_id = ? ORDER BY version`, cardID)
	if err != nil {
		return nil, fmt.Errorf("list card revisions: %w", err)
	}
	defer rows.Close()

	out := []domain.CardRevision{}
	for rows.Next() {
		rev, err := scanRevision(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *rev)
	}
	return out, rows.Err()
}

func (r *CardRevisionRepo) Get(ctx context.Context, cardID string, version int) (*domain.CardRevision, error) {
	rev, err := scanRevision(r.d.q(ctx).QueryRowContext(ctx,
		`SELECT `+revisionColumns+` FROM card_revisions WHERE card_id = ? AND version = ?`, cardID, version))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	return rev, err
}

const revisionColumns = "card_id, version, title, description, label, author, op, created_at"

func scanRevision(s scanner) (*domain.CardRevision, error) {
	var (
		rev domain.CardRevision
		op  string
		at  string
	)
	if err := s.Scan(&rev.CardID, &rev.Version, &rev.Title, &rev.Description, &rev.Label,
		&rev.Author, &op, &at); err != nil {
		return nil, err
	}
	rev.Op = domain.RevisionOp(op)
	var err error
	if rev.At, err = parseTime(at); err != nil {
		return nil, err
	}
	return &rev, nil
}
