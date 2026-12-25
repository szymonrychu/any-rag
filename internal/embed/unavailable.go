package embed

import (
	"context"
	"errors"
)

// unavailableError marks a failure that may pass: transport, 429 or 5xx.
type unavailableError struct {
	cause string
	err   error
}

func (e *unavailableError) Error() string { return e.err.Error() }
func (e *unavailableError) Unwrap() error { return e.err }

// Unavailable tells whether err means the provider could not be reached or
// could not answer now, with the cause in a few words that name no host or
// secret. A rejected request or a wrong vector is not that.
func Unavailable(err error) (cause string, ok bool) {
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout", true
	}
	var u *unavailableError
	if errors.As(err, &u) {
		return u.cause, true
	}
	return "", false
}
