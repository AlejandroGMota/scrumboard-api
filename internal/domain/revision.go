package domain

import (
	"fmt"
	"strings"
	"time"
)

// RevisionOp says which kind of write produced a version of a card.
type RevisionOp string

const (
	RevCreate RevisionOp = "create"
	RevUpdate RevisionOp = "update"
	RevAppend RevisionOp = "append"
	RevEdit   RevisionOp = "edit"
	RevRevert RevisionOp = "revert"
	// RevSync is any write that arrived through the offline queue, whatever
	// the operation was: what matters when reading the history is that it was
	// made on a phone without signal and applied later.
	RevSync RevisionOp = "sync"
	// RevImport is the first version of a card that existed before the
	// history did. The migration that creates the table writes one per card,
	// so the first edit after it can still be reverted.
	RevImport RevisionOp = "import"
)

// UnknownAuthor is recorded when the request did not say who it came from.
// There are no per-client tokens yet, so for now this is most writes from
// the browser.
const UnknownAuthor = "desconocido"

// CardRevision is one stored version of a card's text. Every write to a card
// adds one; reverting adds one more instead of deleting any, so the history
// only grows.
type CardRevision struct {
	CardID      string
	Version     int
	Title       string
	Description string
	Label       string
	Author      string
	Op          RevisionOp
	At          time.Time
}

// RevisionOf captures the card as it is now.
func RevisionOf(c *Card, op RevisionOp, author string, at time.Time) *CardRevision {
	if author == "" {
		author = UnknownAuthor
	}
	return &CardRevision{
		CardID:      c.ID,
		Title:       c.Title,
		Description: c.Description,
		Label:       c.Label,
		Author:      author,
		Op:          op,
		At:          at,
	}
}

// TextEdit replaces one exact piece of text with another. NewText empty
// deletes OldText.
type TextEdit struct {
	OldText string
	NewText string
}

// EditConflictError is a list of edits that could not be applied as written:
// one old_text was not in the description, or was there more than once. It
// carries the stored card so the caller can rebuild its edit against what is
// there now, and it is an ErrConflict for everyone who does not care.
type EditConflictError struct {
	Index   int    // which edit, counted from 1
	Reason  string // "not_found" or "ambiguous"
	Count   int    // how many times old_text appeared
	Current *Card
}

func (e *EditConflictError) Error() string {
	switch e.Reason {
	case "not_found":
		return fmt.Sprintf("edit %d: old_text is not in the description; read the card again and retry", e.Index)
	default:
		return fmt.Sprintf("edit %d: old_text appears %d times; include more of the surrounding text so it appears once", e.Index, e.Count)
	}
}

func (e *EditConflictError) Unwrap() error { return ErrConflict }

// ApplyEdits applies edits to text in order, each against the text as the
// previous ones left it. Every old_text must appear exactly once at the
// moment it is applied: matching by text rather than by line number is what
// lets two callers change different parts of the same description, because a
// line added above by someone else does not move what another edit points at.
//
// It is all or nothing: on the first edit that does not match, the original
// text is untouched and the error says which edit and why.
func ApplyEdits(text string, edits []TextEdit) (string, error) {
	if len(edits) == 0 {
		return "", Invalid("edits", "must not be empty")
	}
	out := text
	for i, e := range edits {
		if e.OldText == "" {
			return "", Invalid("edits", fmt.Sprintf("edit %d: old_text must not be empty", i+1))
		}
		n := strings.Count(out, e.OldText)
		if n == 0 {
			// The same text with the other line-break style is the same text
			e = withLineEndingsOf(out, e)
			n = strings.Count(out, e.OldText)
		}
		switch n {
		case 0:
			return "", &EditConflictError{Index: i + 1, Reason: "not_found"}
		case 1:
			out = strings.Replace(out, e.OldText, e.NewText, 1)
		default:
			return "", &EditConflictError{Index: i + 1, Reason: "ambiguous", Count: n}
		}
	}
	return out, nil
}

// withLineEndingsOf rewrites an edit's line breaks to the style of text, when
// text uses only one style: LF everywhere, or CRLF everywhere. A caller on
// Windows, or one that copied old_text from a form post, sends CRLF where the
// card has LF (or the other way round), and those bytes are not what it meant
// to match. With mixed line breaks in text there is no single style to follow,
// so the edit is returned as it came.
func withLineEndingsOf(text string, e TextEdit) TextEdit {
	toLF := func(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }
	toCRLF := func(s string) string { return strings.ReplaceAll(toLF(s), "\n", "\r\n") }
	lfOnly := !strings.Contains(text, "\r")
	crlfOnly := strings.Contains(text, "\r\n") && strings.Count(text, "\n") == strings.Count(text, "\r\n")
	switch {
	case lfOnly && strings.Contains(e.OldText, "\r\n"):
		return TextEdit{OldText: toLF(e.OldText), NewText: toLF(e.NewText)}
	case crlfOnly && strings.Contains(e.OldText, "\n"):
		return TextEdit{OldText: toCRLF(e.OldText), NewText: toCRLF(e.NewText)}
	}
	return e
}
