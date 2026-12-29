// Command tandem manages one project's local delivery queue.
package main

import (
	"context"
	"encoding/json"
	"errors"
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

const invalidArguments diagnostic = "invalid arguments, see tandem --help"

type options struct {
	confirm, expectedHead, onboardModel                                string
	httpMode                                                           bool
	project, model, entry, target                                      string
	selfHost, localEdits, preserveDiagnostics, replace, retry, regOnce bool
	allow                                                              []string
	priority                                                           int
	once, keepAwake                                                    bool
	constraintID                                                       *string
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
	onboard := addCommand("onboard", "Discover Go commands, preview scope and confirm enrollment", 0)
	onboard.Flags().StringVar(&o.entry, "cli", "", "selected Go command directory")
	onboard.Flags().BoolVar(&o.httpMode, "http", false, "select a flat Go HTTP service")
	onboard.Flags().StringArrayVar(&o.allow, "allow", nil, "exact source or fresh test path (repeat)")
	onboard.Flags().StringVar(&o.confirm, "confirm", "", "apply a reviewed preview digest")
	onboard.Flags().StringVar(&o.onboardModel, "model", "gpt-6.2-astra", "Codex subscription model")
	onboard.Flags().BoolVar(&o.localEdits, "local-edits", false, "use digest-bound local edits")
	initCmd := addCommand("init", "Create private project configuration", 0)
	initCmd.Flags().BoolVar(&o.localEdits, "local-edits", false, "use digest-bound local edits for existing Go files")
	initCmd.Flags().BoolVar(&o.preserveDiagnostics, "preserve-diagnostics", false, "protect existing Tandem main.go diagnostic returns during self-hosting")
	initCmd.Flags().BoolVar(&o.selfHost, "self-host", false, "isolate the Tandem CLI, core and all packages linking them during trusted checks")
	initCmd.Flags().StringArrayVar(&o.allow, "allow", nil, "permitted Go filename (repeat for source and test files)")
	initCmd.Flags().StringVar(&o.model, "model", "gpt-6-astra", "Codex model")
	initCmd.Flags().StringVar(&o.entry, "cli", "", "Go CLI package directory in a trusted multi-module checkout")
	initCmd.Flags().StringVar(&o.target, "check-target", "", "trusted baseline Make target for CLI-only source changes")
	addCommand("recovery ID", "Classify unfinished work without starting a worker", 1)
	recoverCmd := addCommand("recover ID", "Authorize a bounded recovery of the failed operation", 1)
	recoverCmd.Flags().BoolVar(&o.replace, "replace-agent", false, "use a fresh isolated session")
	recoverCmd.Flags().BoolVar(&o.retry, "retry", false, "retry a recoverable execution failure")
	addCommand("regression-worker", "Recheck deliveries in the background", 0).Flags().BoolVar(&o.regOnce, "once", false, "process at most one revision")
	addCommand("regression-status", "Report affected deliveries and validation history", 0)
	addCommand("release-check COMMIT", "Require verified regression evidence for an exact revision", 1)
	addCommand("regression-resolve FAILED_COMMIT FIX_COMMIT", "Bind a regression to a later, fully checked repair", 2)
	addCommand("doctor", "Check project, execution isolation and Codex login", 0)
	addCommand("plan REQUEST.txt", "Draft and independently review small public contracts without enqueueing", 1)
	confirm := addCommand("enqueue-plan PLAN_ID", "Confirm all reviewed contracts in one transaction", 1)
	confirm.Flags().IntVar(&o.priority, "priority", 0, "initial priority for the whole plan")
	addCommand("inspect CONTRACT.yaml", "Preview a public contract", 1)
	constraints := addCommand("constraints CONTRACT.yaml", "List engineering constraint IDs or check one ID", 1)
	id := constraints.Flags().String("id", "", "check whether this engineering constraint ID exists")
	constraints.PreRun = func(cmd *cobra.Command, args []string) {
		if cmd.Flags().Changed("id") {
			o.constraintID = id
		}
	}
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
			message = invalidArguments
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
	switch command {
	case "inspect":
		return inspectContract(args[0])
	case "constraints":
		return queryConstraints(args[0], o.constraintID)
	}
	project, state, e := core.Locations(o.project)
	if e != nil {
		return nil, diagnostic("cannot resolve project and private state directories")
	}
	ok := map[string]bool{"ok": true}
	if command == "onboard" {
		return o.onboard(ctx, project, state)
	}
	if command == "init" {
		repo := gitstore.Repo{Dir: project, Workspace: o.entry != ""}
		head, e := repo.Head(ctx)
		if e != nil || o.expectedHead != "" && head != o.expectedHead {
			return nil, diagnostic("expected a clean, supported Git checkout with a committed Go module")
		}
		files, e := repo.Files(ctx, head)
		if e != nil {
			return nil, diagnostic("cannot read project snapshot")
		}
		base := ""
		if o.entry != "" {
			base = head
			if core.ValidateWorkspace(files, o.entry, o.target, o.allow, o.selfHost) != nil {
				return nil, diagnostic("invalid CLI project, package scope or check target")
			}
		}
		if core.InitProjectWithEdits(project, state, o.model, o.allow, o.entry, o.target, base, o.selfHost, core.EditOptions{Local: o.localEdits, PreserveDiagnostics: o.preserveDiagnostics}) != nil {
			return nil, diagnostic("cannot initialize project, check existing configuration, permissions, model and allowed Go source and test filenames")
		}
		// Initialize the journal here so the very first queue query is read-only.
		journal, err := core.Open(project, state)
		if err != nil || journal.Close() != nil {
			return nil, diagnostic("cannot initialize the project journal")
		}
		return ok, nil
	}
	if command == "regression-status" {
		report, err := core.ReadRegressionStatus(ctx, project, state)
		if err != nil {
			return nil, diagnostic("regression history unavailable")
		}
		return report, nil
	}
	if command == "recovery" {
		report, err := core.ReadRecovery(ctx, project, state, args[0])
		if err != nil {
			return nil, diagnostic("recovery status unavailable")
		}
		return report, nil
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
	case "recover":
		if o.replace == o.retry {
			return nil, diagnostic("select exactly one recovery action")
		}
		action := "retry"
		if o.replace {
			action = "replace-agent"
		}
		report, err := engine.Recover(ctx, args[0], action)
		if err != nil {
			return nil, diagnostic("recovery denied, inspect recovery status")
		}
		return report, nil
	case "regression-worker":
		if engine.RegressionWorker(ctx, o.regOnce) != nil {
			return nil, diagnostic("regression worker stopped, inspect regression-status")
		}
	case "release-check":
		if engine.ReleaseCheck(ctx, args[0]) != nil {
			return nil, diagnostic("release blocked, verify the exact delivery and its regression results")
		}
	case "regression-resolve":
		if engine.ResolveRegression(ctx, args[0], args[1]) != nil {
			return nil, diagnostic("repair cannot resolve this regression")
		}
	case "doctor":
		if engine.Doctor(ctx) != nil {
			return nil, diagnostic("preflight failed, check Git checkout, Go toolchain, macOS isolation and Codex subscription login")
		}
	case "plan":
		file, err := os.Open(args[0])
		if err != nil {
			return nil, diagnostic("cannot open planning request")
		}
		defer file.Close()
		data, err := io.ReadAll(io.LimitReader(file, 32769))
		if err != nil {
			return nil, diagnostic("cannot read planning request")
		}
		draft, err := engine.PlanFeatures(ctx, string(data))
		if errors.Is(err, core.ErrPlanningScope) {
			return nil, diagnostic("planning needs repository context and authorized source and new test paths")
		}
		if errors.Is(err, core.ErrPlanningSnapshot) {
			return nil, diagnostic("repository snapshot unavailable or changed, verify the baseline and plan again")
		}
		if err != nil {
			return nil, diagnostic("cannot produce a verified feature plan, check request and scope")
		}
		return draft, nil
	case "enqueue-plan":
		if err := engine.EnqueuePlan(ctx, args[0], o.priority); err != nil {
			if errors.Is(err, core.ErrTestPathReserved) {
				return nil, diagnostic("new test path reserved by an unfinished job, select a different test file")
			}
			if errors.Is(err, core.ErrPlanningSnapshot) {
				return nil, diagnostic("repository snapshot changed, plan again")
			}
			return nil, diagnostic("plan unavailable, changed, rejected or already confirmed")
		}
	case "add":
		c, e := core.LoadContract(args[0])
		if e != nil {
			return nil, diagnostic("cannot read a valid contract, check the YAML schema and unique criterion IDs")
		}
		if err := engine.Add(ctx, c, o.priority); err != nil {
			if errors.Is(err, core.ErrTestPathReserved) {
				return nil, diagnostic("new test path reserved by an unfinished job, select a different test file")
			}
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
