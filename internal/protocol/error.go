package protocol

import (
	"errors"
	"fmt"
)

// Code classifies an Error so callers can act on it without parsing messages.
type Code string

// The error codes a gateway may return.
const (
	CodeBadRequest   Code = "bad_request"  // the request is malformed or its params are invalid
	CodeUnauthorized Code = "unauthorized" // the caller may not do this
	CodeNotFound     Code = "not_found"    // the method, gateway or object does not exist
	CodeConflict     Code = "conflict"     // the object is not in a state that allows this
	CodeUnavailable  Code = "unavailable"  // the gateway or a child is down; retrying later may work
	CodeInternal     Code = "internal"     // anything else
)

// Error is an error that travels over the wire.
type Error struct {
	Code    Code   `json:"code"`
	Message string `json:"message"`
}

// Errorf returns an *Error with the given code and a formatted message.
func Errorf(code Code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

func (e *Error) Error() string {
	return string(e.Code) + ": " + e.Message
}

// AsError converts err for sending over the wire. The first *Error in err's
// chain is returned as is; any other error becomes CodeInternal with err's
// message. AsError(nil) is nil.
func AsError(err error) *Error {
	if err == nil {
		return nil
	}
	if e, ok := errors.AsType[*Error](err); ok {
		return e
	}
	return &Error{Code: CodeInternal, Message: err.Error()}
}

// CodeOf returns the Code of the first *Error in err's chain, CodeInternal if
// there is none, or "" if err is nil.
func CodeOf(err error) Code {
	if e := AsError(err); e != nil {
		return e.Code
	}
	return ""
}
