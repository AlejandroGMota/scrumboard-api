package migcheck_test

import (
	"context"
	"database/sql"
	"io/fs"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/alejandrogmota/scrumboard-api/internal/adapter/out/sqlite"
	"github.com/alejandrogmota/scrumboard-api/internal/migcheck"
	"github.com/alejandrogmota/scrumboard-api/migrations"
	"github.com/google/go-cmp/cmp"
)

// These four tests run the checks against this repository's own migrations,
// so `go test ./...` (and therefore the test job in CI) already enforces
// them. `make migrate-check` runs just these, verbosely.

func repoMigrations(t *testing.T) []migcheck.Migration {
	t.Helper()
	entries, err := fs.ReadDir(migrations.FS, ".")
	if err != nil {
		t.Fatalf("reading embedded migrations: %v", err)
	}
	var out []migcheck.Migration
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		b, err := migrations.FS.ReadFile(e.Name())
		if err != nil {
			t.Fatalf("reading %s: %v", e.Name(), err)
		}
		out = append(out, migcheck.Migration{Name: e.Name(), Body: string(b)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	if len(out) == 0 {
		t.Fatal("no migrations embedded")
	}
	return out
}

// readRepoFile reads a file relative to the repository root. go test runs in
// the package directory, two levels down.
func readRepoFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile("../../" + path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	return string(b)
}

func TestRepoMigrationsLint(t *testing.T) {
	results, err := migcheck.Lint(context.Background(), repoMigrations(t))
	if err != nil {
		t.Fatalf("linting: %v", err)
	}
	for _, r := range results {
		for _, n := range r.Notes {
			t.Logf("%s: %s", r.Migration, n)
		}
		for _, a := range r.Allowed {
			t.Logf("%s: allowed by its marker: %s", r.Migration, a)
		}
		for _, p := range r.Problems {
			t.Errorf("%s: %s", r.Migration, p)
		}
	}
}

func TestRepoSchemaMatchesMigrations(t *testing.T) {
	diffs, err := migcheck.Drift(context.Background(), repoMigrations(t), readRepoFile(t, "schema.sql"))
	if err != nil {
		t.Fatalf("comparing: %v", err)
	}
	for _, d := range diffs {
		t.Errorf("schema.sql and migrations/ have drifted: %s (run make migrate-new name=...)", d)
	}
}

func TestRepoAtlasSumIsCurrent(t *testing.T) {
	if err := migcheck.CheckSum(readRepoFile(t, "migrations/atlas.sum"), repoMigrations(t)); err != nil {
		t.Error(err)
	}
}

// The checks replay migrations their own way (one Exec per file). This pins
// that the result is the schema the API's real runner builds, statement by
// statement, so a passing check says something about production.
func TestReplayMatchesTheAPIRunner(t *testing.T) {
	ctx := context.Background()

	db, err := sql.Open("sqlite", sqlite.DSN(t.TempDir()+"/runner.db"))
	if err != nil {
		t.Fatalf("opening: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	if err := sqlite.Migrate(ctx, db); err != nil {
		t.Fatalf("migrating with the API runner: %v", err)
	}
	want, err := migcheck.Snapshot(ctx, db)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}

	got, err := migcheck.Replay(ctx, repoMigrations(t))
	if err != nil {
		t.Fatalf("replaying: %v", err)
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("replay differs from the API runner (-runner +replay):\n%s", diff)
	}
}
