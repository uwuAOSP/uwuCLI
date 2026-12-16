// SPDX-FileCopyrightText: The uwuAOSP Project
// SPDX-License-Identifier: Apache-2.0

package repo

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func testGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func testWrite(t *testing.T, dir, name, data string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func testProject(t *testing.T, top, path string) string {
	t.Helper()
	dir := filepath.Join(top, path)
	testWrite(t, dir, "tracked", "initial\n")
	testWrite(t, dir, ".gitignore", "*.ignored\n")
	testGit(t, dir, "init", "-q")
	testGit(t, dir, "add", ".")
	testGit(t, dir, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-qm", "initial")
	return dir
}

func TestDiscardReviewsProjectsSeparately(t *testing.T) {
	top := t.TempDir()
	first := testProject(t, top, "first")
	child := testProject(t, top, "first/children/nested")
	last := testProject(t, top, "last")
	testProject(t, top, "clean")
	testGit(t, first, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--allow-empty", "-qm", "local commit")
	head := testGit(t, first, "rev-parse", "HEAD")
	testWrite(t, first, "tracked", "staged\n")
	testWrite(t, first, "added", "staged addition\n")
	testGit(t, first, "add", ".")
	testWrite(t, first, "tracked", "unstaged\n")
	testWrite(t, first, "untracked/file", "untracked\n")
	testWrite(t, first, "untracked/keep.ignored", "ignored\n")
	testWrite(t, first, "children/sibling", "remove this too\n")
	testWrite(t, child, "tracked", "keep child edits\n")
	testWrite(t, last, "tracked", "keep last edits\n")

	var out, errOut bytes.Buffer
	input := strings.NewReader("d\ny\n\nq\n")
	if err := reviewDiscard(top, []string{"last", "first/children/nested", "clean", "first"}, nil, false, input, &out, &errOut); err != nil {
		t.Fatalf("%v: %s", err, &errOut)
	}
	if got := out.String(); strings.Contains(got, `"clean"`) ||
		!strings.Contains(got, "MM tracked") || strings.Count(got, "Changes discarded.") != 1 {
		t.Fatalf("unexpected review:\n%s", got)
	}
	if got := testGit(t, first, "rev-parse", "HEAD"); got != head {
		t.Fatalf("HEAD changed: %s != %s", got, head)
	}
	for _, path := range []string{"added", "untracked/file", "children/sibling"} {
		if _, err := os.Stat(filepath.Join(first, path)); !os.IsNotExist(err) {
			t.Errorf("%s was not removed: %v", path, err)
		}
	}
	for path, want := range map[string]string{
		"first/tracked":                 "initial\n",
		"first/untracked/keep.ignored":  "ignored\n",
		"first/children/nested/tracked": "keep child edits\n",
		"last/tracked":                  "keep last edits\n",
	} {
		got, err := os.ReadFile(filepath.Join(top, path))
		if err != nil || string(got) != want {
			t.Errorf("%s = %q, %v; want %q", path, got, err, want)
		}
	}
}

func TestDiscardPreviewEOFAndInProgressKeepChanges(t *testing.T) {
	for _, mode := range []string{"dry-run", "EOF", "merge"} {
		t.Run(mode, func(t *testing.T) {
			top := t.TempDir()
			dir := testProject(t, top, "dirty")
			testWrite(t, dir, "tracked", "modified\n")
			input := ""
			if mode == "merge" {
				testWrite(t, filepath.Join(dir, ".git"), "MERGE_HEAD", testGit(t, dir, "rev-parse", "HEAD"))
				input = "y\n"
			}
			var out, errOut bytes.Buffer
			err := reviewDiscard(top, []string{"dirty"}, nil, mode == "dry-run", strings.NewReader(input), &out, &errOut)
			if (err != nil) != (mode == "merge") {
				t.Fatalf("error = %v, stderr = %s", err, &errOut)
			}
			if got := testGit(t, dir, "status", "--porcelain"); got != " M tracked\n" {
				t.Fatalf("changes were lost: %q", got)
			}
		})
	}
}

func TestDiscardRefusesDirectoryInsideAnotherProject(t *testing.T) {
	top := t.TempDir()
	dir := testProject(t, top, "parent")
	testWrite(t, dir, "missing-child/file", "untracked\n")
	var out, errOut bytes.Buffer
	err := reviewDiscard(top, []string{"parent", "parent/missing-child"}, []string{"parent/missing-child"}, false, strings.NewReader("y\n"), &out, &errOut)
	if err == nil || !strings.Contains(errOut.String(), "not the root of a Git working tree") {
		t.Fatalf("error = %v, stderr = %s", err, &errOut)
	}
	if _, err := os.Stat(filepath.Join(dir, "missing-child/file")); err != nil {
		t.Fatal(err)
	}
}

func TestDiscardPreservesIgnoredFileBlockingRestore(t *testing.T) {
	top := t.TempDir()
	dir := testProject(t, top, "dirty")
	testWrite(t, dir, "saved.ignored", "committed\n")
	testGit(t, dir, "add", "-f", "saved.ignored")
	testGit(t, dir, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-qm", "track ignored name")
	testGit(t, dir, "rm", "--cached", "saved.ignored")
	testWrite(t, dir, "saved.ignored", "keep ignored content\n")
	var out, errOut bytes.Buffer
	err := reviewDiscard(top, []string{"dirty"}, nil, false, strings.NewReader("y\n"), &out, &errOut)
	if err == nil || !strings.Contains(errOut.String(), "would overwrite protected path") {
		t.Fatalf("error = %v, stderr = %s", err, &errOut)
	}
	got, err := os.ReadFile(filepath.Join(dir, "saved.ignored"))
	if err != nil || string(got) != "keep ignored content\n" {
		t.Fatalf("ignored file = %q, %v", got, err)
	}
}

func TestDiscardCleansBeforeRestoringIgnoreRules(t *testing.T) {
	top := t.TempDir()
	dir := testProject(t, top, "dirty")
	testWrite(t, dir, ".gitignore", "*.ignored\nkeep\n")
	testWrite(t, dir, "keep", "ignored during review\n")
	testWrite(t, dir, "remove", "untracked during review\n")
	var out, errOut bytes.Buffer
	err := reviewDiscard(top, []string{"dirty"}, nil, false, strings.NewReader("y\n"), &out, &errOut)
	if err == nil || !strings.Contains(errOut.String(), "some changes remain") {
		t.Fatalf("error = %v, stderr = %s", err, &errOut)
	}
	if got := testGit(t, dir, "status", "--porcelain"); got != "?? keep\n" {
		t.Fatalf("unexpected remaining changes: %q", got)
	}
}
