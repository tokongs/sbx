package api

import (
	"errors"
	"fmt"
	"net/http"
)

var (
	// ErrNotFound marks errors about images or sandboxes that don't exist. The daemon maps it to 404.
	ErrNotFound = errors.New("not found")
	// ErrInvalid marks errors caused by bad input rather than a server fault. The daemon maps it to 400.
	ErrInvalid = errors.New("invalid request")
)

type invalidError struct{ msg string }

func (e invalidError) Error() string        { return e.msg }
func (e invalidError) Is(target error) bool { return target == ErrInvalid }

// Invalidf returns an error that matches ErrInvalid and reads exactly as the formatted message.
func Invalidf(format string, args ...any) error {
	return invalidError{fmt.Sprintf(format, args...)}
}

// RemoteError is an error returned by sbxd. It matches ErrNotFound or ErrInvalid according to its status.
type RemoteError struct {
	Status  int
	Message string
}

func (e *RemoteError) Error() string { return e.Message }

func (e *RemoteError) Is(target error) bool {
	switch target {
	case ErrNotFound:
		return e.Status == http.StatusNotFound
	case ErrInvalid:
		return e.Status == http.StatusBadRequest
	}

	return false
}
