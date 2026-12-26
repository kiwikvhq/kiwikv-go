package kiwikv

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Error is an answer the API refused, with its status and reason. Compare it
// with errors.Is and the values below, or take it out with errors.As.
type Error struct {
	Status  int
	Message string
	// RetryAfter is how long to wait, on 429.
	RetryAfter time.Duration
}

var (
	// ErrNotFound: no such key or version, or it was deleted or has expired.
	ErrNotFound = &Error{Status: http.StatusNotFound}
	// ErrConflict: IfMatch or OnlyIfNew didn't hold, and nothing was saved.
	ErrConflict = &Error{Status: http.StatusPreconditionFailed}
	// ErrRateLimited: wait RetryAfter, or the plan's monthly allowance is used up.
	ErrRateLimited = &Error{Status: http.StatusTooManyRequests}
	// ErrReadOnly: a read-only key tried to write, or the key is outside this API key's prefix.
	ErrReadOnly = &Error{Status: http.StatusForbidden}
)

func (e *Error) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("kiwikv answered %d %s", e.Status, http.StatusText(e.Status))
	}
	return fmt.Sprintf("kiwikv: %s (%d)", e.Message, e.Status)
}

// Is makes errors.Is match on the status.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.Status == e.Status && (t.Message == "" || t.Message == e.Message)
}

func refusal(res *http.Response, body []byte) *Error {
	e := &Error{Status: res.StatusCode, Message: strings.TrimSpace(string(body))}
	if strings.Contains(res.Header.Get("Content-Type"), "json") {
		var answer struct{ Status, Message string }
		if json.Unmarshal(body, &answer) == nil {
			if answer.Message != "" {
				e.Message = answer.Message
			} else if answer.Status != "" {
				e.Message = answer.Status
			}
		}
	}
	if s, err := strconv.ParseUint(res.Header.Get("Retry-After"), 10, 31); err == nil {
		e.RetryAfter = time.Duration(s) * time.Second
	}
	return e
}
