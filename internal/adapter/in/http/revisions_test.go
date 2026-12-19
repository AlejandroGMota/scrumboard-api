package http_test

import (
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alejandrogmota/scrumboard-api/internal/testutil"
)

// Editing by exact text and the history behind it. Two sessions editing
// different parts of one card must both keep their change; two touching the
// same text must not erase each other; and every write must leave a version
// that can be brought back.

type revisionBody struct {
	Version     int     `json:"version"`
	Author      string  `json:"author"`
	Op          string  `json:"op"`
	Title       string  `json:"title"`
	Description *string `json:"description"`
}

func edits(pairs ...string) map[string]any {
	out := []map[string]string{}
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, map[string]string{"old_text": pairs[i], "new_text": pairs[i+1]})
	}
	return map[string]any{"edits": out}
}

func setDescription(t *testing.T, env *testutil.Env, id, desc string) {
	t.Helper()
	env.Clock.Advance(time.Second)
	env.Client.PATCH("/api/cards/"+id, map[string]any{"description": desc}).ExpectStatus(http.StatusOK)
}

func history(t *testing.T, env *testutil.Env, id string) []revisionBody {
	t.Helper()
	var out []revisionBody
	env.Client.GET("/api/cards/" + id + "/revisions").ExpectStatus(http.StatusOK).JSON(&out)
	return out
}

func ops(revs []revisionBody) []string {
	out := make([]string, len(revs))
	for i, r := range revs {
		out[i] = r.Op
	}
	return out
}

func TestEditCard(t *testing.T) {
	t.Parallel()

	t.Run("replaces exact text and keeps the rest", func(t *testing.T) {
		t.Parallel()

		env := testutil.NewEnv(t)
		board := env.SeedBoard(t)
		id := env.SeedCard(t, board.Todo, "Notes")
		setDescription(t, env, id, "uno\ndos\ntres")

		var c cardBody
		env.Client.POST("/api/cards/"+id+"/edits", edits("dos", "DOS")).ExpectStatus(http.StatusOK).JSON(&c)
		if c.Description != "uno\nDOS\ntres" {
			t.Errorf("description = %q", c.Description)
		}
	})

	t.Run("a batch with one bad edit changes nothing", func(t *testing.T) {
		t.Parallel()

		env := testutil.NewEnv(t)
		board := env.SeedBoard(t)
		id := env.SeedCard(t, board.Todo, "Notes")
		setDescription(t, env, id, "uno\ndos\ntres")

		env.Client.POST("/api/cards/"+id+"/edits", edits("dos", "DOS", "cuatro", "4")).ExpectStatus(http.StatusConflict)
		if got := getCard(t, env, id).Description; got != "uno\ndos\ntres" {
			t.Errorf("description = %q, want it unchanged", got)
		}
	})

	t.Run("applies edits in order, all or none", func(t *testing.T) {
		t.Parallel()

		env := testutil.NewEnv(t)
		board := env.SeedBoard(t)
		id := env.SeedCard(t, board.Todo, "Notes")
		setDescription(t, env, id, "uno\ndos\ntres")

		var c cardBody
		env.Client.POST("/api/cards/"+id+"/edits", edits("dos", "DOS", "DOS\ntres", "DOS\n3", "uno\n", "")).
			ExpectStatus(http.StatusOK).JSON(&c)
		if c.Description != "DOS\n3" {
			t.Errorf("description = %q, want %q", c.Description, "DOS\n3")
		}
	})

	t.Run("old_text that is not there answers 409 with the current card", func(t *testing.T) {
		t.Parallel()

		env := testutil.NewEnv(t)
		board := env.SeedBoard(t)
		id := env.SeedCard(t, board.Todo, "Notes")
		setDescription(t, env, id, "uno\ndos")

		var conflict conflictBody
		env.Client.POST("/api/cards/"+id+"/edits", edits("cuatro", "4")).
			ExpectStatus(http.StatusConflict).JSON(&conflict)
		if conflict.Error.Code != "conflict" || conflict.Current == nil || conflict.Current.Description != "uno\ndos" {
			t.Errorf("conflict = %+v", conflict)
		}
	})

	t.Run("old_text that appears twice answers 409 and changes nothing", func(t *testing.T) {
		t.Parallel()

		env := testutil.NewEnv(t)
		board := env.SeedBoard(t)
		id := env.SeedCard(t, board.Todo, "Notes")
		setDescription(t, env, id, "- [ ] a\n- [ ] b")
		before := len(history(t, env, id))

		var conflict conflictBody
		env.Client.POST("/api/cards/"+id+"/edits", edits("- [ ]", "- [x]")).
			ExpectStatus(http.StatusConflict).JSON(&conflict)
		if conflict.Current == nil || conflict.Current.Description != "- [ ] a\n- [ ] b" {
			t.Errorf("conflict = %+v", conflict)
		}
		if got := getCard(t, env, id).Description; got != "- [ ] a\n- [ ] b" {
			t.Errorf("description = %q, want it unchanged", got)
		}
		if after := len(history(t, env, id)); after != before {
			t.Errorf("a refused edit added a version: %d → %d", before, after)
		}
	})

	t.Run("an empty list or an empty old_text is a 400", func(t *testing.T) {
		t.Parallel()

		env := testutil.NewEnv(t)
		board := env.SeedBoard(t)
		id := env.SeedCard(t, board.Todo, "Notes")

		env.Client.POST("/api/cards/"+id+"/edits", map[string]any{"edits": []any{}}).ExpectStatus(http.StatusBadRequest)
		env.Client.POST("/api/cards/"+id+"/edits", edits("", "x")).ExpectStatus(http.StatusBadRequest)
	})
}

