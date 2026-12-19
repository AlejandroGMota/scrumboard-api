package http

import (
	"net/http"

	"github.com/alejandrogmota/scrumboard-api/internal/app/port"
)

// createCard is where the WIP limit is enforced: a column at its limit answers
// 409 with wip_exceeded.
func (s *Server) createCard(w http.ResponseWriter, r *http.Request) {
	body, err := decode[createCardRequest](r)
	if err != nil {
		s.writeError(w, r, err)
		return
	}

	card, created, err := s.deps.Cards.Create(r.Context(), port.CreateCardCmd{
		ID:          body.ID,
		ColumnID:    r.PathValue("columnID"),
		Title:       body.Title,
		Description: body.Description,
		Label:       body.Label,
		OpID:        opID(r),
	})
	if err != nil {
		s.writeError(w, r, err)
		return
	}

	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, toCard(card))
}

// getCard reads one card, so a client can fetch the version it is about to
// edit (its updated_at) without downloading the whole board.
func (s *Server) getCard(w http.ResponseWriter, r *http.Request) {
	card, err := s.deps.Cards.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toCard(card))
}

// updateCard is a partial update. With expected_updated_at it is also a
// compare-and-set: a card changed since that version answers 409 conflict
// with the stored card under "current", and nothing is written.
func (s *Server) updateCard(w http.ResponseWriter, r *http.Request) {
	body, err := decode[updateCardRequest](r)
	if err != nil {
		s.writeError(w, r, err)
		return
	}

	card, err := s.deps.Cards.Update(r.Context(), port.UpdateCardCmd{
		ID:                r.PathValue("id"),
		Patch:             body.patch(),
		ExpectedUpdatedAt: body.ExpectedUpdatedAt,
		OpID:              opID(r),
	})
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toCard(card))
}

// appendToCard adds text at the end of the description without replacing it,
// so two clients appending at once both keep their lines.
func (s *Server) appendToCard(w http.ResponseWriter, r *http.Request) {
	body, err := decode[appendCardRequest](r)
	if err != nil {
		s.writeError(w, r, err)
		return
	}

	card, err := s.deps.Cards.AppendDescription(r.Context(), port.AppendCardCmd{
		ID:   r.PathValue("id"),
		Text: body.Text,
		OpID: opID(r),
	})
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toCard(card))
}

func (s *Server) deleteCard(w http.ResponseWriter, r *http.Request) {
	err := s.deps.Cards.Delete(r.Context(), port.DeleteCardCmd{
		ID:   r.PathValue("id"),
		OpID: opID(r),
	})
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// moveCard is the most delicate endpoint in the API. Two things it guarantees
// and the tests pin: a refused move leaves the card exactly where it was, and
// after any accepted move both columns hold positions 0..n-1 with no gaps and
// no ties.
func (s *Server) moveCard(w http.ResponseWriter, r *http.Request) {
	body, err := decode[moveCardRequest](r)
	if err != nil {
		s.writeError(w, r, err)
		return
	}

	card, err := s.deps.Cards.Move(r.Context(), port.MoveCardCmd{
		ID:         r.PathValue("id"),
		ToColumnID: body.ToColumnID,
		ToIndex:    body.ToIndex,
		OpID:       opID(r),
	})
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toCard(card))
}
