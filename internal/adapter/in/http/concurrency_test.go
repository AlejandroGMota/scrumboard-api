package http_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alejandrogmota/scrumboard-api/internal/adapter/in/http/middleware"
	"github.com/alejandrogmota/scrumboard-api/internal/testutil"
)

// Several sessions (the browser, Claude on two connectors, a person) edit the
// same card. These tests pin the two ways the API keeps one of them from
// silently erasing another's change: a version check on PATCH and an append
// that joins text on the server.

type cardBody struct {
	ID          string    `json:"id"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type conflictBody struct {
	Error struct {
		Code string `json:"code"`
	} `json:"error"`
	Current *cardBody `json:"current"`
}

func getCard(t *testing.T, env *testutil.Env, id string) cardBody {
	t.Helper()
	var c cardBody
	env.Client.GET("/api/cards/" + id).ExpectStatus(http.StatusOK).JSON(&c)
	return c
}

// raw sends one request without the test client, which calls t.Fatalf and so
// cannot be used from the goroutines of a concurrency test.
func raw(env *testutil.Env, method, path string, body any) (int, []byte, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequest(method, env.URL+path, bytes.NewReader(b))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(middleware.TokenHeader, testutil.Token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = res.Body.Close() }()
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(res.Body); err != nil {
		return 0, nil, err
	}
	return res.StatusCode, buf.Bytes(), nil
}

func TestGetCard(t *testing.T) {
	t.Parallel()

	t.Run("reads one card with its version", func(t *testing.T) {
		t.Parallel()

		env := testutil.NewEnv(t)
		board := env.SeedBoard(t)
		id := env.SeedCard(t, board.Todo, "Read me")

		c := getCard(t, env, id)
		if c.ID != id || c.Title != "Read me" || c.UpdatedAt.IsZero() {
			t.Errorf("card = %+v", c)
		}
	})

	t.Run("an unknown or deleted card is a 404", func(t *testing.T) {
		t.Parallel()

		env := testutil.NewEnv(t)
		board := env.SeedBoard(t)
		id := env.SeedCard(t, board.Todo, "gone")
		env.Client.DELETE("/api/cards/" + id).ExpectStatus(http.StatusNoContent)

		env.Client.GET("/api/cards/" + id).ExpectStatus(http.StatusNotFound)
		env.Client.GET("/api/cards/nope").ExpectStatus(http.StatusNotFound)
	})
}

func TestUpdateCardWithExpectedVersion(t *testing.T) {
	t.Parallel()

	t.Run("two edits of the same version: the second is a 409 and does not overwrite the first", func(t *testing.T) {
		t.Parallel()

		env := testutil.NewEnv(t)
		board := env.SeedBoard(t)
		id := env.SeedCard(t, board.Todo, "Shared")
		base := getCard(t, env, id)
		env.Clock.Advance(time.Second)

		env.Client.PATCH("/api/cards/"+id, map[string]any{
			"description": "written by A", "expected_updated_at": base.UpdatedAt,
		}).ExpectStatus(http.StatusOK)

		env.Clock.Advance(time.Second)
		var conflict conflictBody
		env.Client.PATCH("/api/cards/"+id, map[string]any{
			"description": "written by B", "expected_updated_at": base.UpdatedAt,
		}).ExpectStatus(http.StatusConflict).JSON(&conflict)

		if conflict.Error.Code != "conflict" {
			t.Errorf("code = %q, want conflict", conflict.Error.Code)
		}
		if conflict.Current == nil || conflict.Current.Description != "written by A" {
			t.Errorf("current = %+v, want the stored card with A's text", conflict.Current)
		}
		if got := getCard(t, env, id).Description; got != "written by A" {
			t.Errorf("stored description = %q, want A's change kept", got)
		}
	})

	t.Run("the version from the 409 lets the second writer retry", func(t *testing.T) {
		t.Parallel()

		env := testutil.NewEnv(t)
		board := env.SeedBoard(t)
		id := env.SeedCard(t, board.Todo, "Shared")
		base := getCard(t, env, id)
		env.Clock.Advance(time.Second)
		env.Client.PATCH("/api/cards/"+id, map[string]any{"description": "A"}).ExpectStatus(http.StatusOK)

		var conflict conflictBody
		env.Client.PATCH("/api/cards/"+id, map[string]any{
			"description": "B", "expected_updated_at": base.UpdatedAt,
		}).ExpectStatus(http.StatusConflict).JSON(&conflict)

		env.Clock.Advance(time.Second)
		env.Client.PATCH("/api/cards/"+id, map[string]any{
			"description": conflict.Current.Description + "\nB", "expected_updated_at": conflict.Current.UpdatedAt,
		}).ExpectStatus(http.StatusOK)

		if got := getCard(t, env, id).Description; got != "A\nB" {
			t.Errorf("description = %q, want both changes", got)
		}
	})

	t.Run("many concurrent edits of one version: exactly one wins", func(t *testing.T) {
		t.Parallel()

		env := testutil.NewEnv(t)
		board := env.SeedBoard(t)
		id := env.SeedCard(t, board.Todo, "Shared")
		base := getCard(t, env, id)
		// The fake clock stands still during the race, at a time after the
		// version everyone read: the winner's write moves updated_at off it.
		env.Clock.Advance(time.Second)

		const writers = 10
		var (
			wg     sync.WaitGroup
			mu     sync.Mutex
			status = map[int]int{}
			errs   []error
		)
		for w := 0; w < writers; w++ {
			wg.Add(1)
			go func(w int) {
				defer wg.Done()
				code, _, err := raw(env, "PATCH", "/api/cards/"+id, map[string]any{
					"description": fmt.Sprintf("writer %d", w), "expected_updated_at": base.UpdatedAt,
				})
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					errs = append(errs, err)
					return
				}
				status[code]++
			}(w)
		}
		wg.Wait()

		for _, err := range errs {
			t.Errorf("request failed: %v", err)
		}
		if status[http.StatusOK] != 1 || status[http.StatusConflict] != writers-1 {
			t.Errorf("statuses = %v, want one 200 and %d 409s", status, writers-1)
		}
	})

	t.Run("without expected_updated_at it is last-write-wins, as before", func(t *testing.T) {
		t.Parallel()

		env := testutil.NewEnv(t)
		board := env.SeedBoard(t)
		id := env.SeedCard(t, board.Todo, "Shared")

		env.Clock.Advance(time.Second)
		env.Client.PATCH("/api/cards/"+id, map[string]any{"description": "A"}).ExpectStatus(http.StatusOK)
		env.Clock.Advance(time.Second)
		env.Client.PATCH("/api/cards/"+id, map[string]any{"description": "B"}).ExpectStatus(http.StatusOK)

		if got := getCard(t, env, id).Description; got != "B" {
			t.Errorf("description = %q, want B", got)
		}
	})

	t.Run("a malformed version is a 400", func(t *testing.T) {
		t.Parallel()

		env := testutil.NewEnv(t)
		board := env.SeedBoard(t)
		id := env.SeedCard(t, board.Todo, "Shared")

		env.Client.PATCH("/api/cards/"+id, map[string]any{
			"title": "x", "expected_updated_at": "yesterday",
		}).ExpectStatus(http.StatusBadRequest)
	})
}

func TestAppendToCard(t *testing.T) {
	t.Parallel()

	t.Run("joins on a new line, only when one is missing", func(t *testing.T) {
		t.Parallel()

		env := testutil.NewEnv(t)
		board := env.SeedBoard(t)

		for _, tc := range []struct{ start, text, want string }{
			{"", "first", "first"},
			{"line one", "line two", "line one\nline two"},
			{"ends in newline\n", "next", "ends in newline\nnext"},
		} {
			var created struct {
				ID string `json:"id"`
			}
			env.Client.POST("/api/columns/"+board.Todo+"/cards", map[string]any{
				"title": "c", "description": tc.start,
			}).ExpectStatus(http.StatusCreated).JSON(&created)

			var got cardBody
			env.Client.POST("/api/cards/"+created.ID+"/append", map[string]any{"text": tc.text}).
				ExpectStatus(http.StatusOK).JSON(&got)
			if got.Description != tc.want {
				t.Errorf("append %q to %q = %q, want %q", tc.text, tc.start, got.Description, tc.want)
			}
		}
	})

	t.Run("empty text is a 400 and a deleted card a 404", func(t *testing.T) {
		t.Parallel()

		env := testutil.NewEnv(t)
		board := env.SeedBoard(t)
		id := env.SeedCard(t, board.Todo, "c")

		env.Client.POST("/api/cards/"+id+"/append", map[string]any{"text": "  "}).ExpectStatus(http.StatusBadRequest)
		env.Client.DELETE("/api/cards/" + id).ExpectStatus(http.StatusNoContent)
		env.Client.POST("/api/cards/"+id+"/append", map[string]any{"text": "x"}).ExpectStatus(http.StatusNotFound)
	})

	t.Run("concurrent appends lose no line", func(t *testing.T) {
		t.Parallel()

		env := testutil.NewEnv(t)
		board := env.SeedBoard(t)
		id := env.SeedCard(t, board.Todo, "Log")

		const writers = 20
		var (
			wg   sync.WaitGroup
			mu   sync.Mutex
			errs []string
		)
		for w := 0; w < writers; w++ {
			wg.Add(1)
			go func(w int) {
				defer wg.Done()
				code, body, err := raw(env, "POST", "/api/cards/"+id+"/append", map[string]any{"text": fmt.Sprintf("line %02d", w)})
				if err != nil || code != http.StatusOK {
					mu.Lock()
					errs = append(errs, fmt.Sprintf("writer %d: %d %s %v", w, code, body, err))
					mu.Unlock()
				}
			}(w)
		}
		wg.Wait()
		for _, e := range errs {
			t.Error(e)
		}

		lines := strings.Split(getCard(t, env, id).Description, "\n")
		if len(lines) != writers {
			t.Fatalf("%d lines stored, want %d: some appends were lost\n%q", len(lines), writers, lines)
		}
		seen := map[string]bool{}
		for _, l := range lines {
			seen[l] = true
		}
		for w := 0; w < writers; w++ {
			if l := fmt.Sprintf("line %02d", w); !seen[l] {
				t.Errorf("missing %q", l)
			}
		}
	})
}
