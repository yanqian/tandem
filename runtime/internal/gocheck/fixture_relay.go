package gocheck

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"testing"
	"time"
)

// macOS cannot apply sandbox-exec twice. The outer verifier can run the
// seven *fixed* inner checks from the immutable core test suite. Neither
// workspace paths, commands, tool settings nor verdicts cross to the host.
const fixtureModule = "module example.org/test\n\ngo 1.23\n"

type fixtureRequest struct {
	Op    string
	Files map[string]string
	Probe string
}

func fixtureHash(src string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(src)))
}

// Bind the actual gofmt'd test fixtures. A change to a trusted test must be
// reviewed here too. No general-purpose build or execution service.
func (q fixtureRequest) slot() string {
	switch q.Op {
	case "check":
		if q.Files == nil && q.Probe == "" {
			return "check"
		}
	case "compile":
		if q.Files != nil {
			return ""
		}
		// TestPreflightRealCompiler: two source pairs, before/after import repair.
		switch fixtureHash(q.Probe) {
		case "4ded1b1f405b1230fc996bb2b43ac93558f33ef9a58a4f22a58358b59c75b4d8":
			return "unused-error"
		case "d859ca08dd3adffe5c4034b848e2ee89a03b8f0940f862a57df3cd26e644633a":
			return "unused-repaired"
		case "9312653373e4b459f130ab0f384b44e2a4c00a916955e58a75186cbd6c2caf5f":
			return "mixed-error"
		case "220bbec2b3ae0e965cf77f303cb1c0c72650c9ee659037f9845941ea2e8b9dc3":
			return "mixed-repaired"
		}
	case "run":
		// TestRegressionRealSandboxDuringDelivery: exact revision and probe.
		if len(q.Files) != 3 || q.Files["go.mod"] != fixtureModule ||
			fixtureHash(q.Files["app.go"]) != "665d8502a714ac545850cf0d14043fe1a4bbafcc7e6197d62c938b3639813db5" ||
			fixtureHash(q.Files["One_test.go"]) != "f9c4c8c56d68617f563e8c42beadfc781e5f3ffa6f114c3aee2dd05d9144fdfe" {
			return ""
		}
		if q.Probe == "" {
			return "full"
		}
		if fixtureHash(q.Probe) == "767a7abb09331128fd191f0e69a01a50dcd6f9dcbd689f13489a62bd07f50acc" {
			return "http"
		}
	}
	return ""
}

type fixtureReply struct {
	Slot, Outcome, Log string
}

type fixtureHost struct {
	path   string
	runner Runner
	mu     sync.Mutex
	closed bool
	done   map[string]bool
}

func (h *fixtureHost) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.RequestURI != h.path {
		http.NotFound(w, r)
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8192))
	var q fixtureRequest
	if err != nil || json.Unmarshal(data, &q) != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	canonical, _ := json.Marshal(q)
	slot := q.slot()
	if slot == "" || !bytes.Equal(data, canonical) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, used := h.done[slot]; used || h.closed {
		w.WriteHeader(http.StatusConflict)
		return
	}
	h.done[slot] = false
	result := fixtureReply{Slot: slot}
	switch q.Op {
	case "check":
		err = h.runner.Check(r.Context())
	case "compile":
		result.Log, err = h.runner.CompileProbe(r.Context(), q.Probe)
	case "run":
		result.Log, err = h.runner.Run(r.Context(), q.Files, q.Probe)
	}
	wantDiagnostic := slot == "unused-error" || slot == "mixed-error"
	switch {
	case errors.Is(err, ErrProbeCompile) && wantDiagnostic:
		result.Outcome = "diagnostic"
	case err == nil && !wantDiagnostic:
		result.Outcome = "ok"
	default:
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	h.done[slot] = json.NewEncoder(w).Encode(result) == nil
}

// closeRelay is both cleanup and a host-side assertion. No test output or
// client-supplied status can satisfy a missing or failed slot.
func startFixtureRelay(ctx context.Context) (string, func() error, error) {
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return "", nil, err
	}
	root, err := os.MkdirTemp("/private/tmp", "tandem-fixture-")
	if err != nil {
		return "", nil, err
	}
	h := &fixtureHost{path: "/" + hex.EncodeToString(secret[:]), runner: Runner{Project: filepath.Join(root, "project"), State: filepath.Join(root, "state")}, done: map[string]bool{}}
	if err = os.Mkdir(h.runner.Project, 0700); err == nil {
		err = os.Mkdir(h.runner.State, 0700)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(h.runner.Project, "go.mod"), []byte(fixtureModule), 0600)
	}
	if err != nil {
		os.RemoveAll(root)
		return "", nil, err
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		os.RemoveAll(root)
		return "", nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	server := &http.Server{Handler: h, ReadTimeout: 5 * time.Second, WriteTimeout: 200 * time.Second, MaxHeaderBytes: 4096,
		BaseContext: func(net.Listener) context.Context { return ctx }}
	server.SetKeepAlivesEnabled(false)
	go server.Serve(ln)
	closeRelay := sync.OnceValue(func() error {
		cancel()
		server.Close()
		ln.Close()
		h.mu.Lock()
		defer h.mu.Unlock()
		h.closed = true
		if err := os.RemoveAll(root); err != nil {
			return err
		}
		for _, slot := range []string{"check", "full", "http", "unused-error", "unused-repaired", "mixed-error", "mixed-repaired"} {
			if !h.done[slot] {
				return fmt.Errorf("missing or failed nested fixture: %s", slot)
			}
		}
		return nil
	})
	return ln.Addr().String() + h.path, closeRelay, nil
}

// Installed once by core's _test.go init only. A normal binary never reads
// fixture configuration. testing.Testing is set by the Go test linker.
var fixtureEndpoint string

func InstallFixtureRelay(endpoint string) {
	if !testing.Testing() || fixtureEndpoint != "" || !regexp.MustCompile(`^127\.0\.0\.1:[1-9][0-9]{0,4}/[0-9a-f]{64}$`).MatchString(endpoint) {
		panic("invalid nested test relay")
	}
	fixtureEndpoint = endpoint
}

func relayFixture(ctx context.Context, q fixtureRequest) (string, error) {
	slot := q.slot()
	if slot == "" {
		return "", fmt.Errorf("unrecognized nested %s fixture", q.Op)
	}
	data, _ := json.Marshal(q)
	ctx, cancel := context.WithTimeout(ctx, 190*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+fixtureEndpoint, bytes.NewReader(data))
	if err != nil {
		return "", errors.New("invalid fixture request")
	}
	transport := &http.Transport{DisableKeepAlives: true}
	res, err := transport.RoundTrip(req)
	if err != nil {
		return "", errors.New("nested fixture relay unavailable")
	}
	defer res.Body.Close()
	var reply fixtureReply
	data, err = io.ReadAll(io.LimitReader(res.Body, 2*maxLog))
	if err != nil || res.StatusCode != http.StatusOK || json.Unmarshal(data, &reply) != nil || reply.Slot != slot {
		return "", fmt.Errorf("nested fixture %s failed", slot)
	}
	switch reply.Outcome {
	case "ok":
		return reply.Log, nil
	case "diagnostic":
		return reply.Log, ErrProbeCompile
	}
	return "", errors.New("unknown nested fixture result")
}
