package migcheck

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"strings"

	_ "modernc.org/sqlite" // the same driver the API uses
)

// Migration is one versioned file: its name (as in migrations/) and its SQL.
type Migration struct {
	Name string
	Body string
}

// Result is what one migration did, judged against the one before it.
type Result struct {
	Migration string
	Findings  []Finding
	// Allowed are the error findings the file allows explicitly.
	Allowed []Finding
	// Problems are reasons the check fails for this file: errors it does not
	// allow, a marker without a reason, or a migration that does not apply.
	Problems []string
	// Notes are things worth printing that do not fail: warnings, and
	// markers that allow something the file does not do.
	Notes []string
}

// OK reports whether the migration passes.
func (r Result) OK() bool { return len(r.Problems) == 0 }

// allowRE matches an explicit permission in a migration:
//
//	-- migcheck:allow DS103 the column was never read; data copied to notes
//	-- migcheck:allow DS103,SB101 reason…
//
// The reason is required: it is what a reviewer reads in a year.
var allowRE = regexp.MustCompile(`(?m)^[ \t]*--[ \t]*migcheck:allow[ \t]+([A-Z]{2}[0-9]{3}(?:,[A-Z]{2}[0-9]{3})*)[ \t]*(.*)$`)

// markers returns the codes the file allows, and a problem for every marker
// written without a reason.
func markers(body string) (map[string]bool, []string) {
	allowed := map[string]bool{}
	var problems []string
	for _, m := range allowRE.FindAllStringSubmatch(body, -1) {
		reason := strings.TrimSpace(m[2])
		if reason == "" {
			problems = append(problems, fmt.Sprintf("marker %q has no reason after the codes", strings.TrimSpace(m[0])))
			continue
		}
		for _, code := range strings.Split(m[1], ",") {
			allowed[code] = true
		}
	}
	return allowed, problems
}

// OpenScratch opens an empty in-memory database with the pragmas the API
// enforces that matter to a migration (foreign keys on). One connection: an
// in-memory database lives and dies with its connection.
func OpenScratch() (*sql.DB, error) {
	db, err := sql.Open("sqlite", "file::memory:?_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

// apply runs one migration inside a transaction, the way the API's runner
// does at startup.
func apply(ctx context.Context, db *sql.DB, m Migration) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no-op once committed
	if _, err := tx.ExecContext(ctx, m.Body); err != nil {
		return err
	}
	return tx.Commit()
}

// Lint applies the migrations in order to an empty database and judges each
// one by the schema before and after it. Every migration is checked, not only
// the newest: a file is allowed to change only through its marker, so an old
// file that passed keeps passing.
func Lint(ctx context.Context, migs []Migration) ([]Result, error) {
	db, err := OpenScratch()
	if err != nil {
		return nil, err
	}
	defer db.Close()

	before, err := Snapshot(ctx, db)
	if err != nil {
		return nil, err
	}

	out := make([]Result, 0, len(migs))
	for _, m := range migs {
		r := Result{Migration: m.Name}
		allowed, problems := markers(m.Body)
		r.Problems = append(r.Problems, problems...)

		if err := apply(ctx, db, m); err != nil {
			r.Problems = append(r.Problems, fmt.Sprintf("does not apply to the schema before it: %v", err))
			out = append(out, r)
			return out, nil // the ones after it cannot be judged
		}
		after, err := Snapshot(ctx, db)
		if err != nil {
			return nil, err
		}

		used := map[string]bool{}
		for _, f := range Diff(before, after) {
			r.Findings = append(r.Findings, f)
			switch {
			case f.Severity == Error && allowed[f.Code]:
				used[f.Code] = true
				r.Allowed = append(r.Allowed, f)
			case f.Severity == Error:
				r.Problems = append(r.Problems,
					f.String()+fmt.Sprintf(` (if it is intended, add "-- migcheck:allow %s <reason>" to the file)`, f.Code))
			default:
				used[f.Code] = used[f.Code] || allowed[f.Code]
				r.Notes = append(r.Notes, f.String())
			}
		}
		for code := range allowed {
			if !used[code] {
				r.Notes = append(r.Notes, fmt.Sprintf("marker allows %s, but this migration does not do it", code))
			}
		}
		out = append(out, r)
		before = after
	}
	return out, nil
}

// Replay applies every migration to an empty database and returns the schema
// it ends with.
func Replay(ctx context.Context, migs []Migration) (Schema, error) {
	db, err := OpenScratch()
	if err != nil {
		return nil, err
	}
	defer db.Close()
	for _, m := range migs {
		if err := apply(ctx, db, m); err != nil {
			return nil, fmt.Errorf("migration %s: %w", m.Name, err)
		}
	}
	return Snapshot(ctx, db)
}

// FromSQL builds a database from a whole schema file, such as schema.sql,
// and returns its schema.
func FromSQL(ctx context.Context, schemaSQL string) (Schema, error) {
	db, err := OpenScratch()
	if err != nil {
		return nil, err
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, schemaSQL); err != nil {
		return nil, fmt.Errorf("applying the schema file: %w", err)
	}
	return Snapshot(ctx, db)
}

// Drift lists every difference between schema.sql and the replayed
// migrations. Empty means they agree.
func Drift(ctx context.Context, migs []Migration, schemaSQL string) ([]string, error) {
	want, err := FromSQL(ctx, schemaSQL)
	if err != nil {
		return nil, err
	}
	got, err := Replay(ctx, migs)
	if err != nil {
		return nil, err
	}
	return Same(want, got), nil
}