// The point of the endpoint: several sessions at once.
func TestEditCardConcurrently(t *testing.T) {
	t.Parallel()

	t.Run("edits to different parts all land", func(t *testing.T) {
		t.Parallel()

		env := testutil.NewEnv(t)
		board := env.SeedBoard(t)
		id := env.SeedCard(t, board.Todo, "Checklist")

		const n = 10
		lines := make([]string, n)
		for i := range lines {
			lines[i] = "- [ ] paso " + string(rune('A'+i))
		}
		setDescription(t, env, id, strings.Join(lines, "\n"))

		var wg sync.WaitGroup
		errs := make(chan string, n)
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				done := strings.Replace(lines[i], "[ ]", "[x]", 1)
				status, body, err := raw(env, http.MethodPost, "/api/cards/"+id+"/edits", edits(lines[i], done))
				if err != nil || status != http.StatusOK {
					errs <- string(body)
				}
			}(i)
		}
		wg.Wait()
		close(errs)
		for e := range errs {
			t.Errorf("an edit failed: %s", e)
		}

		got := getCard(t, env, id).Description
		if strings.Contains(got, "[ ]") || strings.Count(got, "[x]") != n {
			t.Errorf("description = %q, want all %d lines ticked", got, n)
		}
	})

	t.Run("two edits to the same text: one wins, the other gets 409", func(t *testing.T) {
		t.Parallel()

		env := testutil.NewEnv(t)
		board := env.SeedBoard(t)
		id := env.SeedCard(t, board.Todo, "Shared")
		setDescription(t, env, id, "estado: pendiente")

		var (
			wg       sync.WaitGroup
			mu       sync.Mutex
			statuses []int
		)
		for _, to := range []string{"estado: A", "estado: B"} {
			wg.Add(1)
			go func(to string) {
				defer wg.Done()
				status, _, err := raw(env, http.MethodPost, "/api/cards/"+id+"/edits", edits("estado: pendiente", to))
				if err != nil {
					status = -1
				}
				mu.Lock()
				statuses = append(statuses, status)
				mu.Unlock()
			}(to)
		}
		wg.Wait()

		ok, conflict := 0, 0
		for _, s := range statuses {
			switch s {
			case http.StatusOK:
				ok++
			case http.StatusConflict:
				conflict++
			}
		}
		if ok != 1 || conflict != 1 {
			t.Fatalf("statuses = %v, want one 200 and one 409", statuses)
		}
		if got := getCard(t, env, id).Description; got != "estado: A" && got != "estado: B" {
			t.Errorf("description = %q, want the winner's text intact", got)
		}
	})
}

