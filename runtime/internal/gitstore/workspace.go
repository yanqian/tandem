package gitstore

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Workspace mode is explicit. Verify the entire recursive tree, including
// directories omitted by ls-tree -r, by reconstructing its Git identity.
const workspaceLimit = 8 << 20

var errTree = errors.New("unsupported or changed workspace tree")

func safePath(s string) bool {
	if len(s) > 1024 || strings.Count(s, "/") > 24 {
		return false
	}
	for _, part := range strings.Split(s, "/") {
		if !namePattern.MatchString(part) || strings.HasSuffix(part, ".") {
			return false
		}
	}
	return true
}
func digestBlob(kind, data string) string {
	return fmt.Sprintf("%x", sha1.Sum([]byte(fmt.Sprintf("%s %d\x00%s", kind, len(data), data))))
}
func validateTree(files map[string]string) error {
	if _, ok := files["go.mod"]; !ok || len(files) > 4096 {
		return errTree
	}
	seen := map[string]string{}
	size := 0
	for name, data := range files {
		size += len(data) + len(name)
		if size > workspaceLimit || !safePath(name) || !utf8.ValidString(data) || strings.IndexByte(data, 0) >= 0 {
			return errTree
		}
		parts := strings.Split(name, "/")
		for i := range parts {
			part := strings.Join(parts[:i+1], "/")
			if i < len(parts)-1 {
				part += "/"
			}
			k := strings.ToLower(strings.TrimSuffix(part, "/"))
			if old, ok := seen[k]; ok && old != part {
				return errTree
			}
			seen[k] = part
		}
	}
	return nil
}

// Use raw sorted Git entries. A directory compares as if suffixed by /.
func (r Repo) treeID(ctx context.Context, files map[string]string, write bool) (string, error) {
	byDir := map[string]map[string]string{"": {}}
	for name, value := range files {
		id := digestBlob("blob", value)
		if write {
			saved, err := r.id(ctx, value, "hash-object", "--no-filters", "-w", "--stdin")
			if err != nil || saved != id {
				return "", errTree
			}
		}
		dir, base := filepath.Split(name)
		for {
			if byDir[dir] == nil {
				byDir[dir] = map[string]string{}
			}
			byDir[dir][base] = id
			if dir == "" {
				break
			}
			dir, base = filepath.Split(strings.TrimSuffix(dir, "/"))
			base += "/"
			id = ""
		}
	}
	var build func(string) (string, error)
	build = func(dir string) (string, error) {
		var names []string
		for n := range byDir[dir] {
			names = append(names, n)
		}
		slices.Sort(names)
		var raw strings.Builder
		for _, n := range names {
			id := byDir[dir][n]
			mode := "100644"
			if id == "" {
				sub, err := build(dir + n)
				if err != nil {
					return "", err
				}
				id = sub
				mode = "40000"
			}
			sum, err := hex.DecodeString(id)
			if err != nil {
				return "", err
			}
			fmt.Fprintf(&raw, "%s %s\x00", mode, strings.TrimSuffix(n, "/"))
			raw.Write(sum)
		}
		if write {
			return r.id(ctx, raw.String(), "hash-object", "-t", "tree", "-w", "--stdin")
		}
		return digestBlob("tree", raw.String()), nil
	}
	return build("")
}
func (r Repo) nested(ctx context.Context, tree string) (map[string]string, string, error) {
	if !oid.MatchString(tree) {
		return nil, "", errTree
	}
	listing, err := r.git(ctx, "", "ls-tree", "-r", "-z", tree)
	if err != nil {
		return nil, "", err
	}
	var names, ids []string
	for _, entry := range strings.Split(strings.TrimSuffix(listing, "\x00"), "\x00") {
		meta, name, ok := strings.Cut(entry, "\t")
		id, regular := strings.CutPrefix(meta, "100644 blob ")
		if !ok || !regular || !oid.MatchString(id) || !safePath(name) || len(names) >= 4096 {
			return nil, "", errTree
		}
		names = append(names, name)
		ids = append(ids, id)
	}
	files, index, err := r.blobs(ctx, names, ids)
	if err != nil {
		return nil, "", err
	}
	if validateTree(files) != nil {
		return nil, "", errTree
	}
	rebuilt, err := r.treeID(ctx, files, false)
	if err != nil || rebuilt != tree {
		return nil, "", errTree
	}
	return files, index, nil
}

// Read one ordered batch. Both tree encodings supply verified object IDs;
// independently recompute each identity before validating the snapshot.
func (r Repo) blobs(ctx context.Context, names, ids []string) (map[string]string, string, error) {
	if len(names) == 0 || len(names) != len(ids) {
		return nil, "", errTree
	}
	batch, err := r.git(ctx, strings.Join(ids, "\n")+"\n", "cat-file", "--batch")
	if err != nil {
		return nil, "", err
	}
	return decodeBlobs(names, ids, batch)
}

func decodeBlobs(names, ids []string, batch string) (map[string]string, string, error) {
	files := map[string]string{}
	var index strings.Builder
	for i, name := range names {
		header, rest, ok := strings.Cut(batch, "\n")
		sizeText, valid := strings.CutPrefix(header, ids[i]+" blob ")
		size, err := strconv.Atoi(sizeText)
		if !ok || !valid || err != nil || strconv.Itoa(size) != sizeText || size < 0 || size >= len(rest) || rest[size] != '\n' || digestBlob("blob", rest[:size]) != ids[i] {
			return nil, "", errTree
		}
		files[name] = rest[:size]
		batch = rest[size+1:]
		fmt.Fprintf(&index, "100644 %s 0\t%s\x00", ids[i], name)
	}
	if batch != "" || len(files) != len(names) {
		return nil, "", errTree
	}
	return files, index.String(), nil
}

func (r Repo) cleanTree(files map[string]string) error {
	count := 0
	err := filepath.WalkDir(r.Dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == r.Dir {
			return nil
		}
		name, err := filepath.Rel(r.Dir, path)
		if err != nil {
			return err
		}
		if name == ".git" && d.IsDir() {
			return filepath.SkipDir
		}
		if d.IsDir() {
			return nil
		}
		want, ok := files[name]
		info, err := d.Info()
		if !ok || err != nil || !info.Mode().IsRegular() || info.Mode()&0111 != 0 || info.Size() != int64(len(want)) {
			return errTree
		}
		data, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(data, []byte(want)) {
			return errTree
		}
		count++
		return nil
	})
	if err != nil || count != len(files) {
		return errTree
	}
	return nil
}
func (r Repo) prepareTree(ctx context.Context, base string, files map[string]string, run string) (Intent, error) {
	if err := validateTree(files); err != nil {
		return Intent{}, err
	}
	if _, err := r.object(ctx, "commit", base); err != nil {
		return Intent{}, err
	}
	tree, err := r.treeID(ctx, files, true)
	if err != nil {
		return Intent{}, err
	}
	commit, err := r.id(ctx, "Tandem delivery "+run+"\n", "commit-tree", tree, "-p", base)
	return Intent{Base: base, Tree: tree, Commit: commit}, err
}
