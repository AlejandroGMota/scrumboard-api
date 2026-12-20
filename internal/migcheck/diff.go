package migcheck

import (
	"fmt"
	"slices"
)

// Severity says whether a finding fails the check.
type Severity int

const (
	// Warning is printed and does not fail, like Atlas's data-dependent
	// analyzers by default.
	Warning Severity = iota
	// Error fails the check unless the migration allows the code explicitly.
	Error
)

func (s Severity) String() string {
	if s == Error {
		return "error"
	}
	return "warning"
}

// Codes. Where Atlas has a code for the same thing, it is reused, so a reader
// who knows `atlas migrate lint` recognises it. SB1xx are this project's own.
const (
	CodeDropTable      = "DS102" // destructive: a table is gone
	CodeDropColumn     = "DS103" // destructive: a column is gone
	CodeChangeType     = "SB101" // a column changed its declared type
	CodeChangePK       = "SB102" // the primary key changed
	CodeAddUnique      = "MF101" // a UNIQUE index on a table that may hold duplicates
	CodeModUnique      = "MF102" // an existing index became UNIQUE
	CodeAddNotNull     = "MF103" // a new NOT NULL column without a default
	CodeModNotNull     = "LT101" // an existing column became NOT NULL without a default
	CodeDropForeignKey = "CD101" // a foreign key is gone
	CodeChangeFKAction = "SB103" // ON DELETE / ON UPDATE changed
)

var severities = map[string]Severity{
	CodeDropTable:      Error,
	CodeDropColumn:     Error,
	CodeChangeType:     Error,
	CodeChangePK:       Error,
	CodeAddUnique:      Warning,
	CodeModUnique:      Warning,
	CodeAddNotNull:     Warning,
	CodeModNotNull:     Warning,
	CodeDropForeignKey: Warning,
	CodeChangeFKAction: Warning,
}

// Finding is one change worth a human's attention.
type Finding struct {
	Code     string
	Severity Severity
	Table    string
	Text     string
}

func (f Finding) String() string {
	return fmt.Sprintf("%s %s: %s", f.Severity, f.Code, f.Text)
}

func finding(code, table, format string, args ...any) Finding {
	return Finding{Code: code, Severity: severities[code], Table: table, Text: fmt.Sprintf(format, args...)}
}

// Diff lists what a migration did that could lose data or fail on a database
// that already has rows. Additions that cannot hurt (a new table, a nullable
// column, an ordinary index) are not findings.
func Diff(before, after Schema) []Finding {
	var out []Finding
	for _, name := range sortedKeys(before) {
		old := before[name]
		cur, ok := after[name]
		if !ok {
			out = append(out, finding(CodeDropTable, name, "table %q is dropped, with every row in it", name))
			continue
		}
		out = append(out, diffTable(name, old, cur)...)
	}
	return out
}

func diffTable(table string, old, cur Table) []Finding {
	var out []Finding

	pkChanged := false
	for _, col := range sortedKeys(old.Columns) {
		o := old.Columns[col]
		c, ok := cur.Columns[col]
		if !ok {
			out = append(out, finding(CodeDropColumn, table, "column %q.%q is dropped, with its data", table, col))
			if o.PK > 0 {
				pkChanged = true
			}
			continue
		}
		if o.Type != c.Type {
			out = append(out, finding(CodeChangeType, table, "column %q.%q changes type from %s to %s", table, col, orNone(o.Type), orNone(c.Type)))
		}
		if o.PK != c.PK {
			pkChanged = true
		}
		if !o.NotNull && c.NotNull && c.Default == "" {
			out = append(out, finding(CodeModNotNull, table,
				"column %q.%q becomes NOT NULL without a default: fails if any row holds NULL", table, col))
		}
	}
	for _, col := range sortedKeys(cur.Columns) {
		if _, existed := old.Columns[col]; existed {
			continue
		}
		c := cur.Columns[col]
		if c.PK > 0 {
			pkChanged = true
		}
		if c.NotNull && c.Default == "" && c.PK == 0 {
			out = append(out, finding(CodeAddNotNull, table,
				"new column %q.%q is NOT NULL without a default: fails if the table has rows", table, col))
		}
	}
	if pkChanged {
		out = append(out, finding(CodeChangePK, table, "the primary key of %q changes", table))
	}

	for _, key := range sortedKeys(cur.Indexes) {
		c := cur.Indexes[key]
		o, existed := old.Indexes[key]
		switch {
		case !existed && c.Unique && c.Columns != nil && !pkIndex(key):
			out = append(out, finding(CodeAddUnique, table,
				"new UNIQUE index %s on %q: fails if the table already holds duplicates", key, table))
		case existed && !o.Unique && c.Unique:
			out = append(out, finding(CodeModUnique, table,
				"index %s on %q becomes UNIQUE: fails if the table already holds duplicates", key, table))
		case existed && !slices.Equal(o.Columns, c.Columns) && c.Unique:
			out = append(out, finding(CodeModUnique, table,
				"UNIQUE index %s on %q changes columns: fails if the new set holds duplicates", key, table))
		}
	}

	for _, key := range sortedKeys(old.ForeignKeys) {
		o := old.ForeignKeys[key]
		c, ok := cur.ForeignKeys[key]
		if !ok {
			out = append(out, finding(CodeDropForeignKey, table, "foreign key %s on %q is dropped", key, table))
			continue
		}
		if o != c {
			out = append(out, finding(CodeChangeFKAction, table,
				"foreign key %s on %q changes ON UPDATE/ON DELETE from %s/%s to %s/%s",
				key, table, o.OnUpdate, o.OnDelete, c.OnUpdate, c.OnDelete))
		}
	}
	return out
}

