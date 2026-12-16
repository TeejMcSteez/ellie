package wire

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"ellie/internal/provider"
)

func TestEvents(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  []Event
	}{
		{
			name:  "named events",
			input: "event: a\ndata: {\"x\":1}\n\nevent: b\ndata: 2\n\n",
			want:  []Event{{Name: "a", Data: `{"x":1}`}, {Name: "b", Data: "2"}},
		},
		{
			name:  "multi-line data and comments",
			input: ": keep-alive\ndata: one\ndata: two\nid: 7\n\n",
			want:  []Event{{Data: "one\ntwo"}},
		},
		{
			name:  "CRLF and no space after colon",
			input: "data:x\r\n\r\n",
			want:  []Event{{Data: "x"}},
		},
		{
			name:  "last event without blank line",
			input: "data: last",
			want:  []Event{{Data: "last"}},
		},
		{
			name:  "blank lines only",
			input: "\n\n\n",
			want:  nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []Event
			for e, err := range Events(strings.NewReader(tt.input)) {
				if err != nil {
					t.Fatal(err)
				}
				got = append(got, e)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Events() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestLinesSkipsEmpty(t *testing.T) {
	var got []string
	for line, err := range Lines(strings.NewReader("a\n\nb\r\n"), false) {
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, string(line))
	}
	if !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Errorf("Lines() = %q", got)
	}
}

func TestErrorMessage(t *testing.T) {
	tests := []struct {
		body string
		want string
	}{
		{`{"error":{"type":"x","message":"nested"}}`, "nested"},
		{`{"error":"flat"}`, "flat"},
		{`{"message":"top level"}`, "top level"},
		{`upstream timed out`, "upstream timed out"},
		{``, "no error message"},
		{strings.Repeat("x", 400), strings.Repeat("x", 300) + "…"},
	}
	for _, tt := range tests {
		if got := ErrorMessage([]byte(tt.body)); got != tt.want {
			t.Errorf("ErrorMessage(%.40q) = %.40q, want %.40q", tt.body, got, tt.want)
		}
	}
}

func TestRetryableStatus(t *testing.T) {
	for status, want := range map[int]bool{400: false, 401: false, 404: false, 408: true, 429: true, 500: true, 529: true} {
		if got := RetryableStatus(status); got != want {
			t.Errorf("RetryableStatus(%d) = %v, want %v", status, got, want)
		}
	}
}

func TestCompleteInput(t *testing.T) {
	tests := []struct {
		input   string
		want    string
		wantErr bool
	}{
		{input: "", want: "{}"},
		{input: "  ", want: "{}"},
		{input: `{"a":1}`, want: `{"a":1}`},
		{input: `[1]`, wantErr: true},
		{input: `{"a":`, wantErr: true},
	}
	for _, tt := range tests {
		got, err := CompleteInput("f", []byte(tt.input))
		if tt.wantErr {
			if _, ok := errors.AsType[*provider.Error](err); !ok {
				t.Errorf("CompleteInput(%q) error = %v, want a *provider.Error", tt.input, err)
			}
			continue
		}
		if err != nil || string(got) != tt.want {
			t.Errorf("CompleteInput(%q) = %s, %v; want %s", tt.input, got, err, tt.want)
		}
	}
}
