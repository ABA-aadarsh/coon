package dotenv

import (
	"reflect"
	"strings"
	"testing"
)

func TestSplitLocal(t *testing.T) {
	raw := "# coon:managed app=a env=dev rev=1\n" +
		GeneratedLine + "\n" +
		"K=1\n" +
		"\n" +
		LocalMarkerLine + "\n" +
		"L=2\n" +
		"# coon:local — a second marker normalizes away\n" +
		"M=3\n"

	managed, local, present := SplitLocal(raw)
	if !present {
		t.Fatal("markerPresent = false, want true")
	}
	if !strings.Contains(managed, "K=1") || strings.Contains(managed, LocalMarkerLine) {
		t.Errorf("managed = %q", managed)
	}
	if want := []string{"L=2", "M=3"}; !reflect.DeepEqual(local, want) {
		t.Errorf("local = %#v, want %#v", local, want)
	}
}

func TestSplitLocalWithoutMarker(t *testing.T) {
	raw := "# coon:managed app=a env=dev rev=1\nA=1\n"
	managed, local, present := SplitLocal(raw)
	if present || local != nil {
		t.Fatalf("present = %v, local = %#v; want none", present, local)
	}
	if managed != raw {
		t.Errorf("managed = %q, want the whole input", managed)
	}
}

func TestSplitLocalTrimsTrailingNewline(t *testing.T) {
	raw := "A=1\n" + LocalMarkerLine + "\nL=2\n"
	_, local, _ := SplitLocal(raw)
	if want := []string{"L=2"}; !reflect.DeepEqual(local, want) {
		t.Errorf("local = %#v, want %#v", local, want)
	}
}

func TestRenderDropsEmptyMarker(t *testing.T) {
	got := Render("a", "dev", 3, map[string]string{"K": "1"}, nil)
	want := "# coon:managed app=a env=dev rev=3\n" + GeneratedLine + "\nK=1\n"
	if got != want {
		t.Errorf("Render = %q, want %q", got, want)
	}
}

func TestRenderWithLocalSection(t *testing.T) {
	got := Render("a", "dev", 3, map[string]string{"K": "1"}, []string{"L=2"})
	want := "# coon:managed app=a env=dev rev=3\n" + GeneratedLine + "\n" +
		"K=1\n" +
		"\n" +
		LocalMarkerLine + "\n" +
		"L=2\n"
	if got != want {
		t.Errorf("Render = %q, want %q", got, want)
	}

	managed, local, present := SplitLocal(got)
	if !present || !reflect.DeepEqual(local, []string{"L=2"}) || !strings.Contains(managed, "K=1") {
		t.Errorf("SplitLocal(Render) = (%q, %#v, %v)", managed, local, present)
	}
}

func TestShadowCommentRoundTrip(t *testing.T) {
	tests := []struct {
		key   string
		value string
		rev   int
	}{
		{key: "API_URL", value: "https://server.example.com", rev: 5},
		{key: "TOKEN", value: "two words # hash $dollar", rev: 12},
		{key: "TRICKY", value: "x (server rev 9)", rev: 1},
		{key: "MULTI", value: "line1\nline2", rev: 3},
	}
	for _, tt := range tests {
		line := BuildShadowComment(tt.key, SerializeValue(tt.value), tt.rev)
		key, value, rev, ok := ParseShadowComment(line)
		if !ok || key != tt.key || value != tt.value || rev != tt.rev {
			t.Errorf("ParseShadowComment(%q) = (%q, %q, %d, %v), want (%q, %q, %d)",
				line, key, value, rev, ok, tt.key, tt.value, tt.rev)
		}
	}
}

func TestShadowCommentExactFormat(t *testing.T) {
	got := BuildShadowComment("API_URL", SerializeValue("https://server.example.com"), 5)
	want := "# coon:shadowed API_URL=https://server.example.com (server rev 5)"
	if got != want {
		t.Errorf("BuildShadowComment = %q, want %q", got, want)
	}

	quoted := BuildShadowComment("API_URL", SerializeValue("two words"), 5)
	wantQuoted := `# coon:shadowed API_URL="two words" (server rev 5)`
	if quoted != wantQuoted {
		t.Errorf("BuildShadowComment = %q, want %q", quoted, wantQuoted)
	}
}

func TestParseShadowCommentRejectsOtherLines(t *testing.T) {
	for _, line := range []string{
		"API_URL=http://localhost:3000",
		"# coon:local — keys below are local-only",
		"# coon:shadowed API_URL=http://x (rev 5)",
		"# coon:shadowed 1BAD=x (server rev 5)",
		`# coon:shadowed A="unterminated (server rev 5)`,
	} {
		if _, _, _, ok := ParseShadowComment(line); ok {
			t.Errorf("ParseShadowComment(%q) reported ok", line)
		}
	}
}
