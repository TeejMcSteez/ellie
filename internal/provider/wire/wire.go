// Package wire holds the HTTP plumbing shared by the provider
// implementations: posting a JSON request, turning an error response into a
// *provider.Error, and reading server-sent events and newline-delimited
// JSON. It knows no vendor's message format.
package wire

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"strings"

	"ellie/internal/provider"
)

// maxErrorBody is how much of an error response is read for its message.
const maxErrorBody = 64 << 10

// maxLine is the longest line a stream may send.
const maxLine = 4 << 20

// Post sends body as JSON to url and returns the response if its status is
// 2xx. Any other status is read and returned as a *provider.Error; the
// caller closes the body of a returned response.
func Post(ctx context.Context, client *http.Client, url string, header http.Header, body any) (*http.Response, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("provider: encode request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("provider: %w", err)
	}
	req.Header = header.Clone()
	if req.Header == nil {
		req.Header = make(http.Header)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, StreamErr(ctx, err)
	}
	if resp.StatusCode/100 == 2 {
		return resp, nil
	}
	defer resp.Body.Close()
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	return nil, &provider.Error{
		Status:    resp.StatusCode,
		Retryable: RetryableStatus(resp.StatusCode),
		Message:   ErrorMessage(msg),
	}
}

// RetryableStatus reports whether a request that failed with status may
// succeed if sent again later.
func RetryableStatus(status int) bool {
	return status == http.StatusTooManyRequests || status == http.StatusRequestTimeout || status >= 500
}

// ErrorMessage finds the human-readable message in an error body. It knows
// the common shapes {"error":{"message":…}}, {"error":"…"} and
// {"message":"…"}, and otherwise returns the body itself, shortened.
func ErrorMessage(body []byte) string {
	var shapes struct {
		Error   json.RawMessage `json:"error"`
		Message string          `json:"message"`
	}
	if json.Unmarshal(body, &shapes) == nil {
		var nested struct {
			Message string `json:"message"`
		}
		var flat string
		switch {
		case json.Unmarshal(shapes.Error, &nested) == nil && nested.Message != "":
			return nested.Message
		case json.Unmarshal(shapes.Error, &flat) == nil && flat != "":
			return flat
		case shapes.Message != "":
			return shapes.Message
		}
	}
	msg := strings.TrimSpace(string(body))
	if len(msg) > 300 {
		msg = msg[:300] + "…"
	}
	if msg == "" {
		msg = "no error message"
	}
	return msg
}

// StreamErr returns the error to yield when sending or reading failed: one
// wrapping ctx.Err() if ctx has ended, so callers can tell cancellation from
// a broken connection, and err otherwise.
func StreamErr(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("provider: %w", ctx.Err())
	}
	return fmt.Errorf("provider: %w", err)
}

// ErrEarlyEOF means a stream ended before the model said it had stopped.
var ErrEarlyEOF = errors.New("provider: stream ended before the model finished")

// Event is one server-sent event.
type Event struct {
	Name string // the event: field, or "" if there was none
	Data string // the data: fields, joined by newlines
}

// Events reads server-sent events from r until it ends.
func Events(r io.Reader) iter.Seq2[Event, error] {
	return func(yield func(Event, error) bool) {
		var (
			e    Event
			data []string
		)
		for line, err := range Lines(r, true) {
			if err != nil {
				yield(Event{}, err)
				return
			}
			s := string(line)
			if s == "" {
				if len(data) > 0 {
					e.Data = strings.Join(data, "\n")
					if !yield(e, nil) {
						return
					}
				}
				e, data = Event{}, nil
				continue
			}
			field, value, _ := strings.Cut(s, ":")
			value = strings.TrimPrefix(value, " ")
			switch field {
			case "event":
				e.Name = value
			case "data":
				data = append(data, value)
			}
			// Comments (lines starting with ':'), id: and retry: are ignored.
		}
		if len(data) > 0 {
			e.Data = strings.Join(data, "\n")
			yield(e, nil)
		}
	}
}

// Lines reads r line by line, without line endings. Empty lines are
// yielded only if keepEmpty is set. A yielded line is valid only until the
// next iteration.
func Lines(r io.Reader, keepEmpty bool) iter.Seq2[[]byte, error] {
	return func(yield func([]byte, error) bool) {
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 64<<10), maxLine)
		for sc.Scan() {
			line := bytes.TrimSuffix(sc.Bytes(), []byte("\r"))
			if len(line) == 0 && !keepEmpty {
				continue
			}
			if !yield(line, nil) {
				return
			}
		}
		if err := sc.Err(); err != nil {
			yield(nil, err)
		}
	}
}

// NewCallID returns a tool call ID for APIs that do not send one.
func NewCallID() string {
	b := make([]byte, 8)
	rand.Read(b) // never returns an error
	return "call_" + hex.EncodeToString(b)
}

// CompleteInput checks a tool call's accumulated input and returns it as a
// JSON object; empty input means no arguments.
func CompleteInput(name string, input []byte) (json.RawMessage, error) {
	input = bytes.TrimSpace(input)
	if len(input) == 0 {
		return json.RawMessage("{}"), nil
	}
	if !json.Valid(input) || input[0] != '{' {
		return nil, &provider.Error{Message: fmt.Sprintf("tool call %s: input is not a JSON object: %.100s", name, input)}
	}
	return json.RawMessage(bytes.Clone(input)), nil
}
