package service_test

import (
	"context"
	"errors"
	"testing"

	"github.com/alejandrogmota/scrumboard-api/internal/app/port"
	"github.com/alejandrogmota/scrumboard-api/internal/app/port/fake"
	"github.com/alejandrogmota/scrumboard-api/internal/app/service"
	"github.com/alejandrogmota/scrumboard-api/internal/domain"
)

// interleaved runs `between` once, right before the first transaction starts:
// the moment another request can land between a check done outside the
// transaction and the write done inside it. A rule checked inside the
// transaction sees what `between` did; one checked outside does not.
type interleaved struct {
	inner   port.TxManager
	between func(ctx context.Context)
	done    bool
}

func (t *interleaved) WithTx(ctx context.Context, fn func(ctx context.Context) error) error {
	if !t.done {
		t.done = true
		t.between(ctx)
	}
	return t.inner.WithTx(ctx, fn)
}

// rigWithTx is newRig with the transaction manager swapped.
func rigWithTx(store *fake.Store, tx port.TxManager) (*service.Column, *service.Card) {
	d := service.Deps{
		Boards:    store.Boards(),
		Columns:   store.Columns(),
		Cards:     store.Cards(),
		Revisions: store.Revisions(),
		OpLog:     store.OpLog(),
		Tx:        tx,
		Events:    fake.NewPublisher(),
		Clock:     fake.NewClock(),
		IDs:       fake.NewIDGen(),
	}
	return service.NewColumn(d), service.NewCard(d)
}

func TestDeleteColumnSeesACardCreatedJustBeforeItsTransaction(t *testing.T) {
	ctx := context.Background()
	base := newRig(t)
	b := base.board(t, "Personal")
	col := base.column(t, b.ID, "Hoy", nil)

	tx := &interleaved{inner: base.Store, between: func(ctx context.Context) {
		c, err := domain.NewCard("late-card", col.ID, "llegó tarde", "", "", 0, base.Clock.Now())
		if err != nil {
			t.Fatalf("building the card: %v", err)
		}
		if err := base.Store.Cards().Create(ctx, c); err != nil {
			t.Fatalf("creating the card: %v", err)
		}
	}}
	columns, _ := rigWithTx(base.Store, tx)

	err := columns.Delete(ctx, port.DeleteColumnCmd{ID: col.ID})
	if !errors.Is(err, domain.ErrColumnNotEmpty) {
		t.Fatalf("Delete = %v, want ErrColumnNotEmpty: the card would be left in a deleted column", err)
	}
	if _, err := base.Store.Columns().Get(ctx, col.ID); err != nil {
		t.Errorf("the column should still be live: %v", err)
	}
}

func TestCreateCardSeesAColumnDeletedJustBeforeItsTransaction(t *testing.T) {
	ctx := context.Background()
	base := newRig(t)
	b := base.board(t, "Personal")
	col := base.column(t, b.ID, "Hoy", nil)

	tx := &interleaved{inner: base.Store, between: func(ctx context.Context) {
		if err := base.Store.Columns().SoftDelete(ctx, col.ID, base.Clock.Now()); err != nil {
			t.Fatalf("deleting the column: %v", err)
		}
	}}
	_, cards := rigWithTx(base.Store, tx)

	_, _, err := cards.Create(ctx, port.CreateCardCmd{ColumnID: col.ID, Title: "huérfana"})
	if !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("Create = %v, want ErrNotFound: the card would land in a deleted column", err)
	}
	if n, _ := base.Store.Cards().CountByColumn(ctx, col.ID); n != 0 {
		t.Errorf("%d cards in the deleted column, want 0", n)
	}
}

func TestCreateCardSeesAWIPLimitLoweredJustBeforeItsTransaction(t *testing.T) {
	ctx := context.Background()
	base := newRig(t)
	b := base.board(t, "Personal")
	col := base.column(t, b.ID, "Hoy", nil)
	base.card(t, col.ID, "ya estaba")

	tx := &interleaved{inner: base.Store, between: func(ctx context.Context) {
		one := 1
		c, err := base.Store.Columns().Get(ctx, col.ID)
		if err != nil {
			t.Fatalf("reading the column: %v", err)
		}
		c.WIPLimit = &one
		if err := base.Store.Columns().Update(ctx, c); err != nil {
			t.Fatalf("lowering the WIP limit: %v", err)
		}
	}}
	_, cards := rigWithTx(base.Store, tx)

	_, _, err := cards.Create(ctx, port.CreateCardCmd{ColumnID: col.ID, Title: "una más"})
	if !errors.Is(err, domain.ErrWIPExceeded) {
		t.Fatalf("Create = %v, want ErrWIPExceeded under the limit set a moment before", err)
	}
}