// pkIndex reports whether the index is the one SQLite makes for a PRIMARY
// KEY, which CodeChangePK already covers.
func pkIndex(key string) bool { return len(key) > 3 && key[:3] == "pk(" }

func orNone(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}

// Same lists every difference between two schemas, for the drift check. Unlike
// Diff it is symmetric and reports additions too: schema.sql and the replayed
// migrations must agree exactly.
func Same(want, got Schema) []string {
	var out []string
	for _, name := range sortedKeys(want) {
		w := want[name]
		g, ok := got[name]
		if !ok {
			out = append(out, fmt.Sprintf("table %q: in schema.sql, missing from migrations", name))
			continue
		}
		for _, col := range sortedKeys(w.Columns) {
			gc, ok := g.Columns[col]
			switch {
			case !ok:
				out = append(out, fmt.Sprintf("column %q.%q: in schema.sql, missing from migrations", name, col))
			case gc != w.Columns[col]:
				out = append(out, fmt.Sprintf("column %q.%q: schema.sql has %+v, migrations give %+v", name, col, w.Columns[col], gc))
			}
		}
		for _, col := range sortedKeys(g.Columns) {
			if _, ok := w.Columns[col]; !ok {
				out = append(out, fmt.Sprintf("column %q.%q: in migrations, missing from schema.sql", name, col))
			}
		}
		for _, key := range sortedKeys(w.Indexes) {
			gi, ok := g.Indexes[key]
			switch {
			case !ok:
				out = append(out, fmt.Sprintf("index %s on %q: in schema.sql, missing from migrations", key, name))
			case gi.Unique != w.Indexes[key].Unique || gi.Partial != w.Indexes[key].Partial || !slices.Equal(gi.Columns, w.Indexes[key].Columns):
				out = append(out, fmt.Sprintf("index %s on %q: schema.sql has %+v, migrations give %+v", key, name, w.Indexes[key], gi))
			}
		}
		for _, key := range sortedKeys(g.Indexes) {
			if _, ok := w.Indexes[key]; !ok {
				out = append(out, fmt.Sprintf("index %s on %q: in migrations, missing from schema.sql", key, name))
			}
		}
		for _, key := range sortedKeys(w.ForeignKeys) {
			gf, ok := g.ForeignKeys[key]
			switch {
			case !ok:
				out = append(out, fmt.Sprintf("foreign key %s on %q: in schema.sql, missing from migrations", key, name))
			case gf != w.ForeignKeys[key]:
				out = append(out, fmt.Sprintf("foreign key %s on %q: schema.sql has %+v, migrations give %+v", key, name, w.ForeignKeys[key], gf))
			}
		}
		for _, key := range sortedKeys(g.ForeignKeys) {
			if _, ok := w.ForeignKeys[key]; !ok {
				out = append(out, fmt.Sprintf("foreign key %s on %q: in migrations, missing from schema.sql", key, name))
			}
		}
	}
	for _, name := range sortedKeys(got) {
		if _, ok := want[name]; !ok {
			out = append(out, fmt.Sprintf("table %q: in migrations, missing from schema.sql", name))
		}
	}
	return out
}
