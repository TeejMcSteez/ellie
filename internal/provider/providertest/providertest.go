// Package providertest is the contract every provider.Provider must meet.
// An implementation's tests call Run with a Harness that can produce each
// Scenario; Run checks streaming order, tool call assembly, error mapping
// and cancellation the same way for all of them.
//
// HTTP providers build their Harness with HTTP, which serves a fixture
// response per scenario from a local test server.
package providertest

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"ellie/internal/provider"
)

// Scenario names one model response the contract checks.
type Scenario string

// The scenarios. Each comment says what the response must contain.
const (
	// Text: "Hello, world." in one or more pieces, then StopEnd with usage
	// of 12 input and 5 output tokens.
	Text Scenario = "text"
	// ToolCall: "Let me check.", then a call to get_weather with input
	// {"city":"Paris"}, then StopToolUse.
	ToolCall Scenario = "tool_call"
	// TwoToolCalls: calls to get_weather for Paris and then Rome, then
	// StopToolUse.
	TwoToolCalls Scenario = "two_tool_calls"
	// MaxTokens: "Hello", then StopMaxTokens.
	MaxTokens Scenario = "max_tokens"
	// RateLimited: the API refuses the request with status 429.
	RateLimited Scenario = "rate_limited"
	// BadRequest: the API refuses the request with status 400.
	BadRequest Scenario = "bad_request"
	// StreamError: "Hel", then the API reports an error inside the stream.
	StreamError Scenario = "stream_error"
	// Truncated: "Hel", then the stream ends without the model stopping.
	Truncated Scenario = "truncated"
	// Hang: the API accepts the request and then sends nothing.
	Hang Scenario = "hang"
)

// Scenarios lists every scenario a Harness must handle.
var Scenarios = []Scenario{Text, ToolCall, TwoToolCalls, MaxTokens, RateLimited, BadRequest, StreamError, Truncated, Hang}

// Harness makes a provider that answers every request with the response
// for one scenario.
type Harness func(t *testing.T, s Scenario) provider.Provider

// Fixture is the HTTP response an API sends for a scenario.
type Fixture struct {
	Status      int // 0 means 200
	ContentType string
	Body        string
}

// HTTP returns a Harness for a provider that talks HTTP. fixtures must have
// an entry for every scenario except Hang, which HTTP serves itself; newProvider
// makes the provider under test for a server at baseURL.
func HTTP(fixtures map[Scenario]Fixture, newProvider func(baseURL string) provider.Provider) Harness {
	return func(t *testing.T, s Scenario) provider.Provider {
		t.Helper()
		var handler http.HandlerFunc
		if s == Hang {
			handler = func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				w.(http.Flusher).Flush()
				<-r.Context().Done()
			}
		} else {
			f, ok := fixtures[s]
			if !ok {
				t.Fatalf("no fixture for scenario %s", s)
			}
			handler = func(w http.ResponseWriter, _ *http.Request) {
				if f.ContentType != "" {
					w.Header().Set("Content-Type", f.ContentType)
				}
				if f.Status != 0 {
					w.WriteHeader(f.Status)
				}
				_, _ = w.Write([]byte(f.Body))
			}
		}
		srv := httptest.NewServer(handler)
		t.Cleanup(srv.Close)
		return newProvider(srv.URL)
	}
}

// LoadFixtures reads the fixtures of an HTTP provider from dir:
// <scenario>.<ext> for each scenario that streams, served with status 200
// and contentType, and rate_limited.json and bad_request.json, served with
// status 429 and 400.
func LoadFixtures(t *testing.T, dir, ext, contentType string) map[Scenario]Fixture {
	t.Helper()
	fixtures := make(map[Scenario]Fixture)
	for _, s := range Scenarios {
		f := Fixture{ContentType: contentType}
		file := string(s) + ext
		switch s {
		case Hang:
			continue
		case RateLimited:
			f = Fixture{Status: http.StatusTooManyRequests, ContentType: "application/json"}
			file = string(s) + ".json"
		case BadRequest:
			f = Fixture{Status: http.StatusBadRequest, ContentType: "application/json"}
			file = string(s) + ".json"
		}
		body, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil {
			t.Fatal(err)
		}
		f.Body = string(body)
		fixtures[s] = f
	}
	return fixtures
}