func TestCardHistory(t *testing.T) {
	t.Parallel()

	t.Run("every write path leaves its version", func(t *testing.T) {
		t.Parallel()

		env := testutil.NewEnv(t)
		board := env.SeedBoard(t)
		id := env.SeedCard(t, board.Todo, "Historia") // create

		env.Clock.Advance(time.Second)
		env.Client.PATCH("/api/cards/"+id, map[string]any{"description": "uno"}).ExpectStatus(http.StatusOK) // update
		env.Clock.Advance(time.Second)
		env.Client.POST("/api/cards/"+id+"/append", map[string]any{"text": "dos"}).ExpectStatus(http.StatusOK) // append
		env.Clock.Advance(time.Second)
		env.Client.POST("/api/cards/"+id+"/edits", edits("dos", "DOS")).ExpectStatus(http.StatusOK) // edit
		env.Clock.Advance(time.Second)
		env.Client.POST("/api/cards/"+id+"/revert", map[string]any{"version": 2}).ExpectStatus(http.StatusOK) // revert
		env.Clock.Advance(time.Second)
		env.Client.POST("/api/sync", batch(
			op("op-h1", "card.update", env.Clock.Now(), map[string]any{"id": id, "title": "desde el teléfono"}),
		)).ExpectStatus(http.StatusOK) // sync

		revs := history(t, env, id)
		want := []string{"create", "update", "append", "edit", "revert", "sync"}
		if got := ops(revs); strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("ops = %v, want %v", got, want)
		}
		for i, r := range revs {
			if r.Version != i+1 {
				t.Errorf("version %d at position %d", r.Version, i)
			}
			if r.Description != nil {
				t.Errorf("the list carries the text of version %d", r.Version)
			}
		}
	})

	t.Run("revert brings back the exact text as a new version", func(t *testing.T) {
		t.Parallel()

		env := testutil.NewEnv(t)
		board := env.SeedBoard(t)
		id := env.SeedCard(t, board.Todo, "Plan")
		original := "línea 1\n  con sangría  \nfin\n"
		setDescription(t, env, id, original)                  // v2
		setDescription(t, env, id, "borrado por otra sesión") // v3

		env.Clock.Advance(time.Second)
		var c cardBody
		env.Client.POST("/api/cards/"+id+"/revert", map[string]any{"version": 2}).ExpectStatus(http.StatusOK).JSON(&c)
		if c.Description != original {
			t.Errorf("description = %q, want %q", c.Description, original)
		}

		revs := history(t, env, id)
		if len(revs) != 4 || revs[3].Op != "revert" {
			t.Fatalf("history = %+v, want 4 versions ending in revert", revs)
		}
		var v3 revisionBody
		env.Client.GET("/api/cards/" + id + "/revisions/3").ExpectStatus(http.StatusOK).JSON(&v3)
		if v3.Description == nil || *v3.Description != "borrado por otra sesión" {
			t.Errorf("version 3 = %+v, want it kept in the history", v3)
		}
	})

	t.Run("a write that changes nothing adds no version", func(t *testing.T) {
		t.Parallel()

		env := testutil.NewEnv(t)
		board := env.SeedBoard(t)
		id := env.SeedCard(t, board.Todo, "Igual")

		env.Client.PATCH("/api/cards/"+id, map[string]any{"title": "Igual"}).ExpectStatus(http.StatusOK)
		if n := len(history(t, env, id)); n != 1 {
			t.Errorf("versions = %d, want 1", n)
		}
	})

	t.Run("the client header names the author", func(t *testing.T) {
		t.Parallel()

		env := testutil.NewEnv(t)
		board := env.SeedBoard(t)
		id := env.SeedCard(t, board.Todo, "Quién")

		req, err := http.NewRequest(http.MethodPost, env.URL+"/api/cards/"+id+"/append", strings.NewReader(`{"text":"hola"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Scrumboard-Token", testutil.Token)
		req.Header.Set("X-Scrumboard-Client", "  claude-duet\t")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()

		revs := history(t, env, id)
		if revs[0].Author != "desconocido" || revs[1].Author != "claude-duet" {
			t.Errorf("authors = %q, %q", revs[0].Author, revs[1].Author)
		}
	})

	t.Run("unknown versions and cards are 404, a bad version is 400", func(t *testing.T) {
		t.Parallel()

		env := testutil.NewEnv(t)
		board := env.SeedBoard(t)
		id := env.SeedCard(t, board.Todo, "Corta")

		env.Client.GET("/api/cards/" + id + "/revisions/9").ExpectStatus(http.StatusNotFound)
		env.Client.GET("/api/cards/" + id + "/revisions/cero").ExpectStatus(http.StatusBadRequest)
		env.Client.POST("/api/cards/"+id+"/revert", map[string]any{"version": 9}).ExpectStatus(http.StatusNotFound)
		env.Client.POST("/api/cards/"+id+"/revert", map[string]any{"version": 0}).ExpectStatus(http.StatusBadRequest)
		env.Client.GET("/api/cards/nope/revisions").ExpectStatus(http.StatusNotFound)
	})
}
