package protocol

import (
	"errors"
	"fmt"
	"testing"
)

func TestAsError(t *testing.T) {
	notFound := Errorf(CodeNotFound, "task %s", "t1")
	tests := []struct {
		name string
		err  error
		want *Error
	}{
		{name: "nil", err: nil, want: nil},
		{name: "protocol error", err: notFound, want: notFound},
		{name: "wrapped protocol error", err: fmt.Errorf("load: %w", notFound), want: notFound},
		{name: "plain error", err: errors.New("disk full"), want: &Error{Code: CodeInternal, Message: "disk full"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := AsError(tt.err)
			if (got == nil) != (tt.want == nil) || (got != nil && *got != *tt.want) {
				t.Errorf("AsError() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestCodeOf(t *testing.T) {
	tests := []struct {
		err  error
		want Code
	}{
		{nil, ""},
		{Errorf(CodeConflict, "busy"), CodeConflict},
		{fmt.Errorf("call: %w", Errorf(CodeUnavailable, "child down")), CodeUnavailable},
		{errors.New("boom"), CodeInternal},
	}
	for _, tt := range tests {
		if got := CodeOf(tt.err); got != tt.want {
			t.Errorf("CodeOf(%v) = %q, want %q", tt.err, got, tt.want)
		}
	}
}

func TestErrorMessage(t *testing.T) {
	got := Errorf(CodeNotFound, "method %q", "x.y").Error()
	want := `not_found: method "x.y"`
	if got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
}
