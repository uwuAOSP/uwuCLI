// SPDX-FileCopyrightText: The uwuAOSP Project
// SPDX-License-Identifier: Apache-2.0

package repo

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

func runDiscard(args []string, in io.Reader, out, errOut io.Writer) error {
	var selectors []string
	var dryRun bool
	for _, arg := range args {
		switch arg {
		case "-h", "--help":
			fmt.Fprintln(out, `Usage: uwu repo discard [--dry-run] [SELECTORS...]

Review dirty manifest projects one at a time. Enter y to discard staged and
unstaged changes and remove untracked, non-ignored files; Enter skips, d
lists changed paths, and q quits. Local commits are not reset.

With --dry-run, list affected projects and their change counts without
prompting or writing files. Selectors are workspace-relative project paths,
directory prefixes, or shell-style patterns.`)
			return nil
		case "--dry-run":
			dryRun = true
		default:
			if strings.HasPrefix(arg, "-") {
				return fmt.Errorf("unknown discard option: %s", arg)
			}
			selectors = append(selectors, arg)
		}
	}
	if file, ok := in.(*os.File); !dryRun && ok {
		if info, err := file.Stat(); err != nil || info.Mode()&os.ModeCharDevice == 0 {
			return errors.New("discard requires an interactive terminal; use --dry-run to preview")
		}
	}
	top, err := findSourceRoot()
	if err != nil {
		return err
	}
	top, err = filepath.EvalSymlinks(top)
	if err != nil {
		return err
	}
	repoPath, err := exec.LookPath("repo")
	if err != nil {
		return errors.New("repo command was not found")
	}
	projects, err := loadProjects(top, repoPath)
	if err != nil {
		return err
	}
	paths := make([]string, 0, len(projects))
	for _, item := range projects {
		path := filepath.FromSlash(item.Path)
		if !filepath.IsLocal(path) || filepath.Clean(path) != path || path == "." ||
			item.Path == ".repo" || strings.HasPrefix(item.Path, ".repo/") {
			return fmt.Errorf("unsafe manifest project path: %q", item.Path)
		}
		paths = append(paths, item.Path)
	}
	for _, selector := range selectors {
		if !matchesAnyProject(top, selector, paths) {
			return fmt.Errorf("no repo projects matched: %s", selector)
		}
	}
	return reviewDiscard(top, paths, selectors, dryRun, in, out, errOut)
}

type discardProject struct {
	dir      string
	pathspec []string
}

func reviewDiscard(top string, paths, selectors []string, dryRun bool, in io.Reader, out, errOut io.Writer) error {
	sort.Strings(paths)
	input := bufio.NewScanner(in)
	dirty, failed := 0, 0
	for _, path := range paths {
		if len(selectors) != 0 && !matchesSelectors(top, path, selectors) {
			continue
		}
		project := discardProject{dir: filepath.Join(top, filepath.FromSlash(path)), pathspec: []string{"--", "."}}
		// A parent project's confirmation must not apply to a child project.
		prefix := path + "/"
		for _, child := range paths[sort.SearchStrings(paths, prefix):] {
			if !strings.HasPrefix(child, prefix) {
				break
			}
			project.pathspec = append(project.pathspec, ":(exclude,literal)"+strings.TrimPrefix(child, prefix))
		}
		found, quit, err := project.review(path, dryRun, input, out)
		if found {
			dirty++
		}
		if err != nil {
			fmt.Fprintf(errOut, "%q: %v\n", path, err)
			failed++
		}
		if quit {
			break
		}
	}
	if failed != 0 {
		return fmt.Errorf("could not complete review for %d project(s)", failed)
	}
	if dirty == 0 {
		fmt.Fprintln(out, "No changes to discard.")
	}
	return nil
}

func (p discardProject) review(path string, dryRun bool, input *bufio.Scanner, out io.Writer) (dirty, quit bool, err error) {
	gitDir, err := p.verifyWorktree()
	if err != nil {
		return false, false, err
	}
	status, err := p.status()
	if err != nil || status == "" {
		return false, false, err
	}
	fmt.Fprintf(out, "\n%q: %d changed path(s)\n", path, strings.Count(status, "\n"))
	if dryRun {
		return true, false, nil
	}
	if err := checkGitOperation(gitDir); err != nil {
		return true, false, err
	}
	head, err := p.git("rev-parse", "--verify", "HEAD")
	if err != nil {
		return true, false, err
	}
	for {
		fmt.Fprint(out, "Discard uncommitted changes and untracked files? [y/N/d/q] ")
		if !input.Scan() {
			fmt.Fprintln(out, "\nStopped; no further projects were changed.")
			return true, true, input.Err()
		}
		switch strings.ToLower(strings.TrimSpace(input.Text())) {
		case "d":
			fmt.Fprint(out, status)
		case "q":
			fmt.Fprintln(out, "Stopped; no further projects were changed.")
			return true, true, nil
		case "", "n", "no":
			return true, false, nil
		case "y", "yes":
			err := p.discard(gitDir, head, status)
			if err == nil {
				fmt.Fprintln(out, "Changes discarded.")
			}
			return true, false, err
		default:
			fmt.Fprintln(out, "Enter y to discard, n to skip, d for details, or q to quit.")
		}
	}
}

