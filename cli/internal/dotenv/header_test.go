package dotenv

import "testing"

func TestParseHeader(t *testing.T) {
	tests := []struct {
		name    string
		line    string
		wantApp string
		wantEnv string
		wantRev int
		wantOK  bool
	}{
		{
			name:    "valid",
			line:    "# coon:managed app=22222222-2222-2222-2222-222222222222 env=dev rev=42",
			wantApp: "22222222-2222-2222-2222-222222222222",
			wantEnv: "dev",
			wantRev: 42,
			wantOK:  true,
		},
		{name: "crlf", line: "# coon:managed app=a env=prod rev=1\r", wantApp: "a", wantEnv: "prod", wantRev: 1, wantOK: true},
		{name: "missing rev", line: "# coon:managed app=a env=dev"},
		{name: "empty app", line: "# coon:managed app= env=dev rev=1"},
		{name: "trailing text", line: "# coon:managed app=a env=dev rev=1 more"},
		{name: "wrong prefix", line: "# coon:managedx app=a env=dev rev=1"},
		{name: "other comment", line: "# coon:local — keys below are local-only"},
		{name: "blank", line: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app, env, rev, ok := ParseHeader(tt.line)
			if ok != tt.wantOK || app != tt.wantApp || env != tt.wantEnv || rev != tt.wantRev {
				t.Errorf("ParseHeader(%q) = (%q, %q, %d, %v), want (%q, %q, %d, %v)",
					tt.line, app, env, rev, ok, tt.wantApp, tt.wantEnv, tt.wantRev, tt.wantOK)
			}
		})
	}
}

func TestRenderHeaderRoundTrip(t *testing.T) {
	rendered := RenderHeader("app-1", "staging", 7)
	want := "# coon:managed app=app-1 env=staging rev=7\n" + GeneratedLine + "\n"
	if rendered != want {
		t.Fatalf("RenderHeader = %q, want %q", rendered, want)
	}

	app, env, rev, ok := ParseHeader(rendered)
	if !ok || app != "app-1" || env != "staging" || rev != 7 {
		t.Errorf("ParseHeader(RenderHeader) = (%q, %q, %d, %v)", app, env, rev, ok)
	}
}
