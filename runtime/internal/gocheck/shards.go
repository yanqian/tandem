package gocheck

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Use the compiler's build selection, including race tags. Never execute an
// editable binary to obtain its inventory. Only Go identifiers enter a filter.
func prepareShards(ctx context.Context, tool, root, work string, env []string) ([][]string, error) {
	dir := filepath.Join(root, hostCore)
	cmd := exec.CommandContext(ctx, tool, "list", "-race", "-json=TestGoFiles,XTestGoFiles", ".")
	cmd.Dir, cmd.Env = dir, env
	var listing output
	cmd.Stdout = &listing
	var src struct{ TestGoFiles, XTestGoFiles []string }
	if err := cmd.Run(); err != nil || listing.overflow || json.Unmarshal(listing.data.Bytes(), &src) != nil {
		return nil, errors.New("missing core test inventory")
	}
	var names []string
	for _, name := range append(src.TestGoFiles, src.XTestGoFiles...) {
		if filepath.Base(name) != name || !strings.HasSuffix(name, "_test.go") {
			return nil, errors.New("invalid test path")
		}
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Recv != nil {
				continue
			}
			n := fn.Name.Name
			rest, test := strings.CutPrefix(n, "Test")
			next, _ := utf8.DecodeRuneInString(rest)
			if test && !unicode.IsLower(next) {
				names = append(names, n)
			}
		}
	}
	groups, launcher, err := shardPlan(names, runtime.GOMAXPROCS(0))
	if err != nil {
		return nil, err
	}
	return groups, os.WriteFile(filepath.Join(work, "shards"), []byte(launcher), 0700)
}

// Give each process its own scratch space via the original sandbox launcher.
// The final group is the complement, so examples, fuzz seeds and unfamiliar
// future tests are never filtered out. Always wait for every child.
func shardPlan(names []string, cpus int) ([][]string, string, error) {
	if len(names) == 0 {
		return nil, "", errors.New("empty core suite")
	}
	buckets := make([][]string, min(6, max(1, cpus/2)))
	seen := map[string]bool{}
	for _, name := range names {
		if !token.IsIdentifier(name) || !strings.HasPrefix(name, "Test") || name == "TestMain" || seen[name] {
			return nil, "", errors.New("invalid or duplicate core test")
		}
		seen[name] = true
		digest := sha256.Sum256([]byte(name))
		index := int(binary.BigEndian.Uint16(digest[:2])) % len(buckets)
		buckets[index] = append(buckets[index], name)
	}
	groups := slices.DeleteFunc(buckets, func(g []string) bool { return len(g) == 0 })
	var script strings.Builder
	script.WriteString("#!/bin/sh\nset -eu\nexport TANDEM_SHARDED=1\nrc=0\n")
	var previous []string
	for i, group := range groups {
		filter := ""
		if i < len(groups)-1 {
			filter = " '-test.run=^(" + strings.Join(group, "|") + ")$'"
			previous = append(previous, group...)
		} else if len(previous) > 0 {
			filter = " '-test.skip=^(" + strings.Join(previous, "|") + ")$'"
		}
		fmt.Fprintf(&script, "(ulimit -f 2048 && exec \"$@\"%s) > \"$WORK/core.%d\" 2>&1 &\npid%d=$!\n", filter, i, i)
	}
	for i := range groups {
		fmt.Fprintf(&script, "wait \"$pid%d\" || rc=1\n", i)
	}
	for i := range groups {
		fmt.Fprintf(&script, "/bin/cat \"$WORK/core.%d\"\n", i)
	}
	script.WriteString("exit \"$rc\"\n")
	return groups, script.String(), nil
}

// Original opt-in tests still report SKIP. The caller separately requires
// an observed PASS (and never a SKIP) for every candidate regression test.
func verifyShards(work string, groups [][]string) error {
	for i, group := range groups {
		log, err := os.ReadFile(filepath.Join(work, fmt.Sprintf("core.%d", i)))
		if err != nil || len(log) > maxLog || !strings.HasSuffix(string(log), "\nPASS\n") {
			return errors.New("incomplete core shard")
		}
		want := map[string]int{}
		for _, n := range group {
			want[n] = 0
		}
		for _, line := range strings.Split(string(log), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 3 || fields[0] != "===" && fields[0] != "---" {
				continue
			}
			n := fields[2]
			if fields[1] == "FAIL:" || fields[1] == "SKIP:" && !optionalCoreTest(n) {
				return fmt.Errorf("failed or skipped required test %q", n)
			}
			if !strings.HasPrefix(n, "Test") || strings.Contains(n, "/") {
				continue
			}
			state, ok := want[n]
			switch fields[1] {
			case "RUN":
				if fields[0] != "===" || !ok || state != 0 {
					return fmt.Errorf("unexpected core test %q", n)
				}
				want[n] = 1
			case "PASS:", "SKIP:":
				if fields[0] != "---" || !ok || state != 1 {
					return fmt.Errorf("unexpected core result %q", n)
				}
				want[n] = 2
			}
		}
		for n, state := range want {
			if state != 2 {
				return fmt.Errorf("missing core result %q", n)
			}
		}
	}
	return nil
}

// These tests explicitly require private operator inputs, an additional
// host controller or a live subscription. No new skip is implicit.
func optionalCoreTest(name string) bool {
	switch name {
	case "TestM16Blind", "TestLiveD04Repair", "TestM14Blind", "TestM16RepairPilot", "TestNormalBlind", "TestStationControllerHost", "TestM16CollectorRecheck":
		return true
	}
	return false
}
