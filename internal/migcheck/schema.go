// Package migcheck checks the versioned migrations without Atlas.
//
// It is the plan B for `atlas migrate lint`, whose free binary is pinned to
// v0.37.0 and will stop being downloadable (see the migrations job in
// .github/workflows/ci.yml). Nothing here parses SQL: every migration is
// applied to a scratch SQLite database, and the schema SQLite reports before
// and after each one is compared. That is what makes it robust to the
// rebuild-through-a-temporary-table dance SQLite needs for most ALTERs: the
// result is judged, not the statements.
//
// Three checks, each one replacing an Atlas command:
//
//   - Lint:      a migration that drops a table or a column, changes a
//     column's type or the primary key fails unless the file says
//     so explicitly (`atlas migrate lint`).
//   - Drift:     replaying migrations/ gives the same schema as schema.sql
//     (`make schema-check`).
//   - Checksum:  atlas.sum matches the files, so an edited migration that was
//     already applied somewhere is caught (`atlas migrate lint`
//     also verifies it).
package migcheck

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
)

// Schema is what SQLite reports about every user table, keyed by table name.
type Schema map[string]Table

// Table is one table's columns, indexes and foreign keys.
type Table struct {
	Columns map[string]Column
	// Indexes is keyed by name for indexes written in the schema, and by
	// origin and columns for the ones SQLite creates itself (PRIMARY KEY and
	// UNIQUE), whose generated names change when a table is rebuilt.
	Indexes map[string]Index
	// ForeignKeys is keyed by "cols->table(cols)".
	ForeignKeys map[string]ForeignKey
}

// Column is one row of PRAGMA table_info, normalised.
type Column struct {
	Type    string // upper case, as declared
	NotNull bool
	Default string // as SQLite stores it; "" when there is none
	PK      int    // position in the primary key, 0 when not part of it
}

// Index is one row of PRAGMA index_list plus its columns.
type Index struct {
	Unique  bool
	Partial bool
	Columns []string
}

// ForeignKey keeps the actions, which are what a rebuild can lose silently.
type ForeignKey struct {
	OnUpdate string
	OnDelete string
}

// ignoredTables are bookkeeping, not schema: the migration runner's own table.
var ignoredTables = map[string]bool{"schema_migrations": true}

// Snapshot reads the schema of every user table in db.
func Snapshot(ctx context.Context, db *sql.DB) (Schema, error) {
	names, err := queryStrings(ctx, db,
		`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("listing tables: %w", err)
	}

	out := Schema{}
	for _, name := range names {
		if ignoredTables[name] {
			continue
		}
		t, err := snapshotTable(ctx, db, name)
		if err != nil {
			return nil, fmt.Errorf("reading table %s: %w", name, err)
		}
		out[name] = t
	}
	return out, nil
}

func snapshotTable(ctx context.Context, db *sql.DB, name string) (Table, error) {
	t := Table{
		Columns:     map[string]Column{},
		Indexes:     map[string]Index{},
		ForeignKeys: map[string]ForeignKey{},
	}

	rows, err := db.QueryContext(ctx, `SELECT name, type, "notnull", dflt_value, pk FROM pragma_table_info(?)`, name)
	if err != nil {
		return t, err
	}
	for rows.Next() {
		var (
			col     string
			typ     string
			notNull int
			dflt    sql.NullString
			pk      int
		)
		if err := rows.Scan(&col, &typ, &notNull, &dflt, &pk); err != nil {
			rows.Close()
			return t, err
		}
		t.Columns[col] = Column{
			Type:    strings.ToUpper(strings.TrimSpace(typ)),
			NotNull: notNull == 1,
			Default: strings.TrimSpace(dflt.String),
			PK:      pk,
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return t, err
	}

	type indexRow struct {
		name    string
		unique  bool
		origin  string
		partial bool
	}
	var idx []indexRow
	rows, err = db.QueryContext(ctx, `SELECT name, "unique", origin, partial FROM pragma_index_list(?)`, name)
	if err != nil {
		return t, err
	}
	for rows.Next() {
		var (
			r       indexRow
			unique  int
			partial int
		)
		if err := rows.Scan(&r.name, &unique, &r.origin, &partial); err != nil {
			rows.Close()
			return t, err
		}
		r.unique, r.partial = unique == 1, partial == 1
		idx = append(idx, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return t, err
	}
	for _, r := range idx {
		cols, err := queryStrings(ctx, db, `SELECT name FROM pragma_index_info(?) ORDER BY seqno`, r.name)
		if err != nil {
			return t, err
		}
		key := r.name
		if r.origin != "c" { // "pk" or "u": SQLite named it, the name is not stable
			key = r.origin + "(" + strings.Join(cols, ",") + ")"
		}
		t.Indexes[key] = Index{Unique: r.unique, Partial: r.partial, Columns: cols}
	}

	rows, err = db.QueryContext(ctx,
		`SELECT id, "table", "from", COALESCE("to", ''), on_update, on_delete FROM pragma_foreign_key_list(?) ORDER BY id, seq`, name)
	if err != nil {
		return t, err
	}
	type fkPart struct {
		table, from, to, onUpdate, onDelete string
	}
	parts := map[int][]fkPart{}
	var ids []int
	for rows.Next() {
		var (
			id int
			p  fkPart
		)
		if err := rows.Scan(&id, &p.table, &p.from, &p.to, &p.onUpdate, &p.onDelete); err != nil {
			rows.Close()
			return t, err
		}
		if _, seen := parts[id]; !seen {
			ids = append(ids, id)
		}
		parts[id] = append(parts[id], p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return t, err
	}
	for _, id := range ids {
		ps := parts[id]
		var from, to []string
		for _, p := range ps {
			from = append(from, p.from)
			to = append(to, p.to)
		}
		key := strings.Join(from, ",") + "->" + ps[0].table + "(" + strings.Join(to, ",") + ")"
		t.ForeignKeys[key] = ForeignKey{OnUpdate: ps[0].onUpdate, OnDelete: ps[0].onDelete}
	}
	return t, nil
}

func queryStrings(ctx context.Context, db *sql.DB, q string, args ...any) ([]string, error) {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
