package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/coon/cli/internal/api"
)

func TestWriteRowsAlignment(t *testing.T) {
	var buf bytes.Buffer
	rows := [][]string{
		{"name", "url", "default"},
		{"home", "https://a.example.com", "*"},
		{"work", "https://b.example.com", ""},
	}
	if err := writeRows(&buf, rows); err != nil {
		t.Fatalf("writeRows: %v", err)
	}
	want := "name  url                    default\n" +
		"home  https://a.example.com  *\n" +
		"work  https://b.example.com\n"
	if got := buf.String(); got != want {
		t.Errorf("writeRows output =\n%q\nwant\n%q", got, want)
	}
}

func TestWriteRowsTruncatesAtTerminalWidth(t *testing.T) {
	t.Setenv("COLUMNS", "24")
	var buf bytes.Buffer
	long := strings.Repeat("x", 60)
	if err := writeRows(&buf, [][]string{{"key", "value"}, {"a", long}}); err != nil {
		t.Fatalf("writeRows: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("writeRows wrapped into %d lines: %q", len(lines), buf.String())
	}
	for _, line := range lines {
		if n := len([]rune(line)); n > 24 {
			t.Errorf("line %q is %d runes, want <= 24", line, n)
		}
	}
	if !strings.HasSuffix(lines[1], "...") {
		t.Errorf("truncated line %q has no clip marker", lines[1])
	}
}

func TestWriteRowsEmpty(t *testing.T) {
	var buf bytes.Buffer
	if err := writeRows(&buf, nil); err != nil {
		t.Fatalf("writeRows: %v", err)
	}
	if buf.Len() != 0 {
		t.Errorf("writeRows(nil) wrote %q", buf.String())
	}
}

func TestTruncate(t *testing.T) {
	tests := []struct {
		in    string
		width int
		want  string
	}{
		{in: "short", width: 10, want: "short"},
		{in: "exactly10!", width: 10, want: "exactly10!"},
		{in: "0123456789abcdef", width: 10, want: "0123456..."},
		{in: "abcdef", width: 3, want: "abc"},
		{in: "abcdef", width: 0, want: ""},
	}
	for _, tt := range tests {
		if got := truncate(tt.in, tt.width); got != tt.want {
			t.Errorf("truncate(%q, %d) = %q, want %q", tt.in, tt.width, got, tt.want)
		}
	}
}

func TestWriteJSON(t *testing.T) {
	var buf bytes.Buffer
	if err := writeJSON(&buf, map[string]string{"b": "2", "a": "1"}); err != nil {
		t.Fatalf("writeJSON: %v", err)
	}
	want := "{\n  \"a\": \"1\",\n  \"b\": \"2\"\n}\n"
	if got := buf.String(); got != want {
		t.Errorf("writeJSON =\n%q\nwant\n%q", got, want)
	}
}

func TestLabelLine(t *testing.T) {
	tests := []struct{ label, value, want string }{
		{"email", "a@b.com", "email:   a@b.com"},
		{"role", "user", "role:    user"},
		{"scopes", "acme (r/w: api)", "scopes:  acme (r/w: api)"},
	}
	for _, tt := range tests {
		if got := labelLine(tt.label, tt.value); got != tt.want {
			t.Errorf("labelLine(%q, %q) = %q, want %q", tt.label, tt.value, got, tt.want)
		}
	}
}

func TestAccessFlagsAndAppList(t *testing.T) {
	flags := []struct {
		read, write bool
		want        string
	}{
		{true, true, "r/w"},
		{true, false, "r"},
		{false, true, "w"},
		{false, false, "-"},
	}
	for _, tt := range flags {
		if got := accessFlags(tt.read, tt.write); got != tt.want {
			t.Errorf("accessFlags(%v, %v) = %q, want %q", tt.read, tt.write, got, tt.want)
		}
	}
	if got := appList(nil); got != "all" {
		t.Errorf("appList(nil) = %q, want all", got)
	}
	if got := appList([]string{"a1", "a2"}); got != "a1,a2" {
		t.Errorf("appList = %q", got)
	}
}

func TestScopesLine(t *testing.T) {
	user := api.User{Role: "user"}
	admin := api.User{Role: "admin"}
	scopes := []api.ScopeSummary{
		{ProjectName: "acme", CanRead: true, CanWrite: true, AppIDs: []string{"api"}},
		{ProjectName: "other", CanRead: true, AppIDs: nil},
	}
	tests := []struct {
		name   string
		user   api.User
		scopes []api.ScopeSummary
		want   string
	}{
		{name: "multiple", user: user, scopes: scopes, want: "acme (r/w: api) | other (r: all)"},
		{name: "user without scopes", user: user, want: "(none)"},
		{name: "admin bypass", user: admin, want: "(none — role bypass)"},
		{name: "owner bypass", user: api.User{Role: "owner"}, want: "(none — role bypass)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := scopesLine(tt.user, tt.scopes); got != tt.want {
				t.Errorf("scopesLine = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestDetailsSummary(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{name: "empty", raw: "", want: ""},
		{name: "null", raw: "null", want: ""},
		{name: "object", raw: `{"reason":"name_exists"}`, want: "reason=name_exists"},
		{name: "number", raw: `{"currentRevision":12}`, want: "currentRevision=12"},
		{name: "sorted keys", raw: `{"b":true,"a":1}`, want: "a=1, b=true"},
		{
			name: "field errors",
			raw:  `[{"path":"appIds","message":"unknown app"},{"path":"","message":"bad"}]`,
			want: "appIds: unknown app; bad",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := detailsSummary(json.RawMessage(tt.raw)); got != tt.want {
				t.Errorf("detailsSummary(%s) = %q, want %q", tt.raw, got, tt.want)
			}
		})
	}
}

func TestMetaSummary(t *testing.T) {
	tests := []struct {
		raw  string
		want string
	}{
		{raw: "", want: "-"},
		{raw: "null", want: "-"},
		{raw: `{ "revision": 7 }`, want: `{"revision":7}`},
	}
	for _, tt := range tests {
		if got := metaSummary(json.RawMessage(tt.raw)); got != tt.want {
			t.Errorf("metaSummary(%q) = %q, want %q", tt.raw, got, tt.want)
		}
	}
}

func TestFailureFormatsAPIErrors(t *testing.T) {
	apiErr := &api.Error{
		Code:       "CONFLICT",
		Message:    "revision mismatch",
		Details:    json.RawMessage(`{"currentRevision":12}`),
		HTTPStatus: 409,
	}
	err := failure(apiErr)
	if got, want := ExitCodeFor(err), ExitConflict; got != want {
		t.Errorf("exit code = %d, want %d", got, want)
	}
	if got, want := err.Error(), "CONFLICT revision mismatch (currentRevision=12)"; got != want {
		t.Errorf("message = %q, want %q", got, want)
	}

	plain := failure(errors.New("bad config"))
	if got, want := ExitCodeFor(plain), ExitFailure; got != want {
		t.Errorf("plain error exit code = %d, want %d", got, want)
	}
	if got, want := plain.Error(), "bad config"; got != want {
		t.Errorf("plain message = %q, want %q", got, want)
	}
	if failure(nil) != nil {
		t.Error("failure(nil) != nil")
	}
}

func TestErrorLine(t *testing.T) {
	var buf bytes.Buffer
	ErrorLine(&buf, &api.Error{Code: "FORBIDDEN", Message: "not admin", HTTPStatus: 403})
	if got, want := buf.String(), "error: FORBIDDEN not admin\n"; got != want {
		t.Errorf("ErrorLine = %q, want %q", got, want)
	}
	buf.Reset()
	ErrorLine(&buf, errors.New("boom"))
	if got, want := buf.String(), "error: boom\n"; got != want {
		t.Errorf("ErrorLine = %q, want %q", got, want)
	}
	buf.Reset()
	ErrorLine(&buf, nil)
	if buf.Len() != 0 {
		t.Errorf("ErrorLine(nil) wrote %q", buf.String())
	}
}

func TestFormatTimestamps(t *testing.T) {
	if got := formatDate(0); got != "-" {
		t.Errorf("formatDate(0) = %q, want -", got)
	}
	if got := formatDate(1704067200000); got != "2024-01-01" {
		t.Errorf("formatDate = %q, want 2024-01-01", got)
	}
	if got := formatTimestamp(0); got != "-" {
		t.Errorf("formatTimestamp(0) = %q, want -", got)
	}
	if got := formatTimestamp(1704067200000); got != "2024-01-01T00:00:00Z" {
		t.Errorf("formatTimestamp = %q", got)
	}
}

func TestTerminalWidthFallsBack(t *testing.T) {
	t.Setenv("COLUMNS", "")
	if got := terminalWidth(); got != fallbackWidth {
		t.Errorf("terminalWidth() = %d, want %d", got, fallbackWidth)
	}
	t.Setenv("COLUMNS", "133")
	if got := terminalWidth(); got != 133 {
		t.Errorf("terminalWidth() = %d, want 133", got)
	}
	t.Setenv("COLUMNS", "not-a-number")
	if got := terminalWidth(); got != fallbackWidth {
		t.Errorf("terminalWidth() = %d, want %d", got, fallbackWidth)
	}
}
