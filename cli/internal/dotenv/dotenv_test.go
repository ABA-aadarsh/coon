package dotenv

import (
	"errors"
	"fmt"
	"math/rand"
	"reflect"
	"testing"
)

func TestSerializeValue(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  string
	}{
		{name: "empty", value: "", want: ""},
		{name: "bare word", value: "plain", want: "plain"},
		{name: "bare url", value: "https://example.com:8080/a-b_c.d/@x", want: "https://example.com:8080/a-b_c.d/@x"},
		{name: "bare number", value: "123", want: "123"},
		{name: "query url", value: "postgres://appuser:s3cr3t@db.internal:5432/prod?sslmode=require&connect_timeout=5", want: `"postgres://appuser:s3cr3t@db.internal:5432/prod?sslmode=require&connect_timeout=5"`},
		{name: "base64 secret", value: "abc+def/ghi==", want: `"abc+def/ghi=="`},
		{name: "comma list", value: "red,green,blue", want: `"red,green,blue"`},
		{name: "space", value: "two words", want: `"two words"`},
		{name: "hash", value: "#not-a-comment", want: `"#not-a-comment"`},
		{name: "dollar", value: "$VAR", want: `"\$VAR"`},
		{name: "embedded dollar", value: "a$b", want: `"a\$b"`},
		{name: "double quote", value: `say "hi"`, want: `'say "hi"'`},
		{name: "backslash", value: `back\slash`, want: `'back\slash'`},
		{name: "quote and apostrophe", value: `it's "quoted"`, want: `"it's \"quoted\""`},
		{name: "dollar and quote", value: `$HOME "x"`, want: `"\$HOME \"x\""`},
		{name: "newline", value: "a\nb", want: `"a\nb"`},
		{name: "carriage return", value: "a\rb", want: `"a\rb"`},
		{name: "tab", value: "a\tb", want: "'a\tb'"},
		{name: "apostrophe and tab", value: "it's\tok", want: "\"it's\tok\""},
		{name: "newline and tab", value: "line1\nline2\tindented", want: "\"line1\\nline2\tindented\""},
		{name: "unicode", value: "ünïcode", want: `"ünïcode"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := SerializeValue(tt.value); got != tt.want {
				t.Errorf("SerializeValue(%q) = %q, want %q", tt.value, got, tt.want)
			}
		})
	}
}

// TestSerializeValueCompatibilityForms pins the escape-avoidance forms: values
// with a double quote, backslash or tab (and no apostrophe, line break, CR or
// dollar) are single-quoted literally, and tabs inside double quotes are
// emitted as a raw tab byte rather than "\t", because common dotenv parsers do
// not decode those escapes.
func TestSerializeValueCompatibilityForms(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  string
	}{
		{name: "double quote", value: `say "hello" to prod`, want: `'say "hello" to prod'`},
		{name: "windows path", value: `C:\Users\app\config`, want: `'C:\Users\app\config'`},
		{name: "tab only", value: "line1\tindented", want: "'line1\tindented'"},
		{name: "newline keeps double quotes", value: "line1\nline2\tindented", want: "\"line1\\nline2\tindented\""},
		{name: "apostrophe keeps double quotes", value: "it's\tok", want: "\"it's\tok\""},
		{name: "dollar keeps escaped double quotes", value: "$HOME/config/app.yaml", want: `"\$HOME/config/app.yaml"`},
		{name: "apostrophe and quote", value: `it's "quoted"`, want: `"it's \"quoted\""`},
		{name: "dollar and quote", value: `$HOME "x"`, want: `"\$HOME \"x\""`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := SerializeValue(tt.value)
			if got != tt.want {
				t.Errorf("SerializeValue(%q) = %q, want %q", tt.value, got, tt.want)
			}
			parsed, err := Parse("KEY="+got+"\n", nil)
			if err != nil {
				t.Fatalf("Parse(serialized %q): %v", got, err)
			}
			if parsed["KEY"] != tt.value {
				t.Errorf("roundtrip = %q, want %q", parsed["KEY"], tt.value)
			}
		})
	}
}

func TestSerializeSortsKeys(t *testing.T) {
	got := Serialize(map[string]string{"b": "2", "A": "1", "c": "3"})
	want := "A=1\nb=2\nc=3\n"
	if got != want {
		t.Errorf("Serialize = %q, want %q", got, want)
	}
	if got := Serialize(nil); got != "" {
		t.Errorf("Serialize(nil) = %q, want empty", got)
	}
}

func TestParse(t *testing.T) {
	raw := "# comment line\n" +
		"\n" +
		"A=plain\n" +
		"export B=exported\n" +
		"C=\"two words\"\n" +
		"D='single $literal'\n" +
		"E=\n" +
		"F= spaced \n" +
		"G=\"esc \\$x \\n \\t \\\\ \\\" \\q\"\n" +
		"H=a#notcomment\n"

	got, err := Parse(raw, nil)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	want := map[string]string{
		"A": "plain",
		"B": "exported",
		"C": "two words",
		"D": "single $literal",
		"E": "",
		"F": "spaced",
		"G": "esc $x \n \t \\ \" q",
		"H": "a#notcomment",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Parse = %#v\nwant %#v", got, want)
	}
}

// TestParseWhitespaceBeforeQuotedValue is the regression for the push
// corruption bug: whitespace between "=" and an opening quote must be trimmed
// BEFORE the quoted/unquoted decision, so `KEY = "admin"` stores admin — not
// the literal "admin" with quotes. Whitespace inside quotes is preserved.
func TestParseWhitespaceBeforeQuotedValue(t *testing.T) {
	tests := []struct {
		line string
		want string
	}{
		{`KEY = "admin"`, "admin"},
		{`KEY= "admin"`, "admin"},
		{"KEY =\t\"admin\"", "admin"},
		{`KEY = 'admin'`, "admin"},
		{`KEY = " admin "`, " admin "},
		{`KEY = "a \"b\""`, `a "b"`},
		{`KEY = ""`, ""},
		{`KEY = ''`, ""},
		{`KEY = admin`, "admin"},
	}
	for _, tt := range tests {
		got, err := Parse(tt.line+"\n", nil)
		if err != nil {
			t.Errorf("Parse(%q): %v", tt.line, err)
			continue
		}
		if got["KEY"] != tt.want {
			t.Errorf("Parse(%q)[KEY] = %q, want %q", tt.line, got["KEY"], tt.want)
		}
	}
}

func TestParseCRLF(t *testing.T) {
	raw := "# comment\r\nA=1\r\nB=\"two words\"\r\n"
	got, err := Parse(raw, nil)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	want := map[string]string{"A": "1", "B": "two words"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Parse = %#v, want %#v", got, want)
	}
}

func TestParseErrors(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		line int
		msg  string
	}{
		{name: "no equals", raw: "A=1\nbroken\nB=2\n", line: 2, msg: "invalid line 2: no '='"},
		{name: "bad key", raw: "1BAD=x\n", line: 1, msg: `invalid line 1: invalid key "1BAD"`},
		{name: "unterminated double", raw: "A=\"x\n", line: 1, msg: "invalid line 1: unterminated double-quoted value"},
		{name: "unterminated after leading space", raw: "A= \"x\n", line: 1, msg: "invalid line 1: unterminated double-quoted value"},
		{name: "unterminated single", raw: "A='x\n", line: 1, msg: "invalid line 1: unterminated single-quoted value"},
		{name: "trailing text", raw: "A=\"x\" junk\n", line: 1, msg: "invalid line 1: unexpected text after quoted value"},
		{name: "line after comments", raw: "# c\n\nA=1\nBAD\n", line: 4, msg: "invalid line 4: no '='"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse(tt.raw, nil)
			if err == nil {
				t.Fatalf("Parse(%q) = nil error", tt.raw)
			}
			if err.Error() != tt.msg {
				t.Errorf("Parse error = %q, want %q", err.Error(), tt.msg)
			}
			var parseErr *ParseError
			if !errors.As(err, &parseErr) {
				t.Fatalf("error %v is not a *ParseError", err)
			}
			if parseErr.Line != tt.line {
				t.Errorf("ParseError.Line = %d, want %d", parseErr.Line, tt.line)
			}
		})
	}
}

func TestParseDuplicateLastWinsAndWarns(t *testing.T) {
	var warned []string
	got, err := Parse("A=1\nB=2\nA=3\n", func(key string) { warned = append(warned, key) })
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got["A"] != "3" {
		t.Errorf("A = %q, want the last occurrence", got["A"])
	}
	if !reflect.DeepEqual(warned, []string{"A"}) {
		t.Errorf("warned = %v, want [A]", warned)
	}
}

// TestRoundTripProperty is the roundtrip fuzz case from plans/13-cli-testing.md:
// random values survive Serialize → Parse unchanged, and so does the exact
// serialized text.
func TestRoundTripProperty(t *testing.T) {
	alphabet := []rune("ab AB01_-.@:/#$ \t\n\r\\\"'=ü→?&+,;%!~()[]{}<>|")
	rng := rand.New(rand.NewSource(20261129))

	for i := 0; i < 500; i++ {
		values := make(map[string]string, 4)
		for k := 0; k < 4; k++ {
			runes := make([]rune, rng.Intn(12))
			for j := range runes {
				runes[j] = alphabet[rng.Intn(len(alphabet))]
			}
			values[fmt.Sprintf("KEY_%d_%d", i, k)] = string(runes)
		}

		serialized := Serialize(values)
		parsed, err := Parse(serialized, nil)
		if err != nil {
			t.Fatalf("Parse(Serialize(%#v)): %v", values, err)
		}
		if !reflect.DeepEqual(parsed, values) {
			t.Fatalf("roundtrip mismatch: parse = %#v, want %#v", parsed, values)
		}
		if again := Serialize(parsed); again != serialized {
			t.Fatalf("re-serialize = %q, want %q", again, serialized)
		}
	}
}

func TestDollarVarStaysLiteral(t *testing.T) {
	in := map[string]string{"HOME_DIR": "$HOME/x", "MIXED": "pre$VAR/post"}
	parsed, err := Parse(Serialize(in), nil)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if !reflect.DeepEqual(parsed, in) {
		t.Errorf("roundtrip = %#v, want %#v", parsed, in)
	}
}

func TestLineKey(t *testing.T) {
	tests := []struct {
		line    string
		wantKey string
		wantOK  bool
	}{
		{line: "A=1", wantKey: "A", wantOK: true},
		{line: "  A = 1 ", wantKey: "A", wantOK: true},
		{line: "export A=1", wantKey: "A", wantOK: true},
		{line: "# A=1", wantOK: false},
		{line: "", wantOK: false},
		{line: "no equals", wantOK: false},
		{line: "1BAD=1", wantOK: false},
		{line: "exported=1", wantKey: "exported", wantOK: true},
	}
	for _, tt := range tests {
		key, ok := LineKey(tt.line)
		if key != tt.wantKey || ok != tt.wantOK {
			t.Errorf("LineKey(%q) = (%q, %v), want (%q, %v)", tt.line, key, ok, tt.wantKey, tt.wantOK)
		}
	}
}
