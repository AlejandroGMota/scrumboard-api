package domain_test

import (
	"errors"
	"testing"

	"github.com/alejandrogmota/scrumboard-api/internal/domain"
)

// A client on Windows, or one that copied the text out of a textarea form
// post, can send old_text with CRLF line breaks while the card was stored
// with LF, or the other way round. The line breaks are not what the caller
// means to match, so the edit must still land, and keep the card's own
// line-break style.
func TestApplyEditsLineEndings(t *testing.T) {
	tests := []struct {
		name string
		text string
		edit domain.TextEdit
		want string
	}{
		{
			name: "CRLF edit on an LF card",
			text: "QUÉ HACER\n- [ ] uno\n- [ ] dos\n",
			edit: domain.TextEdit{OldText: "- [ ] uno\r\n- [ ] dos", NewText: "- [x] uno\r\n- [ ] dos"},
			want: "QUÉ HACER\n- [x] uno\n- [ ] dos\n",
		},
		{
			name: "LF edit on a CRLF card",
			text: "QUÉ HACER\r\n- [ ] uno\r\n- [ ] dos\r\n",
			edit: domain.TextEdit{OldText: "- [ ] uno\n- [ ] dos", NewText: "- [x] uno\n- [ ] dos"},
			want: "QUÉ HACER\r\n- [x] uno\r\n- [ ] dos\r\n",
		},
		{
			name: "same line endings are untouched",
			text: "a\nb\n",
			edit: domain.TextEdit{OldText: "a\nb", NewText: "a\r\nb"},
			want: "a\r\nb\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := domain.ApplyEdits(tt.text, []domain.TextEdit{tt.edit})
			if err != nil {
				t.Fatalf("ApplyEdits: %v", err)
			}
			if got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

// Text that is really not there is still a conflict, CRLF or not.
func TestApplyEditsLineEndingsStillConflicts(t *testing.T) {
	_, err := domain.ApplyEdits("uno\ndos\n", []domain.TextEdit{{OldText: "uno\r\ntres", NewText: "x"}})
	var conflict *domain.EditConflictError
	if !errors.As(err, &conflict) || conflict.Reason != "not_found" {
		t.Fatalf("want not_found conflict, got %v", err)
	}
}
