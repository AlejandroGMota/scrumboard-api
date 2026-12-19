package mcp_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alejandrogmota/scrumboard-api/internal/domain"
	"github.com/alejandrogmota/scrumboard-api/internal/testutil"
)

const endpoint = "/api/mcp/" + testutil.MCPSecret

// rpc posts one raw JSON-RPC message the way claude.ai does: no token, only
// the secret in the path.
func rpc(env *testutil.Env, body string) *testutil.Response {
	return env.Client.NoAuth().POST(endpoint, body)
}

// call runs a tool and returns its text and whether it reported an error.
func call(t *testing.T, env *testutil.Env, name string, args map[string]any) (string, bool) {
	t.Helper()

	msg, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": name, "arguments": args},
	})
	if err != nil {
		t.Fatalf("encoding the call: %v", err)
	}
	var res struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	rpc(env, string(msg)).ExpectStatus(http.StatusOK).JSON(&res)
	if res.Error != nil {
		t.Fatalf("%s: protocol error %s", name, res.Error.Message)
	}
	if len(res.Result.Content) != 1 {
		t.Fatalf("%s: want one content block, got %d", name, len(res.Result.Content))
	}
	return res.Result.Content[0].Text, res.Result.IsError
}

func mustCall(t *testing.T, env *testutil.Env, name string, args map[string]any) string {
	t.Helper()

	text, isErr := call(t, env, name, args)
	if isErr {
		t.Fatalf("%s returned an error: %s", name, text)
	}
	return text
}

// seedBoard creates a board with a chosen id, so a scope can name it before
// it exists, and returns its column ids in order.
func seedBoard(t *testing.T, env *testutil.Env, id, name string, columns ...string) []string {
	t.Helper()

	env.Client.POST("/api/boards", map[string]any{"id": id, "name": name}).ExpectStatus(http.StatusCreated)
	var ids []string
	for _, c := range columns {
		ids = append(ids, env.SeedColumn(t, id, c, nil))
	}
	return ids
}