func (p discardProject) verifyWorktree() (string, error) {
	realDir, err := filepath.EvalSymlinks(p.dir)
	if err != nil || realDir != p.dir {
		return "", errors.New("project directory is missing or is reached through a symlink")
	}
	info, err := p.git("rev-parse", "--show-toplevel", "--absolute-git-dir")
	if err != nil {
		return "", err
	}
	root, gitDir, ok := strings.Cut(strings.TrimSuffix(info, "\n"), "\n")
	if !ok || root != p.dir {
		return "", errors.New("project is not the root of a Git working tree")
	}
	return gitDir, nil
}

func checkGitOperation(gitDir string) error {
	for _, marker := range []string{"rebase-merge", "rebase-apply", "MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "sequencer"} {
		if _, err := os.Lstat(filepath.Join(gitDir, marker)); !errors.Is(err, os.ErrNotExist) {
			if err != nil {
				return err
			}
			return fmt.Errorf("Git operation in progress (%s); finish or abort it first", marker)
		}
	}
	return nil
}

func (p discardProject) status() (string, error) {
	return p.git("status", "--porcelain=v1", "--untracked-files=all", "--ignore-submodules=dirty")
}

func (p discardProject) discard(gitDir, head, status string) error {
	currentDir, err := p.verifyWorktree()
	if err != nil {
		return err
	}
	if err := checkGitOperation(currentDir); err != nil {
		return err
	}
	currentHead, err := p.git("rev-parse", "--verify", "HEAD")
	if err != nil {
		return err
	}
	currentStatus, err := p.status()
	if err != nil {
		return err
	}
	if currentDir != gitDir || currentHead != head || currentStatus != status {
		return errors.New("checkout or status changed during review; run discard again")
	}

	var tracked, untracked bool
	for _, line := range strings.Split(strings.TrimSuffix(status, "\n"), "\n") {
		if strings.HasPrefix(line, "?? ") {
			untracked = true
		} else {
			tracked = true
		}
	}
	head = strings.TrimSpace(head)
	if tracked {
		if err := p.checkRestoreObstructions(head); err != nil {
			return err
		}
	}
	if untracked {
		// Clean with the ignore rules the user reviewed, before restoring
		// any changed .gitignore files. A single -f protects embedded repos.
		if _, err := p.git("clean", "-fd"); err != nil {
			return err
		}
	}
	if tracked {
		if _, err := p.git("restore", "--source="+head, "--staged", "--worktree", "--no-recurse-submodules"); err != nil {
			return err
		}
	}
	remaining, err := p.status()
	if err == nil && remaining != "" {
		return errors.New("some changes remain; inspect git status before cleaning again (ignore rules may have changed)")
	}
	return err
}

func (p discardProject) checkRestoreObstructions(head string) error {
	// Unlike git clean, git restore can overwrite an ignored file when
	// restoring a tracked path that was deleted or replaced.
	paths, err := p.git("diff", "--name-only", "-z", "--no-ext-diff", "--no-renames", "--diff-filter=DT", head)
	if err != nil || paths == "" {
		return err
	}
	ignored, err := p.git("ls-files", "--others", "--ignored", "--exclude-standard", "-z")
	if err != nil {
		return err
	}
	protected := strings.Split(strings.TrimSuffix(ignored, "\x00"), "\x00")
	for _, spec := range p.pathspec[2:] {
		protected = append(protected, strings.TrimPrefix(spec, ":(exclude,literal)"))
	}
	sort.Strings(protected)
	for _, path := range strings.Split(strings.TrimSuffix(paths, "\x00"), "\x00") {
		for parent := path; parent != "."; parent = filepath.Dir(parent) {
			if i := sort.SearchStrings(protected, parent); i < len(protected) && protected[i] == parent {
				return fmt.Errorf("restoring %q would overwrite protected path %q; move it first", path, parent)
			}
		}
		prefix := path + "/"
		if i := sort.SearchStrings(protected, prefix); i < len(protected) && strings.HasPrefix(protected[i], prefix) {
			return fmt.Errorf("restoring %q would overwrite protected path %q; move it first", path, protected[i])
		}
	}
	return nil
}

func (p discardProject) git(args ...string) (string, error) {
	if args[0] != "rev-parse" {
		args = append(args, p.pathspec...)
	}
	cmd := exec.Command("git", append([]string{"--no-optional-locks"}, args...)...)
	cmd.Dir = p.dir
	// Do not let a caller's Git directory, index, or pathspec override redirect
	// an operation to a different checkout or disable project exclusions.
	for _, env := range cmd.Environ() {
		name, _, _ := strings.Cut(env, "=")
		switch name {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_PREFIX",
			"GIT_LITERAL_PATHSPECS", "GIT_GLOB_PATHSPECS", "GIT_NOGLOB_PATHSPECS", "GIT_ICASE_PATHSPECS":
		default:
			cmd.Env = append(cmd.Env, env)
		}
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	data, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return string(data), nil
}
