package codex

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// All arguments are sandbox parameters, never interpolated profile fragments.
// The only exception for data under the user's home is read-only CLI login.
// Project and State may be outside that home, including on external volumes.
const profile = `(version 1)
(allow default)
(deny process-exec)
(allow process-exec (literal (param "TARGET")))
(deny file-read* file-write* (subpath "/Users") (subpath (param "HOME"))
 (subpath "/private/tmp") (subpath "/private/var/folders") (subpath "/Volumes"))
(allow file-read-metadata)
(allow file-read* file-write* (subpath (param "WORK")))
(allow file-read-data (literal (param "AUTH")))
(deny file-write* (literal (param "LINK")))
(deny file-read* file-write* (subpath (param "PROJECT")) (subpath (param "STATE"))
 (subpath (param "M0")) (subpath (param "HISTORY")) (subpath (param "MEMORIES"))
 (subpath (param "ARCHIVE")))
`

type session struct {
	work, bin string
	params    []string
	jsonl     bool
}

func (s session) command(ctx context.Context, target string, input []byte, args ...string) ([]byte, []byte, error) {
	argv := append([]string{"-D", "TARGET=" + target}, s.params...)
	argv = append(argv, "-p", profile, target)
	return s.execute(ctx, input, "/usr/bin/sandbox-exec", append(argv, args...)...)
}

// execute starts a new process group so a timed-out CLI cannot leave children
// running with access to the temporary home.
func (s session) execute(ctx context.Context, input []byte, program string, args ...string) ([]byte, []byte, error) {
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(child, program, args...)
	cmd.Dir = s.work
	cmd.Env = []string{"HOME=" + s.work, "CODEX_HOME=" + s.work, "TMPDIR=" + s.work, "PATH=/usr/bin:/bin"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = 2 * time.Second
	stdout := limited{left: maxEvents, cancel: cancel}
	stderr := limited{left: 256 << 10, cancel: cancel}
	cmd.Stdout = &stdout
	events := eventWriter{limited: &stdout}
	if s.jsonl {
		cmd.Stdout = &events
	}
	cmd.Stderr = &stderr
	if input != nil {
		cmd.Stdin = bytes.NewReader(input)
	}
	err := cmd.Run()
	if stdout.overflow || stderr.overflow {
		err = errors.New("Codex output limit exceeded")
	} else if ctx.Err() != nil {
		err = ctx.Err()
	} else if events.rejected {
		// Internal cancellation is a failed attempt, not a worker stop.
		err = errEvents
	}
	return stdout.buf.Bytes(), stderr.buf.Bytes(), err
}

func directory(path string) (string, error) {
	if path == "" {
		return "", errors.New("missing Codex isolation directory")
	}
	p, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	p, err = filepath.EvalSymlinks(p)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(p)
	if err != nil || !info.IsDir() {
		return "", errors.New("invalid Codex isolation directory")
	}
	return p, nil
}

func (c Client) prepare(ctx context.Context, work string) (session, error) {
	var s session
	u, err := user.Current()
	if err != nil {
		return s, err
	}
	home, err := directory(u.HomeDir)
	if err != nil {
		return s, err
	}
	project, err := directory(c.Project)
	if err != nil {
		return s, err
	}
	state, err := directory(c.State)
	if err != nil {
		return s, err
	}
	// Do not use the project, PATH or a user-supplied wrapper as the
	// executable that receives subscription access.
	bin, err := filepath.EvalSymlinks("/opt/homebrew/bin/codex")
	if err != nil || !strings.HasPrefix(bin, "/opt/homebrew/Caskroom/codex/") || filepath.Base(bin) != "codex" {
		return s, errors.New("trusted Homebrew Codex CLI required")
	}
	cli := filepath.Join(home, ".codex")
	auth := filepath.Join(cli, "auth.json")
	link := filepath.Join(work, "auth.json")
	if err := os.Symlink(auth, link); err != nil {
		return s, err
	}
	s = session{work: work, bin: bin}
	for key, path := range map[string]string{
		"HOME": home, "AUTH": auth, "LINK": link, "WORK": work, "PROJECT": project, "STATE": state,
		"M0":      filepath.Join(home, ".local/share/tandem/m0"),
		"HISTORY": filepath.Join(cli, "sessions"), "MEMORIES": filepath.Join(cli, "memories"),
		"ARCHIVE": filepath.Join(cli, "archived_sessions"),
	} {
		s.params = append(s.params, "-D", key+"="+path)
	}
	check, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	for _, path := range []string{project, state, cli} {
		out, stderr, err := s.command(check, "/bin/cat", nil, path)
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 || len(out) != 0 || !bytes.HasSuffix(stderr, []byte(": Operation not permitted\n")) {
			if check.Err() != nil {
				return s, check.Err()
			}
			return s, errors.New("Codex sandbox read denial not verified")
		}
	}
	out, stderr, err := s.command(check, s.bin, nil, "login", "status")
	if err != nil {
		return s, fmt.Errorf("Codex ChatGPT login required: %w", err)
	}
	for _, line := range bytes.Split(append(append(out, '\n'), stderr...), []byte("\n")) {
		if string(line) == "Logged in using ChatGPT" {
			return s, nil
		}
	}
	return s, errors.New("Codex ChatGPT login required")
}

const disabled = "shell_tool apps plugins multi_agent multi_agent_v2 memories code_mode_host computer_use browser_use view_image image_generation goals sleep_tool tool_suggest hooks shell_snapshot"

func (c Client) run(ctx context.Context, request, schema []byte) ([]byte, []byte, error) {
	if !regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,100}$`).MatchString(c.Model) {
		return nil, nil, errors.New("explicit Codex model required")
	}
	ctx, cancel := context.WithTimeout(ctx, 240*time.Second)
	defer cancel()
	work, err := os.MkdirTemp("/private/tmp", "tandem-codex-")
	if err != nil {
		return nil, nil, err
	}
	defer os.RemoveAll(work)
	s, err := c.prepare(ctx, work)
	if err != nil || request == nil {
		return nil, nil, err
	}
	in, out := filepath.Join(work, "schema.json"), filepath.Join(work, "answer.json")
	if err := os.WriteFile(in, schema, 0600); err != nil {
		return nil, nil, err
	}
	args := []string{"exec", "--model", c.Model, "--ephemeral", "--ignore-user-config", "--ignore-rules", "--skip-git-repo-check",
		"--no-read-memories", "--no-subagents", "--web-search", "disabled", "--sandbox", "read-only", "--output-schema", in,
		"--output-last-message", out, "--json", "-c", `forced_login_method="chatgpt"`, "-c", `approval_policy="never"`,
		"-c", fmt.Sprintf("sqlite_home=%q", work), "-c", fmt.Sprintf("log_dir=%q", work)}
	for _, feature := range strings.Fields(disabled) {
		args = append(args, "--disable", feature)
	}
	s.jsonl = true // Only exec --json. Isolation probes and login have plain output.
	events, _, err := s.command(ctx, s.bin, request, append(args, "-")...)
	if err != nil {
		return nil, events, fmt.Errorf("Codex exec: %w", err)
	}
	file, err := os.Open(out)
	if err != nil {
		return nil, events, errors.New("missing Codex answer")
	}
	defer file.Close()
	answer, err := io.ReadAll(io.LimitReader(file, maxAnswer+1))
	if err != nil {
		return nil, events, err
	}
	if err := bind(events, answer); err != nil {
		return nil, events, err
	}
	return answer, events, nil
}
