package config

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// ProjectDir follows Noon's nearest config/Git boundary convention, including
// worktree .git files. An explicit project selects exactly that directory.
func ProjectDir(input Input) (string, error) {
	start := input.CWD
	if input.Project != nil {
		if strings.TrimSpace(*input.Project) == "" {
			return "", errors.New("project must not be empty")
		}
		start = resolvePath(input.CWD, *input.Project)
	}
	start, err := filepath.Abs(start)
	if err != nil {
		return "", err
	}
	start, err = filepath.EvalSymlinks(start)
	if err != nil {
		return "", fmt.Errorf("project: %w", err)
	}
	info, err := os.Stat(start)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("project %s is not a directory", start)
	}
	if input.Project != nil {
		return start, nil
	}
	for dir := start; ; dir = filepath.Dir(dir) {
		for _, name := range []string{"tell.yaml", ".git"} {
			if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
				return dir, nil
			} else if !errors.Is(err, os.ErrNotExist) {
				return "", fmt.Errorf("discover project: %w", err)
			}
		}
		if filepath.Dir(dir) == dir {
			return start, nil
		}
	}
}

// gitCommonDir returns the project's common Git directory, shared by linked
// worktrees, or "" when the project has no valid .git. Git refuses to commit
// paths inside it, so repository content cannot place personal config there.
// Only .git, HEAD, and commondir are read; git never runs.
//
// Symlinks at .git or its resolved targets are ignored. When .git is a pointer
// file (gitdir: ...), targets inside the project tree or lacking real Git
// directory layout (HEAD, plus objects/ and refs/ on the common directory) are
// ignored so untrusted extracted archives cannot smuggle personal config.
func gitCommonDir(project string) (string, error) {
	marker := filepath.Join(project, ".git")
	info, err := os.Lstat(marker)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("git directory %s: %w", marker, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", nil
	}
	gitDir := marker
	fromPointer := !info.IsDir()
	if fromPointer {
		line, err := readGitPointer(marker)
		target, ok := strings.CutPrefix(line, "gitdir: ")
		if err == nil && (!ok || target == "") {
			err = errors.New("want a gitdir: line")
		}
		if err != nil {
			return "", fmt.Errorf("git directory %s: %w", marker, err)
		}
		gitDir = resolvePath(project, target)
		if !isExternalGitDir(project, gitDir) {
			return "", nil
		}
	} else if !isGitDir(gitDir) {
		return "", nil
	}
	// Linked worktrees name the shared directory in commondir; others are it.
	common, err := readGitPointer(filepath.Join(gitDir, "commondir"))
	if errors.Is(err, os.ErrNotExist) {
		if !isGitCommonDir(gitDir) {
			return "", nil
		}
		return gitDir, nil
	}
	if err == nil && common == "" {
		err = errors.New("empty")
	}
	if err != nil {
		return "", fmt.Errorf("git directory %s: commondir: %w", gitDir, err)
	}
	commonDir := resolvePath(gitDir, common)
	if fromPointer && !isExternalGitDir(project, commonDir) {
		return "", nil
	}
	if !isGitDir(commonDir) || !isGitCommonDir(commonDir) {
		return "", nil
	}
	return commonDir, nil
}

func isExternalGitDir(project, dir string) bool {
	if isWithinDir(project, dir) || !isGitDir(dir) {
		return false
	}
	if resolved, err := filepath.EvalSymlinks(dir); err != nil || isWithinDir(project, resolved) {
		return false
	}
	return true
}

func isWithinDir(base, target string) bool {
	rel, err := filepath.Rel(filepath.Clean(base), filepath.Clean(target))
	if err != nil {
		return true
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func isGitDir(dir string) bool {
	info, err := os.Lstat(dir)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false
	}
	return isValidGitHEAD(filepath.Join(dir, "HEAD"))
}

func isGitCommonDir(dir string) bool {
	for _, name := range []string{"objects", "refs"} {
		info, err := os.Lstat(filepath.Join(dir, name))
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return false
		}
	}
	return true
}

func isValidGitHEAD(path string) bool {
	line, err := readGitPointer(path)
	if err != nil || line == "" {
		return false
	}
	if ref, ok := strings.CutPrefix(line, "ref: "); ok {
		return ref != "" && !strings.ContainsAny(ref, " \t\r\n")
	}
	if len(line) != 40 && len(line) != 64 {
		return false
	}
	for i := 0; i < len(line); i++ {
		c := line[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func readGitPointer(path string) (string, error) {
	// Opening a FIFO or device could block or read without bound; refuse symlinks.
	if info, err := os.Lstat(path); err != nil {
		return "", err
	} else if !info.Mode().IsRegular() {
		return "", errors.New("must be a regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	const maxSize = 4096
	data, err := io.ReadAll(io.LimitReader(file, maxSize+1))
	if err != nil {
		return "", err
	}
	if len(data) > maxSize {
		return "", errors.New("exceeds 4 KiB")
	}
	return strings.TrimRight(string(data), "\r\n"), nil
}

func resolvePath(base, path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(base, path)
}