func toolNames(t *testing.T, env *testutil.Env) []string {
	t.Helper()

	var res struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	rpc(env, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`).ExpectStatus(http.StatusOK).JSON(&res)
	var names []string
	for _, tool := range res.Result.Tools {
		names = append(names, tool.Name)
	}
	return names
}

func TestTheSecretIsTheOnlyKey(t *testing.T) {
	t.Parallel()

	env := testutil.NewEnv(t)
	ping := `{"jsonrpc":"2.0","id":1,"method":"ping"}`

	t.Run("the right secret needs no token", func(t *testing.T) {
		t.Parallel()
		rpc(env, ping).ExpectStatus(http.StatusOK)
	})

	t.Run("a wrong secret is a 404, as if nothing were there", func(t *testing.T) {
		t.Parallel()
		env.Client.NoAuth().POST("/api/mcp/"+strings.ToUpper(testutil.MCPSecret), ping).ExpectStatus(http.StatusNotFound)
	})

	t.Run("the API token is not a secret", func(t *testing.T) {
		t.Parallel()
		env.Client.POST("/api/mcp/"+testutil.Token, ping).ExpectStatus(http.StatusNotFound)
	})

	t.Run("only POST is served", func(t *testing.T) {
		t.Parallel()
		env.Client.NoAuth().GET(endpoint).ExpectStatus(http.StatusMethodNotAllowed)
	})
}

func TestProtocol(t *testing.T) {
	t.Parallel()

	env := testutil.NewEnv(t)

	t.Run("initialize answers the version it was asked for, with instructions", func(t *testing.T) {
		t.Parallel()

		var res struct {
			Result struct {
				ProtocolVersion string `json:"protocolVersion"`
				Instructions    string `json:"instructions"`
			} `json:"result"`
		}
		rpc(env, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`).
			ExpectStatus(http.StatusOK).JSON(&res)
		if res.Result.ProtocolVersion != "2025-06-18" {
			t.Errorf("protocolVersion = %q, want 2025-06-18", res.Result.ProtocolVersion)
		}
		if res.Result.Instructions == "" {
			t.Error("instructions are empty")
		}
	})

	t.Run("an unknown version gets the newest", func(t *testing.T) {
		t.Parallel()

		var res struct {
			Result struct {
				ProtocolVersion string `json:"protocolVersion"`
			} `json:"result"`
		}
		rpc(env, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"1999-01-01"}}`).
			ExpectStatus(http.StatusOK).JSON(&res)
		if res.Result.ProtocolVersion != "2025-11-25" {
			t.Errorf("protocolVersion = %q, want 2025-11-25", res.Result.ProtocolVersion)
		}
	})

	t.Run("a notification is accepted with no body", func(t *testing.T) {
		t.Parallel()

		res := rpc(env, `{"jsonrpc":"2.0","method":"notifications/initialized"}`).ExpectStatus(http.StatusAccepted)
		if len(res.Body) != 0 {
			t.Errorf("body = %q, want empty", res.Body)
		}
	})

	t.Run("malformed JSON is a parse error", func(t *testing.T) {
		t.Parallel()

		var res struct {
			Error struct {
				Code int `json:"code"`
			} `json:"error"`
		}
		rpc(env, `{not json`).ExpectStatus(http.StatusOK).JSON(&res)
		if res.Error.Code != -32700 {
			t.Errorf("code = %d, want -32700", res.Error.Code)
		}
	})
}

func TestAddCardByName(t *testing.T) {
	t.Parallel()

	env := testutil.NewEnv(t)
	cols := seedBoard(t, env, "b-day", "Día a día", "Hoy", "Próximos días", "Hecho")
	seedBoard(t, env, "b-work", "Work", "Todo")

	t.Run("names match regardless of case and accents", func(t *testing.T) {
		t.Parallel()

		out := mustCall(t, env, "add_card", map[string]any{"title": "Lavar trastes", "board": "dia a dia", "column": "proximos dias"})
		var res struct {
			Board  string `json:"board"`
			Column string `json:"column"`
		}
		if err := json.Unmarshal([]byte(out), &res); err != nil {
			t.Fatalf("decoding %s: %v", out, err)
		}
		if res.Board != "Día a día" || res.Column != "Próximos días" {
			t.Errorf("landed in %q › %q", res.Board, res.Column)
		}
		if got := env.CardTitlesIn(t, cols[1]); !slices.Contains(got, "Lavar trastes") {
			t.Errorf("Próximos días holds %v", got)
		}
	})

	t.Run("without a column it goes to the first one", func(t *testing.T) {
		t.Parallel()

		mustCall(t, env, "add_card", map[string]any{"title": "Barrer", "board": "DÍA A DÍA"})
		if got := env.CardTitlesIn(t, cols[0]); !slices.Contains(got, "Barrer") {
			t.Errorf("Hoy holds %v", got)
		}
	})

	t.Run("an unknown board lists the ones there are", func(t *testing.T) {
		t.Parallel()

		text, isErr := call(t, env, "add_card", map[string]any{"title": "x", "board": "Casa"})
		if !isErr || !strings.Contains(text, `"Work"`) {
			t.Errorf("isError = %v, text = %s", isErr, text)
		}
	})

	t.Run("two boards and no default: Claude has to name one", func(t *testing.T) {
		t.Parallel()

		if text, isErr := call(t, env, "add_card", map[string]any{"title": "x"}); !isErr {
			t.Errorf("want an error, got %s", text)
		}
	})

	t.Run("it goes through the API: the change is published", func(t *testing.T) {
		t.Parallel()

		mustCall(t, env, "add_card", map[string]any{"title": "Publicado", "board": "work"})
		found := false
		for _, e := range env.Events.OfType(domain.EventCardCreated) {
			if e.BoardID == "b-work" {
				found = true
			}
		}
		if !found {
			t.Error("no card.created event for the Work board")
		}
	})
}

func TestScope(t *testing.T) {
	t.Parallel()

	env := testutil.NewEnv(t, testutil.WithMCPScope([]string{"b-day"}, "b-day"))
	day := seedBoard(t, env, "b-day", "Día a día", "Hoy", "Hecho")
	work := seedBoard(t, env, "b-work", "Work", "Todo")
	secretCard := env.SeedCard(t, work[0], "Client notes")
	dayCard := env.SeedCard(t, day[0], "Tender los manteles")

	t.Run("list_boards shows only the listed boards", func(t *testing.T) {
		t.Parallel()

		out := mustCall(t, env, "list_boards", nil)
		if !strings.Contains(out, "b-day") || strings.Contains(out, "b-work") {
			t.Errorf("list_boards = %s", out)
		}
	})

	t.Run("add_card without a board uses the default", func(t *testing.T) {
		t.Parallel()

		mustCall(t, env, "add_card", map[string]any{"title": "Cambiar billetes"})
		if got := env.CardTitlesIn(t, day[0]); !slices.Contains(got, "Cambiar billetes") {
			t.Errorf("Hoy holds %v", got)
		}
	})

	t.Run("a board outside the list cannot be named", func(t *testing.T) {
		t.Parallel()

		if text, isErr := call(t, env, "add_card", map[string]any{"title": "x", "board": "Work"}); !isErr {
			t.Errorf("want an error, got %s", text)
		}
	})

	t.Run("nor reached by id", func(t *testing.T) {
		t.Parallel()

		for name, args := range map[string]map[string]any{
			"get_board":      {"board_id": "b-work"},
			"create_card":    {"column_id": work[0], "title": "x"},
			"get_card":       {"card_id": secretCard},
			"update_card":    {"card_id": secretCard, "title": "x"},
			"append_to_card": {"card_id": secretCard, "text": "x"},
			"edit_card":      {"card_id": secretCard, "edits": []any{map[string]any{"old_text": "x", "new_text": "y"}}},
			"card_history":   {"card_id": secretCard},
			"revert_card":    {"card_id": secretCard, "version": 1},
			"delete_card":    {"card_id": secretCard},
			"move_card":      {"card_id": secretCard, "to_column_id": day[0]},
		} {
			if text, isErr := call(t, env, name, args); !isErr {
				t.Errorf("%s: want an error, got %s", name, text)
			}
		}
		if got := env.CardTitlesIn(t, work[0]); !slices.Equal(got, []string{"Client notes"}) {
			t.Errorf("Work › Todo holds %v", got)
		}
	})

	t.Run("a card cannot be moved out of the list", func(t *testing.T) {
		t.Parallel()

		if text, isErr := call(t, env, "move_card", map[string]any{"card_id": dayCard, "to_column_id": work[0]}); !isErr {
			t.Errorf("want an error, got %s", text)
		}
	})

	t.Run("create_board is not offered", func(t *testing.T) {
		t.Parallel()

		if names := toolNames(t, env); slices.Contains(names, "create_board") {
			t.Errorf("tools = %v", names)
		}
	})
}

func TestClearColumn(t *testing.T) {
	t.Parallel()

	env := testutil.NewEnv(t)
	cols := seedBoard(t, env, "b-day", "Día a día", "Hoy", "Hecho")
	env.SeedCards(t, cols[0], "Pendiente")
	env.SeedCards(t, cols[1], "Uno", "Dos", "Tres")

	out := mustCall(t, env, "clear_column", map[string]any{"board": "dia a dia", "column": "hecho"})
	if !strings.Contains(out, `"deleted":3`) {
		t.Errorf("clear_column = %s", out)
	}
	if got := env.CardTitlesIn(t, cols[1]); len(got) != 0 {
		t.Errorf("Hecho still holds %v", got)
	}
	if got := env.CardTitlesIn(t, cols[0]); !slices.Equal(got, []string{"Pendiente"}) {
		t.Errorf("Hoy holds %v, want it untouched", got)
	}
}

func TestCreateBoard(t *testing.T) {
	t.Parallel()

	env := testutil.NewEnv(t)

	out := mustCall(t, env, "create_board", map[string]any{"name": "Compras", "columns": []string{"Falta", "Comprado"}})
	var board struct {
		Name    string `json:"name"`
		Columns []struct {
			Name string `json:"name"`
		} `json:"columns"`
	}
	if err := json.Unmarshal([]byte(out), &board); err != nil {
		t.Fatalf("decoding %s: %v", out, err)
	}
	if board.Name != "Compras" || len(board.Columns) != 2 || board.Columns[0].Name != "Falta" || board.Columns[1].Name != "Comprado" {
		t.Errorf("create_board = %s", out)
	}
}

func TestColumnsByName(t *testing.T) {
	t.Parallel()

	env := testutil.NewEnv(t)
	cols := seedBoard(t, env, "b-work", "Xeleva · Activo", "Por hacer", "Hecho")
	env.SeedCard(t, cols[0], "Revisar PR")

	t.Run("create_column appends to the right", func(t *testing.T) {
		t.Parallel()

		out := mustCall(t, env, "create_column", map[string]any{"board": "xeleva activo", "name": "Esperando a alguien"})
		if !strings.Contains(out, `"Esperando a alguien"`) {
			t.Errorf("create_column = %s", out)
		}
		order := env.ColumnOrder(t, "b-work")
		if len(order) != 3 || order[0] != cols[0] || order[1] != cols[1] {
			t.Errorf("column order = %v", order)
		}
	})

	t.Run("create_column works on a board with no columns yet", func(t *testing.T) {
		t.Parallel()

		seedBoard(t, env, "b-empty", "Vacío")
		mustCall(t, env, "create_column", map[string]any{"board": "vacio", "name": "Activos"})
		if got := env.ColumnOrder(t, "b-empty"); len(got) != 1 {
			t.Errorf("columns = %v", got)
		}
	})

	t.Run("rename_column keeps its cards", func(t *testing.T) {
		t.Parallel()

		out := mustCall(t, env, "rename_column", map[string]any{"board": "xeleva", "column": "por hacer", "name": "Pendiente"})
		if !strings.Contains(out, `"Pendiente"`) {
			t.Errorf("rename_column = %s", out)
		}
		if got := env.CardTitlesIn(t, cols[0]); !slices.Equal(got, []string{"Revisar PR"}) {
			t.Errorf("the renamed column holds %v", got)
		}
	})
}

func TestSearchCards(t *testing.T) {
	t.Parallel()

	env := testutil.NewEnv(t)
	day := seedBoard(t, env, "b-day", "Día a día", "Hoy", "Hecho")
	work := seedBoard(t, env, "b-work", "Work", "Todo")
	env.Client.POST("/api/columns/"+day[0]+"/cards", map[string]any{
		"id": "c-vidrio", "title": "Vidrio de la ventana",
		"description": "- [ ] Cotizar el vidrio\n- [ ] Llevar el marco",
	}).ExpectStatus(http.StatusCreated)
	env.SeedCard(t, day[1], "Lavar trastes")
	env.SeedCard(t, work[0], "Cotización Vokaru")

	type result struct {
		Matches []struct {
			Board   string `json:"board"`
			Column  string `json:"column"`
			CardID  string `json:"card_id"`
			Excerpt string `json:"excerpt"`
		} `json:"matches"`
		Total int `json:"total"`
	}
	search := func(t *testing.T, args map[string]any) result {
		t.Helper()
		out := mustCall(t, env, "search_cards", args)
		var r result
		if err := json.Unmarshal([]byte(out), &r); err != nil {
			t.Fatalf("decoding %s: %v", out, err)
		}
		return r
	}

	t.Run("every word, in title or description, regardless of accents", func(t *testing.T) {
		t.Parallel()

		r := search(t, map[string]any{"query": "COTIZAR ventana"})
		if r.Total != 1 || r.Matches[0].CardID != "c-vidrio" || r.Matches[0].Column != "Hoy" {
			t.Fatalf("search = %+v", r)
		}
		if r.Matches[0].Excerpt != "- [ ] Cotizar el vidrio" {
			t.Errorf("excerpt = %q", r.Matches[0].Excerpt)
		}
	})

	t.Run("across boards, or within one", func(t *testing.T) {
		t.Parallel()

		if r := search(t, map[string]any{"query": "cotiza"}); r.Total != 2 {
			t.Errorf("every board: %+v", r)
		}
		if r := search(t, map[string]any{"query": "cotiza", "board": "work"}); r.Total != 1 || r.Matches[0].Board != "Work" {
			t.Errorf("Work only: %+v", r)
		}
	})

	t.Run("an empty query is an error", func(t *testing.T) {
		t.Parallel()

		if text, isErr := call(t, env, "search_cards", map[string]any{"query": "   "}); !isErr {
			t.Errorf("want an error, got %s", text)
		}
	})
}

func TestScopeCoversColumnsAndSearch(t *testing.T) {
	t.Parallel()

	env := testutil.NewEnv(t, testutil.WithMCPScope([]string{"b-day"}, "b-day"))
	seedBoard(t, env, "b-day", "Día a día", "Hoy")
	work := seedBoard(t, env, "b-work", "Work", "Todo")
	env.SeedCard(t, work[0], "Client notes")

	t.Run("search skips boards outside the list", func(t *testing.T) {
		t.Parallel()

		if out := mustCall(t, env, "search_cards", map[string]any{"query": "client"}); !strings.Contains(out, `"total":0`) {
			t.Errorf("search_cards = %s", out)
		}
	})

	t.Run("columns outside the list cannot be created or renamed", func(t *testing.T) {
		t.Parallel()

		for name, args := range map[string]map[string]any{
			"create_column": {"board": "Work", "name": "x"},
			"rename_column": {"board": "Work", "column": "Todo", "name": "x"},
			"search_cards":  {"board": "Work", "query": "client"},
		} {
			if text, isErr := call(t, env, name, args); !isErr {
				t.Errorf("%s: want an error, got %s", name, text)
			}
		}
		if got := env.ColumnOrder(t, "b-work"); len(got) != 1 {
			t.Errorf("Work has columns %v", got)
		}
	})

	t.Run("without a board, create_column uses the default", func(t *testing.T) {
		t.Parallel()

		mustCall(t, env, "create_column", map[string]any{"name": "Hecho"})
		if got := env.ColumnOrder(t, "b-day"); len(got) != 2 {
			t.Errorf("Día a día has columns %v", got)
		}
	})
}

func TestEditingASharedCard(t *testing.T) {
	t.Parallel()

	type cardOut struct {
		Description string `json:"description"`
		UpdatedAt   string `json:"updated_at"`
	}

	t.Run("get_card then update_card with its version", func(t *testing.T) {
		t.Parallel()

		env := testutil.NewEnv(t)
		cols := seedBoard(t, env, "b1", "Personal", "Todo")
		id := env.SeedCard(t, cols[0], "Shared")

		var base cardOut
		if err := json.Unmarshal([]byte(mustCall(t, env, "get_card", map[string]any{"card_id": id})), &base); err != nil {
			t.Fatalf("decoding get_card: %v", err)
		}
		if base.UpdatedAt == "" {
			t.Fatal("get_card returned no updated_at")
		}

		env.Clock.Advance(time.Second)
		mustCall(t, env, "update_card", map[string]any{
			"card_id": id, "description": "A", "expected_updated_at": base.UpdatedAt,
		})

		env.Clock.Advance(time.Second)
		text, isErr := call(t, env, "update_card", map[string]any{
			"card_id": id, "description": "B", "expected_updated_at": base.UpdatedAt,
		})
		if !isErr || !strings.Contains(text, "409") || !strings.Contains(text, `"current"`) {
			t.Errorf("stale update_card = %q, want a 409 error carrying the current card", text)
		}

		var now cardOut
		if err := json.Unmarshal([]byte(mustCall(t, env, "get_card", map[string]any{"card_id": id})), &now); err != nil {
			t.Fatalf("decoding get_card: %v", err)
		}
		if now.Description != "A" {
			t.Errorf("description = %q, want A kept", now.Description)
		}
	})

	t.Run("append_to_card keeps what was there", func(t *testing.T) {
		t.Parallel()

		env := testutil.NewEnv(t)
		cols := seedBoard(t, env, "b1", "Personal", "Todo")
		id := env.SeedCard(t, cols[0], "Log")

		mustCall(t, env, "append_to_card", map[string]any{"card_id": id, "text": "first"})
		var out cardOut
		if err := json.Unmarshal([]byte(mustCall(t, env, "append_to_card", map[string]any{"card_id": id, "text": "second"})), &out); err != nil {
			t.Fatalf("decoding append_to_card: %v", err)
		}
		if out.Description != "first\nsecond" {
			t.Errorf("description = %q, want both lines", out.Description)
		}
	})
}

func TestEditByTextAndHistory(t *testing.T) {
	t.Parallel()

	type cardOut struct {
		Description string `json:"description"`
		UpdatedAt   string `json:"updated_at"`
	}

	t.Run("update_card will not replace a description blind", func(t *testing.T) {
		t.Parallel()

		env := testutil.NewEnv(t)
		cols := seedBoard(t, env, "b1", "Personal", "Todo")
		id := env.SeedCard(t, cols[0], "Shared")
		mustCall(t, env, "append_to_card", map[string]any{"card_id": id, "text": "de otra sesión"})

		text, isErr := call(t, env, "update_card", map[string]any{"card_id": id, "description": "todo nuevo"})
		if !isErr || !strings.Contains(text, "edit_card") {
			t.Errorf("update_card without expected_updated_at = %q, want an error pointing at edit_card", text)
		}
		// A title alone still needs no version
		mustCall(t, env, "update_card", map[string]any{"card_id": id, "title": "Renombrada"})

		var out cardOut
		if err := json.Unmarshal([]byte(mustCall(t, env, "get_card", map[string]any{"card_id": id})), &out); err != nil {
			t.Fatal(err)
		}
		if out.Description != "de otra sesión" {
			t.Errorf("description = %q, want it kept", out.Description)
		}
	})

	t.Run("edit_card changes one part, card_history and revert_card undo it", func(t *testing.T) {
		t.Parallel()

		env := testutil.NewEnv(t)
		cols := seedBoard(t, env, "b1", "Personal", "Todo")
		id := env.SeedCard(t, cols[0], "Checklist")
		mustCall(t, env, "append_to_card", map[string]any{"card_id": id, "text": "- [ ] uno\n- [ ] dos"})

		var out cardOut
		res := mustCall(t, env, "edit_card", map[string]any{"card_id": id, "edits": []any{
			map[string]any{"old_text": "- [ ] dos", "new_text": "- [x] dos"},
		}})
		if err := json.Unmarshal([]byte(res), &out); err != nil {
			t.Fatal(err)
		}
		if out.Description != "- [ ] uno\n- [x] dos" {
			t.Errorf("description = %q", out.Description)
		}

		text, isErr := call(t, env, "edit_card", map[string]any{"card_id": id, "edits": []any{
			map[string]any{"old_text": "- [ ]", "new_text": "- [x]"},
		}})
		// "- [ ]" now appears once ("uno"), so this one is fine; "- [x]" twice is not
		if isErr {
			t.Fatalf("edit_card = %q", text)
		}
		text, isErr = call(t, env, "edit_card", map[string]any{"card_id": id, "edits": []any{
			map[string]any{"old_text": "- [x]", "new_text": "- [ ]"},
		}})
		if !isErr || !strings.Contains(text, "409") || !strings.Contains(text, `"current"`) {
			t.Errorf("ambiguous edit_card = %q, want a 409 carrying the current card", text)
		}

		hist := mustCall(t, env, "card_history", map[string]any{"card_id": id})
		var revs []struct {
			Version int    `json:"version"`
			Op      string `json:"op"`
			Author  string `json:"author"`
		}
		if err := json.Unmarshal([]byte(hist), &revs); err != nil {
			t.Fatal(err)
		}
		if len(revs) != 4 || revs[3].Op != "edit" || revs[3].Author != "mcp" {
			t.Fatalf("history = %+v", revs)
		}
		one := mustCall(t, env, "card_history", map[string]any{"card_id": id, "version": 2})
		if !strings.Contains(one, "- [ ] dos") {
			t.Errorf("version 2 = %s", one)
		}

		if err := json.Unmarshal([]byte(mustCall(t, env, "revert_card", map[string]any{"card_id": id, "version": 2})), &out); err != nil {
			t.Fatal(err)
		}
		if out.Description != "- [ ] uno\n- [ ] dos" {
			t.Errorf("after revert description = %q", out.Description)
		}
	})
}
