package migcheck_test

import (
	"context"
	"strings"
	"testing"

	"github.com/alejandrogmota/scrumboard-api/internal/migcheck"
)

const base = `
CREATE TABLE boards (
  id   TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  note TEXT
);
CREATE TABLE cards (
  id       TEXT PRIMARY KEY,
  board_id TEXT NOT NULL REFERENCES boards (id) ON DELETE CASCADE,
  title    TEXT NOT NULL,
  code     TEXT
);
CREATE INDEX idx_cards_board ON cards (board_id);
`

func lint(t *testing.T, next string) migcheck.Result {
	t.Helper()
	results, err := migcheck.Lint(context.Background(), []migcheck.Migration{
		{Name: "001_base.sql", Body: base},
		{Name: "002_next.sql", Body: next},
	})
	if err != nil {
		t.Fatalf("linting: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("%d results, want 2", len(results))
	}
	if !results[0].OK() {
		t.Fatalf("the base migration should pass: %v", results[0].Problems)
	}
	return results[1]
}

func codes(fs []migcheck.Finding) []string {
	var out []string
	for _, f := range fs {
		out = append(out, f.Code)
	}
	return out
}

func hasCode(fs []migcheck.Finding, code string) bool {
	for _, f := range fs {
		if f.Code == code {
			return true
		}
	}
	return false
}

func TestLintPassesAdditiveChanges(t *testing.T) {
	r := lint(t, `
ALTER TABLE cards ADD COLUMN label TEXT NOT NULL DEFAULT '';
ALTER TABLE cards ADD COLUMN due TEXT;
CREATE TABLE tags (id TEXT PRIMARY KEY, name TEXT NOT NULL);
CREATE INDEX idx_cards_title ON cards (title);
`)
	if !r.OK() || len(r.Findings) != 0 {
		t.Errorf("additive migration: problems %v, findings %v", r.Problems, codes(r.Findings))
	}
}

func TestLintFailsDestructiveChanges(t *testing.T) {
	tests := []struct {
		name string
		sql  string
		code string
	}{
		{"drop table", `DROP TABLE cards;`, migcheck.CodeDropTable},
		{"drop column", `ALTER TABLE boards DROP COLUMN note;`, migcheck.CodeDropColumn},
		{"rename column", `ALTER TABLE boards RENAME COLUMN note TO notes;`, migcheck.CodeDropColumn},
		// The way Atlas writes most changes for SQLite: build a new table, copy,
		// drop the old one and rename. The statements look like a DROP TABLE;
		// the result is a type change, and that is what is reported.
		{"type change through a rebuild", `
PRAGMA defer_foreign_keys = on;
CREATE TABLE new_cards (
  id       TEXT PRIMARY KEY,
  board_id TEXT NOT NULL REFERENCES boards (id) ON DELETE CASCADE,
  title    TEXT NOT NULL,
  code     INTEGER
);
INSERT INTO new_cards (id, board_id, title, code) SELECT id, board_id, title, code FROM cards;
DROP TABLE cards;
ALTER TABLE new_cards RENAME TO cards;
CREATE INDEX idx_cards_board ON cards (board_id);
`, migcheck.CodeChangeType},
		{"primary key change through a rebuild", `
CREATE TABLE new_boards (id TEXT NOT NULL, name TEXT NOT NULL, note TEXT, PRIMARY KEY (id, name));
INSERT INTO new_boards SELECT id, name, note FROM boards;
DROP TABLE boards;
ALTER TABLE new_boards RENAME TO boards;
`, migcheck.CodeChangePK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := lint(t, tt.sql)
			if r.OK() {
				t.Fatalf("passed; findings %v", codes(r.Findings))
			}
			if !hasCode(r.Findings, tt.code) {
				t.Errorf("findings %v, want %s among them", codes(r.Findings), tt.code)
			}
			if !strings.Contains(strings.Join(r.Problems, "\n"), "migcheck:allow "+tt.code) {
				t.Errorf("the problem should say how to allow it: %v", r.Problems)
			}
		})
	}
}

func TestLintPassesARebuildThatKeepsEverything(t *testing.T) {
	r := lint(t, `
CREATE TABLE new_cards (
  id       TEXT PRIMARY KEY,
  board_id TEXT NOT NULL REFERENCES boards (id) ON DELETE CASCADE,
  title    TEXT NOT NULL,
  code     TEXT
);
INSERT INTO new_cards SELECT id, board_id, title, code FROM cards;
DROP TABLE cards;
ALTER TABLE new_cards RENAME TO cards;
CREATE INDEX idx_cards_board ON cards (board_id);
`)
	if !r.OK() || len(r.Findings) != 0 {
		t.Errorf("problems %v, findings %v", r.Problems, codes(r.Findings))
	}
}

func TestMarkerAllowsOnlyWhatItNames(t *testing.T) {
	r := lint(t, `
-- migcheck:allow DS103 the note column was never shown; copied into cards first
ALTER TABLE boards DROP COLUMN note;
`)
	if !r.OK() {
		t.Fatalf("allowed drop should pass: %v", r.Problems)
	}
	if len(r.Allowed) != 1 || r.Allowed[0].Code != migcheck.CodeDropColumn {
		t.Errorf("allowed %v, want DS103", codes(r.Allowed))
	}

	r = lint(t, `
-- migcheck:allow DS103 reason
DROP TABLE cards;
`)
	if r.OK() {
		t.Error("DS103 must not allow a DS102")
	}
	if !strings.Contains(strings.Join(r.Notes, "\n"), "allows DS103, but this migration does not do it") {
		t.Errorf("an unused marker should be noted: %v", r.Notes)
	}
}

