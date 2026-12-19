package middleware

import (
	"net/http"
	"strings"
	"unicode"

	"github.com/alejandrogmota/scrumboard-api/internal/app/port"
)

// ClientHeader is how a client names itself for the card history ("mcp").
// It is informational only: anyone holding the token can send any value, so
// nothing is ever decided on it. Without it the history says "desconocido".
const ClientHeader = "X-Scrumboard-Client"

// maxClientName keeps a careless or hostile value from filling the history.
const maxClientName = 40

// Client puts the request's client name in the context, for the services to
// stamp on the versions they record.
func Client(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if name := clientName(r.Header.Get(ClientHeader)); name != "" {
			r = r.WithContext(port.WithActor(r.Context(), name))
		}
		next.ServeHTTP(w, r)
	})
}

// clientName keeps printable characters only, trimmed and cut to length.
func clientName(v string) string {
	v = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return -1
	}, v)
	v = strings.TrimSpace(v)
	if r := []rune(v); len(r) > maxClientName {
		v = string(r[:maxClientName])
	}
	return v
}
