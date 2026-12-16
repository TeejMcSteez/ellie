package tool

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"
)

type echoInput struct {
	Text string `json:"text"`
}

func echo() Tool {
	return Func(Spec{Name: "echo"}, func(_ context.Context, in echoInput) (Result, error) {
		return Result{Content: in.Text}, nil
	})
}

func TestFunc(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "valid", input: `{"text":"hi"}`, want: "hi"},
		{name: "empty object", input: `{}`, want: ""},
		{name: "unknown field", input: `{"text":"hi","loud":true}`, wantErr: true},
		{name: "wrong type", input: `{"text":3}`, wantErr: true},
		{name: "not JSON", input: `hi`, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := echo().Call(t.Context(), json.RawMessage(tt.input))
			if (err != nil) != tt.wantErr {
				t.Fatalf("Call() error = %v, want error: %v", err, tt.wantErr)
			}
			if got.Content != tt.want {
				t.Errorf("Call() = %q, want %q", got.Content, tt.want)
			}
		})
	}
}

func TestRegistry(t *testing.T) {
	other := Func(Spec{Name: "other"}, func(context.Context, struct{}) (Result, error) { return Result{}, nil })
	r, err := NewRegistry(echo(), other)
	if err != nil {
		t.Fatal(err)
	}
	if got := r.Names(); !slices.Equal(got, []string{"echo", "other"}) {
		t.Errorf("Names() = %v", got)
	}
	tools, err := r.Lookup("other", "echo")
	if err != nil || len(tools) != 2 || tools[0].Spec().Name != "other" {
		t.Errorf("Lookup() = %v, %v", tools, err)
	}
	if _, err := r.Lookup("echo", "missing"); err == nil {
		t.Error("Lookup() of a missing tool succeeded")
	}

	if _, err := NewRegistry(echo(), echo()); err == nil {
		t.Error("NewRegistry() with duplicate names succeeded")
	}
	if _, err := NewRegistry(Func(Spec{}, func(context.Context, struct{}) (Result, error) { return Result{}, nil })); err == nil {
		t.Error("NewRegistry() with an unnamed tool succeeded")
	}
}

// waitUntilWaiting returns once callID is waiting at g.
func waitUntilWaiting(t *testing.T, g *Gate, callID string) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for !slices.Contains(g.Waiting(), callID) {
		if time.Now().After(deadline) {
			t.Fatalf("%s never started waiting", callID)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestGateDecide(t *testing.T) {
	for _, approve := range []bool{true, false} {
		var g Gate
		done := make(chan bool)
		go func() {
			ok, err := g.Wait(t.Context(), "c1")
			if err != nil {
				t.Error(err)
			}
			done <- ok
		}()
		waitUntilWaiting(t, &g, "c1")
		if err := g.Decide("c1", approve); err != nil {
			t.Fatal(err)
		}
		if got := <-done; got != approve {
			t.Errorf("Wait() = %v, want %v", got, approve)
		}
		if len(g.Waiting()) != 0 {
			t.Errorf("Waiting() = %v after a decision", g.Waiting())
		}
	}
}

func TestGateErrors(t *testing.T) {
	var g Gate
	if err := g.Decide("nobody", true); !errors.Is(err, ErrNotWaiting) {
		t.Errorf("Decide() of no call = %v, want ErrNotWaiting", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error)
	go func() {
		_, err := g.Wait(ctx, "c1")
		done <- err
	}()
	waitUntilWaiting(t, &g, "c1")
	if _, err := g.Wait(t.Context(), "c1"); err == nil {
		t.Error("a second Wait() on the same ID succeeded")
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("Wait() after cancel = %v, want context.Canceled", err)
	}
	if err := g.Decide("c1", true); !errors.Is(err, ErrNotWaiting) {
		t.Errorf("Decide() after cancel = %v, want ErrNotWaiting", err)
	}
}
