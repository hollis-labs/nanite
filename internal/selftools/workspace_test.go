package selftools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkspaceConfinement(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "workspace")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	w := workspace{roots: []string{root}}
	outside := filepath.Join(base, "outside.txt")
	for path, text := range map[string]string{
		outside:                            "outside",
		filepath.Join(root, "visible.txt"): "original",
		filepath.Join(root, ".netrc"):      "protected",
	} {
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	private := filepath.Join(root, ".nanite")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(private, "secret.txt"), []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(base, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}

	for path, want := range map[string]string{
		"../outside.txt":     "outside the workspace",
		outside:              "outside the workspace",
		"link/outside.txt":   "symbolic link",
		".netrc":             "protected workspace path",
		".nanite/secret.txt": "protected workspace path",
	} {
		t.Run(path, func(t *testing.T) {
			ctx := t.Context()
			_, readErr := w.read(ctx, pathArgs{Path: path})
			_, writeErr := w.write(ctx, writeArgs{Path: path, Content: "replacement"})
			_, editErr := w.edit(ctx, editArgs{Path: path, Old: "outside", New: "replacement"})
			for _, err := range []error{readErr, writeErr, editErr} {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("error = %v, want %q", err, want)
				}
			}
		})
	}
	if got, err := os.ReadFile(outside); err != nil || string(got) != "outside" { // #nosec G304 -- This path is under the test temporary directory.
		t.Fatalf("outside file = %q, %v", got, err)
	}
	if got, err := w.list(t.Context(), pathArgs{Path: "."}); err != nil || got != "visible.txt" {
		t.Fatalf("list = %q, %v", got, err)
	}
	if _, err := w.edit(t.Context(), editArgs{Path: "visible.txt", Old: "original", New: "edited"}); err != nil {
		t.Fatal(err)
	}
	if got, err := w.read(t.Context(), pathArgs{Path: filepath.Join(root, "visible.txt")}); err != nil || got != "edited" {
		t.Fatalf("read = %q, %v", got, err)
	}
}

// Every protected name, in any letter case and at any depth, is refused by
// read, write and edit and is invisible to list, search and find.
func TestEveryProtectedNameIsRefused(t *testing.T) {
	names := []string{".nanite", ".ssh", ".gnupg", ".aws", ".kube", ".docker", ".netrc", ".codex", ".config", ".local",
		".bash_profile", ".bashrc", ".zshrc", ".zprofile", ".profile", ".git", ".claude", ".claude.json", ".claude-backup",
		// Case variants alias the protected directory on case-insensitive filesystems.
		".GIT", ".Ssh", ".AWS", ".Nanite", ".CLAUDE", ".NetRC"}
	root := t.TempDir()
	w := workspace{roots: []string{root}}
	if err := os.WriteFile(filepath.Join(root, "visible.txt"), []byte("ordinary\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		for _, path := range []string{filepath.Join(name, "secret.txt"), filepath.Join("sub", name, "secret.txt")} {
			full := filepath.Join(root, path)
			if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte("CANARY\n"), 0600); err != nil {
				t.Fatal(err)
			}
			t.Run(path, func(t *testing.T) {
				ctx := t.Context()
				_, readErr := w.read(ctx, pathArgs{Path: path})
				_, writeErr := w.write(ctx, writeArgs{Path: path, Content: "replaced"})
				_, editErr := w.edit(ctx, editArgs{Path: path, Old: "CANARY", New: "replaced"})
				_, newErr := w.write(ctx, writeArgs{Path: filepath.Join(filepath.Dir(path), "new.txt"), Content: "planted"})
				for op, err := range map[string]error{"read": readErr, "write": writeErr, "edit": editErr, "create": newErr} {
					if err == nil || !strings.Contains(err.Error(), "protected workspace path") {
						t.Errorf("%s: %v", op, err)
					}
				}
				if got, err := os.ReadFile(full); err != nil || string(got) != "CANARY\n" { // #nosec G304 -- under t.TempDir.
					t.Errorf("protected file changed: %q %v", got, err)
				}
				if _, err := os.Stat(filepath.Join(root, filepath.Dir(path), "new.txt")); !os.IsNotExist(err) {
					t.Errorf("file planted in protected directory: %v", err)
				}
			})
		}
	}
	ctx := t.Context()
	if got, err := w.list(ctx, pathArgs{Path: "."}); err != nil || got != "sub/\nvisible.txt" {
		t.Fatalf("list = %q, %v", got, err)
	}
	if got, err := w.search(ctx, searchArgs{Pattern: "CANARY"}); err != nil || strings.Contains(got, "CANARY") {
		t.Fatalf("search reached protected files: %q, %v", got, err)
	}
	if got, err := w.find(ctx, findArgs{Pattern: "**"}); err != nil || strings.Contains(got, "secret.txt") {
		t.Fatalf("find listed protected files: %q, %v", got, err)
	}
}