// request is what Run sends; providers ignore its content in these tests,
// but it is complete so that request encoding runs too.
var request = provider.Request{
	Model:     "test-model",
	System:    "You are terse.",
	MaxTokens: 256,
	Messages: []provider.Message{
		provider.TextMessage(provider.RoleUser, "What is the weather in Paris?"),
	},
	Tools: []provider.ToolDef{{
		Name:        "get_weather",
		Description: "Current weather for a city.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}`),
	}},
}

// result is everything a stream yielded.
type result struct {
	text  string
	calls []provider.ToolCall
	stop  provider.StopReason
	usage *provider.Usage
	err   error
}

// collect drains a stream and checks the ordering rules that hold for every
// scenario: nothing follows the Stop delta or an error, and every tool call
// is complete.
func collect(t *testing.T, ctx context.Context, p provider.Provider) result {
	t.Helper()
	var r result
	for d, err := range p.Stream(ctx, request) {
		// t.Errorf, not t.Fatalf: collect may run outside the test's goroutine.
		if r.stop != "" {
			t.Errorf("stream yielded %+v, %v after the Stop delta", d, err)
			return r
		}
		if r.err != nil {
			t.Errorf("stream yielded %+v, %v after an error", d, err)
			return r
		}
		if err != nil {
			r.err = err
			continue
		}
		r.text += d.Text
		if c := d.ToolCall; c != nil {
			if c.ID == "" || c.Name == "" {
				t.Errorf("tool call without ID or name: %+v", c)
			}
			var obj map[string]any
			if err := json.Unmarshal(c.Input, &obj); err != nil {
				t.Errorf("tool call %s input %s is not a JSON object: %v", c.Name, c.Input, err)
			}
			r.calls = append(r.calls, *c)
		}
		if d.Usage != nil {
			r.usage = d.Usage
		}
		r.stop = d.Stop
	}
	return r
}

