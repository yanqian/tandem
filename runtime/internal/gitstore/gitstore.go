// Package gitstore delivers small, flat Go snapshots to a private local ref.
// The repository and its local configuration are trusted. Candidate file
// names and contents, saved intents and inherited Git settings are not.
package gitstore

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	delivered = "refs/tandem/delivered"
	maxBytes  = 128 << 10
	zeroID    = "0000000000000000000000000000000000000000"
)

var (
	oid         = regexp.MustCompile("^[0-9a-f]{40}$")
	namePattern = regexp.MustCompile("^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,254}$")
)

type Repo struct {
	Dir       string
	Workspace bool
}
type Intent struct{ Base, Tree, Commit string }

// Bound decompressed data before it reaches the snapshot size check.
type output struct {
	strings.Builder
	limit int
}

func (o *output) Write(p []byte) (int, error) {
	if o.limit == 0 {
		o.limit = maxBytes
	}
	if o.Len()+len(p) > o.limit {
		return 0, errors.New("Git output exceeds snapshot limit")
	}
	return o.Builder.Write(p)
}

// Never expose inherited credentials or honor ambient Git redirection,
// object replacement, optional index refreshes, hooks or lazy fetches.
func (r Repo) git(ctx context.Context, input string, args ...string) (string, error) {
	if r.Dir == "" {
		return "", errors.New("missing project path")
	}
	info, err := os.Lstat(filepath.Join(r.Dir, ".git"))
	if err != nil || !info.IsDir() {
		return "", errors.New("expected a local checkout with its own .git directory")
	}
	cmd := exec.CommandContext(ctx, "git", append([]string{
		"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "gc.auto=0",
		"-c", "maintenance.auto=false", "-c", "commit.gpgSign=false",
	}, args...)...)
	cmd.Dir = r.Dir
	cmd.Env = []string{
		"GIT_DIR=.git", "PATH=/usr/bin:/bin", "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0", "GIT_NO_REPLACE_OBJECTS=1", "GIT_NO_LAZY_FETCH=1",
		"GIT_ALLOW_PROTOCOL=", "GIT_OPTIONAL_LOCKS=0",
		"GIT_AUTHOR_NAME=Tandem", "GIT_AUTHOR_EMAIL=tandem@localhost",
		"GIT_COMMITTER_NAME=Tandem", "GIT_COMMITTER_EMAIL=tandem@localhost",
	}
	cmd.Stdin = strings.NewReader(input)
	var out output
	if r.Workspace {
		out.limit = workspaceLimit + 1<<20
	} else if len(args) == 2 && args[0] == "cat-file" && args[1] == "--batch" {
		// The aggregate payload and its per-object framing have separate
		// bounds. Each frame is shorter than its stage-zero index record.
		out.limit = 2 * maxBytes
	}
	cmd.Stdout = &out
	err = cmd.Run()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return out.String(), nil
}

func (r Repo) id(ctx context.Context, input string, args ...string) (string, error) {
	out, err := r.git(ctx, input, args...)
	if err != nil {
		return "", err
	}
	id := strings.TrimSuffix(out, "\n")
	if !oid.MatchString(id) || id == zeroID {
		return "", errors.New("expected a full SHA-1 Git object ID")
	}
	return id, nil
}

func exitOne(err error) bool {
	var e *exec.ExitError
	return errors.As(err, &e) && e.ExitCode() == 1
}