// Tool errors name workspace-relative paths, never the host path of the root.
func TestWorkspaceErrorsDoNotLeakHostPath(t *testing.T) {
	root := t.TempDir()
	w := workspace{roots: []string{root}}
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	_, listFile := w.list(ctx, pathArgs{Path: "a.txt"})
	_, listMissing := w.list(ctx, pathArgs{Path: "missing"})
	_, readMissing := w.read(ctx, pathArgs{Path: "missing"})
	_, writeUnderFile := w.write(ctx, writeArgs{Path: "a.txt/x", Content: "y"})
	for name, err := range map[string]error{"list file": listFile, "list missing": listMissing, "read missing": readMissing, "write under file": writeUnderFile} {
		if err == nil || strings.Contains(err.Error(), root) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if !strings.Contains(listFile.Error(), "a.txt") {
		t.Errorf("list error lost the relative path: %v", listFile)
	}
}

// write_file creates the missing directories above a new file, inside the
// workspace and with the same confinement as any other write.
func TestWriteCreatesParentDirectories(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "workspace")
	extra := filepath.Join(base, "extra")
	for _, dir := range []string{root, extra} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(base, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	w := workspace{roots: []string{root, extra}}
	ctx := t.Context()

	for path, want := range map[string]string{
		"replies/first.md":                    filepath.Join(root, "replies", "first.md"),
		"a/b/c/deep.txt":                      filepath.Join(root, "a", "b", "c", "deep.txt"),
		filepath.Join(extra, "new", "x.txt"):  filepath.Join(extra, "new", "x.txt"),
		filepath.Join(root, "abs", "y.txt"):   filepath.Join(root, "abs", "y.txt"),
		"replies/../replies/second/third.txt": filepath.Join(root, "replies", "second", "third.txt"),
	} {
		if _, err := w.write(ctx, writeArgs{Path: path, Content: "hello"}); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
		if got, err := os.ReadFile(want); err != nil || string(got) != "hello" { // #nosec G304 -- under t.TempDir.
			t.Fatalf("%s = %q, %v", want, got, err)
		}
	}
	if got, err := w.read(ctx, pathArgs{Path: "replies/first.md"}); err != nil || got != "hello" {
		t.Fatalf("read back = %q, %v", got, err)
	}

	// Paths that leave the workspace, by "..", absolute path or a symbolic
	// link, are refused and create no directory anywhere.
	for path, want := range map[string]string{
		"../escaped/x.txt":                       "outside the workspace",
		"new/../../escaped/x.txt":                "outside the workspace",
		filepath.Join(base, "escaped", "x.txt"):  "outside the workspace",
		"link/escaped/x.txt":                     "symbolic link",
		"link/workspace/inside/x.txt":            "symbolic link",
		"sub/.git/hooks/pre-commit":              "protected workspace path",
		filepath.Join(".nanite", "new", "x.txt"): "protected workspace path",
	} {
		_, err := w.write(ctx, writeArgs{Path: path, Content: "planted"})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("write %s: error = %v, want %q", path, err, want)
		}
	}
	for _, dir := range []string{filepath.Join(base, "escaped"), filepath.Join(root, "inside"), filepath.Join(root, "sub"), filepath.Join(root, ".nanite")} {
		if _, err := os.Lstat(dir); !os.IsNotExist(err) {
			t.Errorf("%s was created: %v", dir, err)
		}
	}

	// A file standing where a parent directory would go is reported by its
	// workspace path.
	if _, err := w.write(ctx, writeArgs{Path: "replies/first.md/x/y.txt", Content: "y"}); err == nil ||
		!strings.Contains(err.Error(), "not a directory") || strings.Contains(err.Error(), root) {
		t.Errorf("write under a file: %v", err)
	}
}

// A directory the process cannot write to still refuses a write, whether the
// file goes in it or below it, and nothing is created.
func TestWriteParentPermissionDenied(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	root := t.TempDir()
	locked := filepath.Join(root, "locked")
	if err := os.Mkdir(locked, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0700) }) // #nosec G302 -- lets t.TempDir remove it.
	w := workspace{roots: []string{root}}
	for _, path := range []string{"locked/x.txt", "locked/new/x.txt"} {
		_, err := w.write(t.Context(), writeArgs{Path: path, Content: "x"})
		if err == nil || !strings.Contains(err.Error(), "permission denied") || strings.Contains(err.Error(), root) {
			t.Errorf("write %s: %v", path, err)
		}
	}
	if entries, err := os.ReadDir(locked); err != nil || len(entries) != 0 {
		t.Errorf("locked directory = %v, %v", entries, err)
	}
}
