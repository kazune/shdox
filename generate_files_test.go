package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGenerateDirectory(t *testing.T) {
	t.Chdir(t.TempDir())
	const source = "## Function.\nf() { :; }\n"
	putGenerationFile(t, "src/main.sh", source)
	putGenerationFile(t, "src/lib/utils.sh", source)
	putGenerationFile(t, "src/quiet.sh", ":\n")
	if err := os.Symlink("lib/utils.sh", "src/alias.sh"); err != nil {
		t.Fatal(err)
	}
	putGenerationFile(t, "docs/main.sh.md", "old")
	if err := os.Chmod("docs/main.sh.md", 0640); err != nil {
		t.Fatal(err)
	}
	files := []string{"src/main.sh", "src/lib/utils.sh", "src/quiet.sh", "src/alias.sh"}
	args := append([]string{"generate", "--base-dir", "src", "--output-dir=docs", "--"}, files...)
	if code, out, diagnostics := invoke("", args...); code != 0 || out != "" || diagnostics != "" {
		t.Fatalf("generate = %d, %q, %q", code, out, diagnostics)
	}
	for _, pair := range [][2]string{{files[0], "docs/main.sh.md"}, {files[1], "docs/lib/utils.sh.md"}, {files[3], "docs/alias.sh.md"}} {
		got, err := os.ReadFile(pair[1])
		if err != nil {
			t.Fatal(err)
		}
		code, want, diagnostics := invoke("", "generate", pair[0])
		if code != 0 || diagnostics != "" || string(got) != want || !strings.Contains(want, "#shdox-function-1") {
			t.Fatalf("directory output = %q; standalone output = %d, %q, %q", got, code, want, diagnostics)
		}
	}
	info, err := os.Stat("docs/main.sh.md")
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0640 {
		t.Errorf("mode = %o, want 640", info.Mode().Perm())
	}
	requireMissingGenerationPath(t, "docs/quiet.sh.md")
	code, combined, diagnostics := invoke("", append([]string{"generate"}, files...)...)
	if code != 0 || diagnostics != "" || !strings.Contains(combined, "#shdox-function-2") {
		t.Fatalf("combined output = %d, %q, %q", code, combined, diagnostics)
	}
}

func TestGenerateDirectoryPreflight(t *testing.T) {
	const source = "## Script.\n:\n"
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"late invalid input", []string{"ok.sh", "bad.sh"}, ""},
		{"duplicate output", []string{"ok.sh", "./ok.sh"}, "collision"},
		{"file and directory", []string{"a", "a.md/b.sh"}, "collision"},
		{"outside input", []string{"ok.sh", "../outside.sh"}, "outside"},
		{"outside input link", []string{"ok.sh", "outside-link.sh"}, "resolves outside"},
		{"stdin", []string{"ok.sh", "-"}, "standard input"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			putGenerationFile(t, "src/ok.sh", source)
			putGenerationFile(t, "src/bad.sh", "if\n")
			putGenerationFile(t, "src/a", source)
			putGenerationFile(t, "src/a.md/b.sh", source)
			putGenerationFile(t, "outside.sh", ":\n")
			if err := os.Symlink("../outside.sh", "src/outside-link.sh"); err != nil {
				t.Fatal(err)
			}
			t.Chdir(filepath.Join(".", "src"))
			args := append([]string{"generate", "--output-dir", "docs"}, tc.args...)
			expectGenerationFailure(t, tc.want, args...)
			requireMissingGenerationPath(t, "docs")
		})
	}
}

func TestGenerateDirectoryOutputBoundary(t *testing.T) {
	t.Chdir(t.TempDir())
	putGenerationFile(t, "src/main.sh", "## Script.\n:\n")
	putGenerationFile(t, "src/lib/utils.sh", "## Script.\n:\n")
	putGenerationFile(t, "src/quiet.sh", ":\n")
	putGenerationFile(t, "other/utils.sh.md", "untouched")
	putGenerationFile(t, "docs/main.sh.md", "previous")
	if err := os.Symlink("../other", "docs/lib"); err != nil {
		t.Fatal(err)
	}
	args := []string{"generate", "--base-dir=src", "--output-dir=docs", "src/main.sh"}
	expectGenerationFailure(t, "symbolic link", append(args, "src/lib/utils.sh")...)
	got, err := os.ReadFile("docs/main.sh.md")
	if err != nil || string(got) != "previous" {
		t.Fatalf("preflight changed an existing output: %q, %v", got, err)
	}

	putGenerationFile(t, "src/alias.sh", "## Script.\n:\n")
	if err := os.Link("src/quiet.sh", "docs/alias.sh.md"); err != nil {
		t.Fatal(err)
	}
	expectGenerationFailure(t, "collides with an input", "generate", "--base-dir=src", "--output-dir=docs", "src/alias.sh", "src/quiet.sh")

	if err := os.Symlink("other", "output-link"); err != nil {
		t.Fatal(err)
	}
	if code, out, diagnostics := invoke("", "generate", "--base-dir=src", "--output-dir=output-link", "src/main.sh"); code != 0 || out != "" || diagnostics != "" {
		t.Fatalf("symlink root = %d, %q, %q", code, out, diagnostics)
	}
	if _, err := os.Stat("other/main.sh.md"); err != nil {
		t.Fatal(err)
	}
}

