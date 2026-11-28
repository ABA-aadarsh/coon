package project

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDiscoverNearestWins(t *testing.T) {
	root := t.TempDir()
	requireNoAncestorProject(t, root)

	outer := filepath.Join(root, "outer")
	inner := filepath.Join(outer, "inner")
	deep := filepath.Join(inner, "src", "deep")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	mustWriteManifest(t, outer)
	mustWriteManifest(t, inner)

	tests := []struct {
		name string
		cwd  string
		want string
	}{
		{name: "outer root", cwd: outer, want: outer},
		{name: "inner shadows outer", cwd: inner, want: inner},
		{name: "deep inside inner", cwd: deep, want: inner},
		{name: "sibling of inner", cwd: filepath.Join(outer, "docs"), want: outer},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := os.MkdirAll(tt.cwd, 0o755); err != nil {
				t.Fatal(err)
			}
			got, err := Discover(tt.cwd)
			if err != nil {
				t.Fatalf("Discover(%s) error = %v", tt.cwd, err)
			}
			if got != tt.want {
				t.Errorf("Discover(%s) = %q, want %q", tt.cwd, got, tt.want)
			}
		})
	}
}

func TestDiscoverNotInProject(t *testing.T) {
	dir := t.TempDir()
	requireNoAncestorProject(t, dir)

	root, err := Discover(dir)
	if !errors.Is(err, ErrNotInProject) {
		t.Fatalf("Discover(%s) = %q, %v; want ErrNotInProject", dir, root, err)
	}
	if root != "" {
		t.Errorf("root = %q, want empty", root)
	}
}

// appFileTree builds the discovery fixture and returns its root.
func appFileTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	files := []string{
		".coon",
		".coon.api",
		filepath.Join("apps", "web", ".coon.web"),
		filepath.Join("node_modules", "pkg", ".coon.mod"),
		filepath.Join(".git", ".coon.gitfile"),
		filepath.Join("dist", ".coon.dist"),
		filepath.Join("build", ".coon.build"),
		filepath.Join("target", ".coon.target"),
		filepath.Join(".venv", "lib", ".coon.venv"),
		".coon.api.conflict-resolve",
		".env",
		".dev.vars",
		filepath.Join("docs", "notes.md"),
		"notes.txt",
	}
	for _, rel := range files {
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func relativise(t *testing.T, root string, paths []string) []string {
	t.Helper()
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		rel, err := filepath.Rel(root, p)
		if err != nil {
			t.Fatalf("Rel(%s, %s): %v", root, p, err)
		}
		out = append(out, filepath.ToSlash(rel))
	}
	return out
}

func TestListAppFiles(t *testing.T) {
	root := appFileTree(t)
	webDir := filepath.Join(root, "apps", "web")

	tests := []struct {
		name string
		cwd  string
		all  bool
		want []string
	}{
		{
			name: "from root",
			cwd:  root,
			want: []string{".coon.api", "apps/web/.coon.web"},
		},
		{
			name: "from subdirectory",
			cwd:  webDir,
			want: []string{"apps/web/.coon.web"},
		},
		{
			name: "subdirectory with all",
			cwd:  webDir,
			all:  true,
			want: []string{".coon.api", "apps/web/.coon.web"},
		},
		{
			name: "from an empty directory",
			cwd:  filepath.Join(root, "docs"),
			want: nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ListAppFiles(root, tt.cwd, tt.all)
			if err != nil {
				t.Fatalf("ListAppFiles: %v", err)
			}
			if diff := compareSlices(relativise(t, root, got), tt.want); diff != "" {
				t.Errorf("files = %v, want %v", relativise(t, root, got), tt.want)
			}
			for _, p := range got {
				if strings.Contains(filepath.ToSlash(p), "node_modules") ||
					strings.Contains(filepath.ToSlash(p), "/.git/") ||
					strings.HasSuffix(p, ConflictSuffix) {
					t.Errorf("skipped file returned: %s", p)
				}
			}
		})
	}
}

func TestListAppFilesOutsideRoot(t *testing.T) {
	root := t.TempDir()
	other := t.TempDir()
	if _, err := ListAppFiles(root, other, false); err == nil {
		t.Fatal("ListAppFiles(outside root) = nil error, want error")
	}
	// --all ignores cwd entirely.
	if _, err := ListAppFiles(root, other, true); err != nil {
		t.Fatalf("ListAppFiles(all) error = %v", err)
	}
}

func compareSlices(got, want []string) string {
	if len(got) != len(want) {
		return "length"
	}
	for i := range got {
		if got[i] != want[i] {
			return got[i] + " != " + want[i]
		}
	}
	return ""
}
