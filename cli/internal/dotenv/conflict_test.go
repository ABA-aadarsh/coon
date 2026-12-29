package dotenv

import (
	"reflect"
	"strings"
	"testing"
)

func TestRenderAndParseConflict(t *testing.T) {
	local := map[string]string{
		"A":       "local-1",
		"B":       "two words",
		"QUOTED":  `say "hello" to prod`,
		"DOLLAR":  `$HOME/config/app.yaml`,
		"URL_QRY": "https://api.example.com/v1?x=1&y=2",
	}
	remote := map[string]string{
		"A":       "remote-1",
		"C":       "3",
		"QUOTED":  `C:\Users\app\config`,
		"DOLLAR":  `$HOME/remote.yaml`,
		"URL_QRY": "https://api.example.com/v2?x=3&y=4",
	}

	raw := RenderConflict("app-1", "dev", 41, local, 42, remote)
	want := "# coon conflict: app=app-1 env=dev\n" +
		"<<<<<<< local (rev 41)\n" +
		"A=local-1\n" +
		"B=\"two words\"\n" +
		"DOLLAR=\"\\$HOME/config/app.yaml\"\n" +
		"QUOTED='say \"hello\" to prod'\n" +
		"URL_QRY=\"https://api.example.com/v1?x=1&y=2\"\n" +
		"=======\n" +
		"A=remote-1\n" +
		"C=3\n" +
		"DOLLAR=\"\\$HOME/remote.yaml\"\n" +
		"QUOTED='C:\\Users\\app\\config'\n" +
		"URL_QRY=\"https://api.example.com/v2?x=3&y=4\"\n" +
		">>>>>>> remote (rev 42)\n"
	if raw != want {
		t.Fatalf("RenderConflict = %q, want %q", raw, want)
	}

	parsed, err := ParseConflict(raw)
	if err != nil {
		t.Fatalf("ParseConflict: %v", err)
	}
	if !reflect.DeepEqual(parsed.Local, local) || !reflect.DeepEqual(parsed.Remote, remote) {
		t.Errorf("sides = %#v / %#v, want %#v / %#v", parsed.Local, parsed.Remote, local, remote)
	}
	if parsed.LocalRev != 41 || parsed.RemoteRev != 42 {
		t.Errorf("revs = %d/%d, want 41/42", parsed.LocalRev, parsed.RemoteRev)
	}
}

func TestParseConflictMalformed(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		wantErr string
	}{
		{name: "empty", raw: "", wantErr: "missing local marker"},
		{name: "missing separator", raw: "<<<<<<< local (rev 1)\nA=1\n", wantErr: "missing \"=======\" separator"},
		{name: "missing remote marker", raw: "<<<<<<< local (rev 1)\nA=1\n=======\nB=2\n", wantErr: "missing remote marker"},
		{name: "content before marker", raw: "junk\n<<<<<<< local (rev 1)\n=======\n>>>>>>> remote (rev 2)\n", wantErr: "unexpected content at line 1"},
		{name: "bad local value", raw: "<<<<<<< local (rev 1)\nbroken\n=======\nB=2\n>>>>>>> remote (rev 2)\n", wantErr: "local side: invalid line 1: no '='"},
		{name: "bad remote value", raw: "<<<<<<< local (rev 1)\nA=1\n=======\n1BAD=2\n>>>>>>> remote (rev 2)\n", wantErr: "remote side: invalid line 1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseConflict(tt.raw)
			if err == nil {
				t.Fatalf("ParseConflict(%q) = nil error", tt.raw)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %q, want it to contain %q", err.Error(), tt.wantErr)
			}
		})
	}
}

func TestDetectUnresolvedMarkers(t *testing.T) {
	clean := "# coon conflict: app=a env=dev\nA=1\nB=2\n"
	line, err := DetectUnresolvedMarkers(clean)
	if line != 0 || err != nil {
		t.Errorf("clean file = (%d, %v), want (0, nil)", line, err)
	}

	dirty := "# coon conflict: app=a env=dev\n<<<<<<< local (rev 1)\nA=1\n=======\nB=2\n>>>>>>> remote (rev 2)\n"
	line, err = DetectUnresolvedMarkers(dirty)
	if line != 2 || err == nil {
		t.Fatalf("dirty file = (%d, %v), want line 2 and an error", line, err)
	}
	if want := "unresolved markers remain at line 2"; err.Error() != want {
		t.Errorf("error = %q, want %q", err.Error(), want)
	}
}
