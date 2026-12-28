// Command tandem manages one project's local delivery queue.
package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"github.com/spf13/cobra"
	"tandem.local/runtime/internal/core"
	"tandem.local/runtime/internal/gitstore"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// Only these static diagnostics cross the CLI boundary. Flag parser errors,
// YAML errors and worker failures can contain private values.
type diagnostic string

func (d diagnostic) Error() string { return string(d) }

type options struct {
	project, model  string
	allow           []string
	priority        int
	once, keepAwake bool
}

func run(ctx context.Context, args []string, out, stderr io.Writer) int {
	var o options
	root := &cobra.Command{
		Use: "tandem", Short: "Manage a local project delivery queue",
		SilenceUsage: true, SilenceErrors: true,
		CompletionOptions: cobra.CompletionOptions{DisableDefaultCmd: true},
	}
	root.SetOut(out)
	root.SetErr(stderr)
	root.SetArgs(args)
	root.PersistentFlags().StringVar(&o.project, "project", ".", "root of the project checkout")
	addCommand := func(use, short string, n int) *cobra.Command {
		cmd := &cobra.Command{
			Use: use, Short: short, Args: cobra.ExactArgs(n),
			RunE: func(cmd *cobra.Command, args []string) error {
				result, err := o.execute(cmd.Context(), cmd.Name(), args)
				if err != nil {
					return err
				}
				if err := json.NewEncoder(out).Encode(result); err != nil {
					return diagnostic("cannot write result")
				}
				return nil
			},
		}
		root.AddCommand(cmd)
		return cmd
	}
	initCmd := addCommand("init", "Create private project configuration", 0)
	initCmd.Flags().StringArrayVar(&o.allow, "allow", nil, "permitted Go filename (repeat for source and test files)")
	initCmd.Flags().StringVar(&o.model, "model", "gpt-6-astra", "Codex model")
	addCommand("doctor", "Check project, execution isolation and Codex login", 0)
	addCmd := addCommand("add CONTRACT.yaml", "Confirm and enqueue a public contract", 1)
	addCmd.Flags().IntVar(&o.priority, "priority", 0, "higher priority runs first among ready jobs")
	priorityCmd := addCommand("prioritize ID PRIORITY", "Change the priority of a queued contract", 2)
	priorityCmd.Flags().SetInterspersed(false) // Accept a negative positional PRIORITY.
	addCommand("status", "List queue, run and delivery status", 0)
	addCommand("queue", "Show scheduling order, backlog and wait times without verifying receipts", 0)
	addCommand("timing ID", "Show recorded wall time, without verifying delivery or correctness", 1)
	worker := addCommand("worker", "Resume or claim work, waiting when idle", 0)
	worker.Flags().BoolVar(&o.once, "once", false, "process at most one job and exit")
	worker.Flags().BoolVar(&o.keepAwake, "keep-awake", false, "prevent idle sleep during active work")
	addCommand("verify", "Verify the local delivery history and receipts", 0)
	// Cobra's default help command echoes unrecognized arguments.
	root.SetHelpCommand(&cobra.Command{Use: "help [COMMAND]", Short: "Show command help", Args: cobra.MaximumNArgs(1), RunE: func(_ *cobra.Command, args []string) error {
		if len(args) == 0 {
			return root.Help()
		}
		for _, c := range root.Commands() {
			if c.Name() == args[0] {
				return c.Help()
			}
		}
		return diagnostic("unknown command, see tandem --help")
	}})
	if err := root.ExecuteContext(ctx); err != nil {
		message, ok := err.(diagnostic)
		if !ok {
			message = "invalid arguments, see tandem --help"
		}
		if ctx.Err() != nil {
			message = "interrupted"
		}
		_ = json.NewEncoder(stderr).Encode(map[string]string{"error": string(message)})
		return 1
	}
	return 0
}

func (o options) execute(ctx context.Context, command string, args []string) (result any, err error) {
	project, state, e := core.Locations(o.project)
	if e != nil {
		return nil, diagnostic("cannot resolve project and private state directories")
	}
	ok := map[string]bool{"ok": true}
	if command == "init" {
		repo := gitstore.Repo{Dir: project}
		head, e := repo.Head(ctx)
		if e != nil {
			return nil, diagnostic("expected a clean Git checkout with a committed flat Go module")
		}
		if _, e = repo.Files(ctx, head); e != nil {
			return nil, diagnostic("cannot read project snapshot")
		}
		if core.Init(project, state, o.model, o.allow) != nil {
			return nil, diagnostic("cannot initialize project, check existing configuration, permissions, model and allowed Go source and test filenames")
		}
		// Initialize the journal here so the very first queue query is read-only.
		journal, err := core.Open(project, state)
		if err != nil || journal.Close() != nil {
			return nil, diagnostic("cannot initialize the project journal")
		}
		return ok, nil
	}
	if command == "queue" {
		q, err := core.ReadQueue(ctx, project, state)
		if err != nil {
			return nil, diagnostic("cannot read queue, check private state, policy and job history")
		}
		return q, nil
	}
	if command == "timing" {
		report, err := core.ReadTiming(ctx, project, state, args[0])
		if err == core.ErrTimeline {
			return nil, diagnostic("inconsistent timing records, check clock and job history")
		}
		if err != nil {
			return nil, diagnostic("cannot read timing, check job ID and private state")
		}
		return report, nil
	}
	engine, e := core.Open(project, state)
	if e != nil {
		return nil, diagnostic("cannot open private project state, check initialization and permissions")
	}
	defer func() {
		if engine.Close() != nil && err == nil {
			err = diagnostic("cannot close project state")
		}
	}()
	switch command {
	case "doctor":
		if engine.Doctor(ctx) != nil {
			return nil, diagnostic("preflight failed, check Git checkout, Go toolchain, macOS isolation and Codex subscription login")
		}
	case "add":
		c, e := core.LoadContract(args[0])
		if e != nil {
			return nil, diagnostic("cannot read a valid contract, check the YAML schema and unique criterion IDs")
		}
		if engine.Add(ctx, c, o.priority) != nil {
			return nil, diagnostic("cannot enqueue contract, check its ID, dependencies and project configuration")
		}
	case "prioritize":
		n, e := strconv.Atoi(args[1])
		if e != nil {
			return nil, diagnostic("priority must be an integer")
		}
		if engine.Prioritize(args[0], n) != nil {
			return nil, diagnostic("cannot change priority, check that the job is queued")
		}
	case "status":
		jobs, e := engine.Status()
		if e != nil {
			return nil, diagnostic("cannot read job status")
		}
		return jobs, nil
	case "worker":
		engine.KeepAwake = o.keepAwake
		if engine.Work(ctx, o.once) != nil {
			return nil, diagnostic("worker stopped, check tandem status and tandem doctor")
		}
	case "verify":
		if engine.Verify(ctx) != nil {
			return nil, diagnostic("could not verify local delivery history and receipts")
		}
	default:
		return nil, diagnostic("unknown command, see tandem --help")
	}
	return ok, nil
}