func TestMarkerNeedsAReason(t *testing.T) {
	r := lint(t, `
-- migcheck:allow DS103
ALTER TABLE boards DROP COLUMN note;
`)
	if r.OK() {
		t.Fatal("a marker without a reason must not allow anything")
	}
	if !strings.Contains(strings.Join(r.Problems, "\n"), "has no reason") {
		t.Errorf("problems %v", r.Problems)
	}
}

func TestLintWarnsOnDataDependentChanges(t *testing.T) {
	tests := []struct {
		name string
		sql  string
		code string
	}{
		{"unique index on an existing table", `CREATE UNIQUE INDEX idx_cards_title ON cards (title);`, migcheck.CodeAddUnique},
		{"nullable column becomes NOT NULL", `
CREATE TABLE new_cards (
  id       TEXT PRIMARY KEY,
  board_id TEXT NOT NULL REFERENCES boards (id) ON DELETE CASCADE,
  title    TEXT NOT NULL,
  code     TEXT NOT NULL
);
INSERT INTO new_cards SELECT id, board_id, title, code FROM cards;
DROP TABLE cards;
ALTER TABLE new_cards RENAME TO cards;
CREATE INDEX idx_cards_board ON cards (board_id);
`, migcheck.CodeModNotNull},
		{"foreign key action changes", `
CREATE TABLE new_cards (
  id       TEXT PRIMARY KEY,
  board_id TEXT NOT NULL REFERENCES boards (id) ON DELETE RESTRICT,
  title    TEXT NOT NULL,
  code     TEXT
);
INSERT INTO new_cards SELECT id, board_id, title, code FROM cards;
DROP TABLE cards;
ALTER TABLE new_cards RENAME TO cards;
CREATE INDEX idx_cards_board ON cards (board_id);
`, migcheck.CodeChangeFKAction},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := lint(t, tt.sql)
			if !r.OK() {
				t.Errorf("a warning must not fail: %v", r.Problems)
			}
			if !hasCode(r.Findings, tt.code) {
				t.Errorf("findings %v, want %s", codes(r.Findings), tt.code)
			}
		})
	}
}

func TestLintReportsAMigrationThatDoesNotApply(t *testing.T) {
	r := lint(t, `ALTER TABLE nope ADD COLUMN x TEXT;`)
	if r.OK() || !strings.Contains(strings.Join(r.Problems, "\n"), "does not apply") {
		t.Errorf("problems %v", r.Problems)
	}
}

func TestDriftFindsAnEditNotTurnedIntoAMigration(t *testing.T) {
	ctx := context.Background()
	migs := []migcheck.Migration{{Name: "001_base.sql", Body: base}}

	same, err := migcheck.Drift(ctx, migs, base)
	if err != nil || len(same) != 0 {
		t.Fatalf("identical schema: %v %v", same, err)
	}

	edited := strings.Replace(base, "  code     TEXT\n", "  code     TEXT,\n  due      TEXT\n", 1)
	diffs, err := migcheck.Drift(ctx, migs, edited)
	if err != nil {
		t.Fatalf("comparing: %v", err)
	}
	if len(diffs) != 1 || !strings.Contains(diffs[0], `"cards"."due"`) {
		t.Errorf("diffs %v, want one about cards.due", diffs)
	}

	withIndex := base + "CREATE INDEX idx_cards_title ON cards (title);\n"
	diffs, err = migcheck.Drift(ctx, migs, withIndex)
	if err != nil {
		t.Fatalf("comparing: %v", err)
	}
	if len(diffs) != 1 || !strings.Contains(diffs[0], "idx_cards_title") {
		t.Errorf("diffs %v, want one about idx_cards_title", diffs)
	}
}

func TestCheckSum(t *testing.T) {
	migs := []migcheck.Migration{
		{Name: "001_a.sql", Body: "CREATE TABLE a (id TEXT);\n"},
		{Name: "002_b.sql", Body: "CREATE TABLE b (id TEXT);\n"},
	}
	sum, err := migcheck.SumFile(migs)
	if err != nil {
		t.Fatalf("sum: %v", err)
	}
	if err := migcheck.CheckSum(sum, migs); err != nil {
		t.Errorf("own sum rejected: %v", err)
	}

	edited := []migcheck.Migration{migs[0], {Name: "002_b.sql", Body: "CREATE TABLE b (id INTEGER);\n"}}
	if err := migcheck.CheckSum(sum, edited); err == nil || !strings.Contains(err.Error(), "002_b.sql") {
		t.Errorf("edited file: %v", err)
	}

	added := append(append([]migcheck.Migration(nil), migs...), migcheck.Migration{Name: "003_c.sql", Body: "SELECT 1;\n"})
	if err := migcheck.CheckSum(sum, added); err == nil || !strings.Contains(err.Error(), "missing \"003_c.sql\"") {
		t.Errorf("added file: %v", err)
	}

	if err := migcheck.CheckSum(sum, migs[:1]); err == nil || !strings.Contains(err.Error(), "002_b.sql") {
		t.Errorf("removed file: %v", err)
	}
}