// Run checks p's behaviour in every scenario.
func Run(t *testing.T, h Harness) {
	t.Run("text", func(t *testing.T) {
		r := collect(t, t.Context(), h(t, Text))
		if r.err != nil {
			t.Fatal(r.err)
		}
		if r.text != "Hello, world." || len(r.calls) != 0 || r.stop != provider.StopEnd {
			t.Errorf("got text %q, calls %v, stop %q; want %q and StopEnd", r.text, r.calls, r.stop, "Hello, world.")
		}
		want := provider.Usage{InputTokens: 12, OutputTokens: 5}
		if r.usage == nil || *r.usage != want {
			t.Errorf("usage = %+v, want %+v", r.usage, want)
		}
	})

	t.Run("tool call", func(t *testing.T) {
		r := collect(t, t.Context(), h(t, ToolCall))
		if r.err != nil {
			t.Fatal(r.err)
		}
		if r.text != "Let me check." || r.stop != provider.StopToolUse || len(r.calls) != 1 {
			t.Fatalf("got text %q, calls %v, stop %q", r.text, r.calls, r.stop)
		}
		checkCall(t, r.calls[0], "get_weather", `{"city":"Paris"}`)
	})

	t.Run("two tool calls", func(t *testing.T) {
		r := collect(t, t.Context(), h(t, TwoToolCalls))
		if r.err != nil {
			t.Fatal(r.err)
		}
		if r.stop != provider.StopToolUse || len(r.calls) != 2 {
			t.Fatalf("got calls %v, stop %q", r.calls, r.stop)
		}
		checkCall(t, r.calls[0], "get_weather", `{"city":"Paris"}`)
		checkCall(t, r.calls[1], "get_weather", `{"city":"Rome"}`)
		if r.calls[0].ID == r.calls[1].ID {
			t.Errorf("both calls have ID %q", r.calls[0].ID)
		}
	})

	t.Run("max tokens", func(t *testing.T) {
		r := collect(t, t.Context(), h(t, MaxTokens))
		if r.err != nil {
			t.Fatal(r.err)
		}
		if r.text != "Hello" || r.stop != provider.StopMaxTokens {
			t.Errorf("got text %q, stop %q; want Hello and StopMaxTokens", r.text, r.stop)
		}
	})

	for _, tt := range []struct {
		s         Scenario
		status    int
		retryable bool
	}{
		{RateLimited, http.StatusTooManyRequests, true},
		{BadRequest, http.StatusBadRequest, false},
	} {
		t.Run(string(tt.s), func(t *testing.T) {
			r := collect(t, t.Context(), h(t, tt.s))
			perr, ok := errors.AsType[*provider.Error](r.err)
			if !ok {
				t.Fatalf("error = %v, want a *provider.Error", r.err)
			}
			if perr.Status != tt.status || perr.Retryable != tt.retryable || perr.Message == "" {
				t.Errorf("error = %+v, want status %d, retryable %v and a message", perr, tt.status, tt.retryable)
			}
			if r.text != "" || r.stop != "" {
				t.Errorf("got text %q and stop %q before the error", r.text, r.stop)
			}
		})
	}

	t.Run("stream error", func(t *testing.T) {
		r := collect(t, t.Context(), h(t, StreamError))
		if _, ok := errors.AsType[*provider.Error](r.err); !ok {
			t.Fatalf("error = %v, want a *provider.Error", r.err)
		}
		if r.text != "Hel" || r.stop != "" {
			t.Errorf("got text %q and stop %q, want Hel and no stop", r.text, r.stop)
		}
	})

	t.Run("truncated", func(t *testing.T) {
		r := collect(t, t.Context(), h(t, Truncated))
		if r.err == nil || r.stop != "" {
			t.Errorf("got error %v and stop %q, want an error and no stop", r.err, r.stop)
		}
		if r.text != "Hel" {
			t.Errorf("text = %q, want Hel", r.text)
		}
	})

	t.Run("cancel while waiting", func(t *testing.T) {
		p := h(t, Hang)
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(50*time.Millisecond, cancel)
		done := make(chan result, 1)
		go func() { done <- collect(t, ctx, p) }()
		select {
		case r := <-done:
			if !errors.Is(r.err, context.Canceled) {
				t.Errorf("error = %v, want one wrapping context.Canceled", r.err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("stream did not end after its context was canceled")
		}
	})

	t.Run("canceled before sending", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		r := collect(t, ctx, h(t, Text))
		if !errors.Is(r.err, context.Canceled) {
			t.Errorf("error = %v, want one wrapping context.Canceled", r.err)
		}
	})

	t.Run("break early", func(t *testing.T) {
		// Leaving the loop must end the stream quietly; an implementation
		// that calls yield again makes the range statement panic.
		n := 0
		for range h(t, Text).Stream(t.Context(), request) {
			n++
			break
		}
		if n != 1 {
			t.Errorf("loop ran %d times, want 1", n)
		}
	})
}

// checkCall compares a call's name and input, ignoring JSON spacing.
func checkCall(t *testing.T, c provider.ToolCall, name, input string) {
	t.Helper()
	var got, want any
	if err := json.Unmarshal(c.Input, &got); err != nil {
		t.Fatalf("call input %s: %v", c.Input, err)
	}
	if err := json.Unmarshal([]byte(input), &want); err != nil {
		t.Fatal(err)
	}
	if c.Name != name || !reflect.DeepEqual(got, want) {
		t.Errorf("call = %s %s, want %s %s", c.Name, strings.TrimSpace(string(c.Input)), name, input)
	}
}

// AssertJSONFile fails the test unless got is the same JSON as the content
// of file, ignoring spacing and key order. Provider tests use it to compare
// a request body with a golden file.
func AssertJSONFile(t *testing.T, got []byte, file string) {
	t.Helper()
	wantData, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("body %s: %v", got, err)
	}
	if err := json.Unmarshal(wantData, &w); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	if !reflect.DeepEqual(g, w) {
		t.Errorf("body\n got %s\nwant %s", got, wantData)
	}
}

// Capture starts a server that records the first request it gets and
// answers it with status 400, so that a provider's request encoding can be
// checked without a response to parse. It returns the server's URL and a
// function that returns the recorded request and body.
func Capture(t *testing.T) (url string, captured func() (*http.Request, []byte)) {
	t.Helper()
	var (
		req  *http.Request
		body []byte
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		req = r
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() (*http.Request, []byte) {
		if req == nil {
			t.Fatal("no request was sent")
		}
		return req, body
	}
}
