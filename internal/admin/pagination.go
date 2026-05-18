// Pagination parsing helpers for admin list endpoints. Centralised so every
// list route applies the same caps and defaults.
package admin

import (
	"errors"
	"net/http"
	"strconv"
)

const (
	defaultLimit = 50
	maxLimit     = 200
)

// errBadPage and errBadLimit collapse the parse failure into the same field
// validation 422 the handlers emit. Callers don't read these — they branch
// on errors.Is.
var (
	errBadPage  = errors.New("invalid page parameter")
	errBadLimit = errors.New("invalid limit parameter")
)

// parsePagination reads page and limit from the query string and returns
// (offset, limit). Defaults apply when absent. Errors map directly to a
// 422 with the offending field name; handler-level code does the writing.
//
// Validation rules (matching the Step 7 quality requirements):
//   - page absent  -> 1
//   - page < 1     -> errBadPage
//   - page non-int -> errBadPage
//   - limit absent -> defaultLimit (50)
//   - limit < 1    -> errBadLimit
//   - limit > 200  -> capped at maxLimit (NOT an error — pagination
//                     callers want a quiet ceiling, not a 422 for greedy
//                     clients)
func parsePagination(r *http.Request) (offset, limit int, field string, err error) {
	page := 1
	if p := r.URL.Query().Get("page"); p != "" {
		v, perr := strconv.Atoi(p)
		if perr != nil || v < 1 {
			return 0, 0, "page", errBadPage
		}
		page = v
	}

	limit = defaultLimit
	if l := r.URL.Query().Get("limit"); l != "" {
		v, perr := strconv.Atoi(l)
		if perr != nil || v < 1 {
			return 0, 0, "limit", errBadLimit
		}
		if v > maxLimit {
			v = maxLimit
		}
		limit = v
	}
	return (page - 1) * limit, limit, "", nil
}