func (r Repo) Tip(ctx context.Context) (string, error) {
	_, err := r.git(ctx, "", "symbolic-ref", "--quiet", "--no-recurse", delivered)
	if err == nil {
		return "", errors.New("delivery ref must not be symbolic")
	}
	if !exitOne(err) {
		return "", err
	}
	_, err = r.git(ctx, "", "show-ref", "--verify", "--quiet", delivered)
	if exitOne(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return r.id(ctx, "", "show-ref", "--verify", "--hash", delivered)
}

// Read raw content and confirm its object name. In particular, a tag that
// peels to a commit must never stand in for the requested commit.
func (r Repo) object(ctx context.Context, kind, id string) (string, error) {
	if !oid.MatchString(id) {
		return "", errors.New("invalid object ID")
	}
	raw, err := r.git(ctx, "", "cat-file", kind, id)
	if err != nil {
		return "", err
	}
	hash := sha1.New()
	fmt.Fprintf(hash, "%s %d\x00%s", kind, len(raw), raw)
	if hex.EncodeToString(hash.Sum(nil)) != id {
		return "", errors.New("Git object identity mismatch")
	}
	return raw, nil
}

func validate(files map[string]string) error {
	if _, ok := files["go.mod"]; !ok {
		return errors.New("missing go.mod")
	}
	size, metadata := 0, 0
	seen := map[string]bool{}
	for name, data := range files {
		key := strings.ToLower(name)
		if !namePattern.MatchString(name) || strings.HasSuffix(name, ".") || seen[key] {
			return fmt.Errorf("unsupported or colliding file name %q", name)
		}
		seen[key] = true
		size += len(data)
		metadata += len(name) + len("100644 "+zeroID+" 0\t\x00")
		if metadata > maxBytes || size > maxBytes || !utf8.ValidString(data) || strings.ContainsRune(data, 0) {
			return errors.New("expected at most 128 KiB of UTF-8 text")
		}
	}
	return nil
}

// snapshot returns the same entries in Git's stage-zero index listing
// format for a read-only check against the user's index.
func (r Repo) snapshot(ctx context.Context, commit string) (map[string]string, string, error) {
	raw, err := r.object(ctx, "commit", commit)
	if err != nil {
		return nil, "", err
	}
	first, _, _ := strings.Cut(raw, "\n")
	if r.Workspace {
		return r.nested(ctx, strings.TrimPrefix(first, "tree "))
	}
	tree, err := r.object(ctx, "tree", strings.TrimPrefix(first, "tree "))
	if err != nil {
		return nil, "", err
	}
	var names, ids []string
	var previous string
	for tree != "" {
		entry, rest, ok := strings.Cut(tree, "\x00")
		name, regular := strings.CutPrefix(entry, "100644 ")
		if !ok || !regular || !namePattern.MatchString(name) || name <= previous || len(rest) < sha1.Size {
			return nil, "", errors.New("expected a flat tree of regular files")
		}
		previous = name
		id := hex.EncodeToString([]byte(rest[:sha1.Size]))
		tree = rest[sha1.Size:]
		names = append(names, name)
		ids = append(ids, id)
	}
	files, index, err := r.blobs(ctx, names, ids)
	if err != nil {
		return nil, "", err
	}
	if err := validate(files); err != nil {
		return nil, "", err
	}
	return files, index, nil
}

func (r Repo) Files(ctx context.Context, commit string) (map[string]string, error) {
	files, _, err := r.snapshot(ctx, commit)
	return files, err
}

// Head checks actual bytes, even for ignored and assume-unchanged paths.
// No status, checkout, staging, or clean/smudge filters are involved.
func (r Repo) Head(ctx context.Context) (string, error) {
	layout, err := r.git(ctx, "", "rev-parse", "--is-inside-work-tree", "--is-bare-repository", "--show-object-format", "--show-prefix")
	if err != nil {
		return "", err
	}
	if layout != "true\nfalse\nsha1\n\n" {
		return "", errors.New("expected the root of a non-bare SHA-1 checkout")
	}
	head, err := r.id(ctx, "", "rev-parse", "--verify", "HEAD")
	if err != nil {
		return "", err
	}
	files, want, err := r.snapshot(ctx, head)
	if err != nil {
		return "", err
	}
	index, err := r.git(ctx, "", "ls-files", "--stage", "-z", "--abbrev=40")
	if err != nil {
		return "", err
	}
	if index != want {
		return "", errors.New("index differs from HEAD")
	}
	if r.Workspace {
		return head, r.cleanTree(files)
	}
	entries, err := os.ReadDir(r.Dir)
	if err != nil {
		return "", err
	}
	if len(entries) != len(files)+1 {
		return "", errors.New("unexpected checkout entries")
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == ".git" {
			continue
		}
		want, ok := files[name]
		info, err := entry.Info()
		if !ok || err != nil || !info.Mode().IsRegular() || info.Mode()&0111 != 0 || info.Size() != int64(len(want)) {
			return "", errors.New("checkout differs from HEAD")
		}
		got, err := os.ReadFile(filepath.Join(r.Dir, name))
		if err != nil || string(got) != want {
			return "", errors.New("checkout differs from HEAD")
		}
	}
	return head, nil
}

// Prepare writes unreachable objects only. Persist the returned intent
// before Publish and reuse it verbatim after an interruption.
func (r Repo) Prepare(ctx context.Context, base string, files map[string]string, runID string) (Intent, error) {
	if !oid.MatchString(base) || runID == "" || strings.ContainsAny(runID, "\x00\r\n") {
		return Intent{}, errors.New("invalid delivery base or run ID")
	}
	if r.Workspace {
		return r.prepareTree(ctx, base, files, runID)
	}
	if err := validate(files); err != nil {
		return Intent{}, err
	}
	if _, err := r.object(ctx, "commit", base); err != nil {
		return Intent{}, err
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	var listing strings.Builder
	for _, name := range names {
		id, err := r.id(ctx, files[name], "hash-object", "--no-filters", "-w", "--stdin")
		if err != nil {
			return Intent{}, err
		}
		fmt.Fprintf(&listing, "100644 blob %s\t%s\x00", id, name)
	}
	tree, err := r.id(ctx, listing.String(), "mktree", "-z")
	if err != nil {
		return Intent{}, err
	}
	commit, err := r.id(ctx, "Tandem delivery "+runID+"\n", "commit-tree", tree, "-p", base)
	if err != nil {
		return Intent{}, err
	}
	return Intent{Base: base, Tree: tree, Commit: commit}, nil
}

func (r Repo) Verify(ctx context.Context, i Intent) error {
	if !oid.MatchString(i.Base) || !oid.MatchString(i.Tree) {
		return errors.New("invalid delivery intent")
	}
	raw, err := r.object(ctx, "commit", i.Commit)
	if err != nil {
		return err
	}
	headers, _, _ := strings.Cut(raw, "\n\n")
	if !strings.HasPrefix(headers, "tree "+i.Tree+"\nparent "+i.Base+"\n") || strings.Count(headers, "\nparent ") != 1 {
		return errors.New("delivery tree or parent mismatch")
	}
	if _, err := r.object(ctx, "commit", i.Base); err != nil {
		return err
	}
	_, err = r.Files(ctx, i.Commit)
	return err
}

func (r Repo) Publish(ctx context.Context, i Intent, previousTip, expectedHead string) error {
	base := previousTip
	if base == "" {
		base = expectedHead
	}
	if i.Base != base {
		return errors.New("unexpected delivery base")
	}
	if err := r.Verify(ctx, i); err != nil {
		return err
	}
	head, err := r.Head(ctx)
	if err != nil {
		return err
	}
	if head != expectedHead {
		return errors.New("checkout HEAD changed")
	}
	tip, err := r.Tip(ctx)
	if err != nil {
		return err
	}
	if tip == i.Commit {
		return nil
	}
	if tip != previousTip {
		return errors.New("delivery ref diverged")
	}
	if tip == "" {
		tip = zeroID
	}
	// The transaction guards both the checkout ref and the publication.
	// Do not follow a symbolic delivery ref to an unrelated branch.
	transaction := fmt.Sprintf("verify HEAD %s\noption no-deref\nupdate %s %s %s\n", head, delivered, i.Commit, tip)
	_, err = r.git(ctx, transaction, "update-ref", "--stdin")
	return err
}