func TestGenerateDirectoryEmptyAndInvalidOptions(t *testing.T) {
	t.Chdir(t.TempDir())
	putGenerationFile(t, "quiet.sh", ":\n")
	if code, out, diagnostics := invoke("", "generate", "--output-dir=missing/docs", "quiet.sh"); code != 0 || out != "" || diagnostics != "" {
		t.Fatalf("empty output = %d, %q, %q", code, out, diagnostics)
	}
	requireMissingGenerationPath(t, "missing")
	if err := os.Symlink("missing", "dangling"); err != nil {
		t.Fatal(err)
	}
	expectGenerationFailure(t, "output directory", "generate", "--output-dir=dangling/docs", "quiet.sh")
	expectGenerationFailure(t, "not a directory", "generate", "--output-dir=quiet.sh", "quiet.sh")
	expectGenerationFailure(t, "not a directory", "generate", "--output-dir=quiet.sh/docs", "quiet.sh")
	expectGenerationFailure(t, "base directory", "generate", "--output-dir=docs", "--base-dir=missing", "quiet.sh")
	expectGenerationFailure(t, "not a directory", "generate", "--output-dir=docs", "--base-dir=quiet.sh", "quiet.sh")
	expectGenerationFailure(t, "requires --output-dir", "generate", "--base-dir=.", "quiet.sh")
	expectGenerationFailure(t, "non-empty", "generate", "--output-dir=", "quiet.sh")
	expectGenerationFailure(t, "specified once", "generate", "--output-dir=docs", "--output-dir=docs", "quiet.sh")
	expectGenerationFailure(t, "unknown option", "check", "--output-dir=docs", "quiet.sh")
	requireMissingGenerationPath(t, "docs")
}

func TestGenerateDirectoryFilesystemAliases(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, pair := range [][2]string{{"D", "d"}, {"É", "E\u0301"}} {
		first, second := pair[0], pair[1]
		t.Run(first, func(t *testing.T) {
			putGenerationFile(t, "docs/probe/"+first, "")
			if _, err := os.Stat("docs/probe/" + second); errors.Is(err, fs.ErrNotExist) {
				t.Skip("filesystem distinguishes these names")
			} else if err != nil {
				t.Fatal(err)
			}
			putGenerationFile(t, first+".sh", "## Script.\n:\n")
			expectGenerationFailure(t, "collision", "generate", "--output-dir=docs", first+".sh", second+".sh")
			requireMissingGenerationPath(t, "docs/"+first+".sh.md")
			putGenerationFile(t, "docs/"+first+".sh.md", "existing")
			expectGenerationFailure(t, "collision", "generate", "--output-dir=docs", first+".sh", second+".sh")
			got, err := os.ReadFile("docs/" + first + ".sh.md")
			if err != nil || string(got) != "existing" {
				t.Fatalf("existing output = %q, %v", got, err)
			}
		})
	}
}

func TestGenerateDirectoryWriteFailureKeepsCompletedOutput(t *testing.T) {
	t.Chdir(t.TempDir())
	putGenerationFile(t, "first.sh", "## First.\n:\n")
	putGenerationFile(t, "locked/second.sh", "## Second.\n:\n")
	putGenerationFile(t, "third.sh", "## Third.\n:\n")
	putGenerationFile(t, "docs/locked/second.sh.md", "previous")
	if err := os.Chmod("docs/locked", 0555); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod("docs/locked", 0755)
	if os.Geteuid() == 0 {
		t.Skip("root can create files in a read-only directory")
	}
	expectGenerationFailure(t, "writing", "generate", "--output-dir=docs", "first.sh", "locked/second.sh", "third.sh")
	if got, err := os.ReadFile("docs/first.sh.md"); err != nil || !strings.Contains(string(got), "First.") {
		t.Fatalf("completed output = %q, %v", got, err)
	}
	if got, err := os.ReadFile("docs/locked/second.sh.md"); err != nil || string(got) != "previous" {
		t.Fatalf("failed output = %q, %v", got, err)
	}
	requireMissingGenerationPath(t, "docs/third.sh.md")
}

func putGenerationFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0644); err != nil {
		t.Fatal(err)
	}
}

func expectGenerationFailure(t *testing.T, want string, args ...string) {
	t.Helper()
	if code, out, diagnostics := invoke("", args...); code != 2 || out != "" || diagnostics == "" || !strings.Contains(diagnostics, want) {
		t.Fatalf("%v = %d, %q, %q; expected error containing %q", args, code, out, diagnostics, want)
	}
}

func requireMissingGenerationPath(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%q should be absent: %v", path, err)
	}
}
