package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"text/tabwriter"

	"github.com/jpsoftwareassociates/anton/internal/config"
	"github.com/jpsoftwareassociates/anton/internal/engine"
)

// Build metadata, overridden via -ldflags at release time.
var (
	version = "0.1.0-dev"
	commit  = "none"
)

type commonFlags struct {
	configPath string
	tag        string
	dryRun     bool
	force      bool
	jsonOutput bool
	nodes      []string
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	os.Exit(runWithContext(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	return runWithContext(context.Background(), args, stdout, stderr)
}

func runWithContext(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printHelp(stdout)
		return 0
	}

	subcmd := args[0]
	switch subcmd {
	case "version", "-v", "--version":
		_, _ = fmt.Fprintf(stdout, "anton %s (commit %s, %s %s/%s)\n",
			version, commit, runtime.Version(), runtime.GOOS, runtime.GOARCH)
		return 0
	case "help", "-h", "--help":
		if len(args) > 1 && subcmd == "help" {
			if !printSubcommandHelp(stdout, args[1]) {
				_, _ = fmt.Fprintf(stderr, "anton help: unknown command %q\n\n", args[1])
				printHelp(stderr)
				return 1
			}
			return 0
		}
		printHelp(stdout)
		return 0
	case "list", "status", "wake", "up", "drain", "off":
		return runNodeCommand(ctx, subcmd, args[1:], stdout, stderr)
	default:
		_, _ = fmt.Fprintf(stderr, "anton: unknown command %q\n\n", subcmd)
		printHelp(stderr)
		return 1
	}
}

func runNodeCommand(ctx context.Context, subcmd string, args []string, stdout, stderr io.Writer) int {
	opts, showHelp, err := parseSubcommandFlags(subcmd, args)
	if showHelp {
		printSubcommandHelp(stdout, subcmd)
		return 0
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "anton %s: %v\n", subcmd, err)
		return 1
	}

	cfgPath, err := config.ResolvePath(opts.configPath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "anton %s: %v\n", subcmd, err)
		return 1
	}

	cfg, err := config.LoadFile(cfgPath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "anton %s: %v\n", subcmd, err)
		return 1
	}

	eng, err := engine.New(cfg)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "anton %s: %v\n", subcmd, err)
		return 1
	}

	selectOpts := engine.SelectOptions{
		Nodes: opts.nodes,
		Tag:   opts.tag,
	}
	actionOpts := engine.ActionOptions{
		SelectOptions: selectOpts,
		DryRun:        opts.dryRun,
		Force:         opts.force,
	}

	switch subcmd {
	case "list":
		summaries, err := eng.List(ctx, selectOpts)
		return emitResult(subcmd, opts.jsonOutput, summaries, err, stdout, stderr, func() {
			printNodeSummaries(stdout, summaries)
		})

	case "status":
		statuses, err := eng.Status(ctx, actionOpts)
		return emitResult(subcmd, opts.jsonOutput, statuses, err, stdout, stderr, func() {
			printNodeStatuses(stdout, statuses)
		})

	case "wake":
		results, err := eng.Wake(ctx, actionOpts)
		return emitResult(subcmd, opts.jsonOutput, results, err, stdout, stderr, func() {
			printWakeResults(stdout, results)
		})

	case "up":
		results, err := eng.Up(ctx, actionOpts)
		return emitResult(subcmd, opts.jsonOutput, results, err, stdout, stderr, func() {
			printActionResults(stdout, results)
		})

	case "drain":
		results, err := eng.Drain(ctx, actionOpts)
		return emitResult(subcmd, opts.jsonOutput, results, err, stdout, stderr, func() {
			printActionResults(stdout, results)
		})

	case "off":
		results, err := eng.Off(ctx, actionOpts)
		return emitResult(subcmd, opts.jsonOutput, results, err, stdout, stderr, func() {
			printActionResults(stdout, results)
		})

	default:
		_, _ = fmt.Fprintf(stderr, "anton: unknown command %q\n", subcmd)
		return 1
	}
}

func emitResult[T any](
	subcmd string,
	asJSON bool,
	results []T,
	opErr error,
	stdout io.Writer,
	stderr io.Writer,
	renderHuman func(),
) int {
	if asJSON && (opErr == nil || len(results) > 0) {
		if err := writeJSON(stdout, results); err != nil {
			_, _ = fmt.Fprintf(stderr, "anton %s: encode json: %v\n", subcmd, err)
			return 1
		}
	}
	if opErr != nil {
		_, _ = fmt.Fprintf(stderr, "anton %s: %v\n", subcmd, opErr)
		return 1
	}
	if !asJSON {
		renderHuman()
	}
	return 0
}

func parseSubcommandFlags(subcmd string, args []string) (commonFlags, bool, error) {
	var opts commonFlags
	fs := flag.NewFlagSet(subcmd, flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	fs.StringVar(&opts.configPath, "config", "", "Path to cluster.yaml")
	fs.StringVar(&opts.tag, "tag", "", "Filter nodes by tag")
	fs.BoolVar(&opts.jsonOutput, "json", false, "Output machine-readable JSON")

	switch subcmd {
	case "wake", "drain", "off":
		fs.BoolVar(&opts.dryRun, "dry-run", false, "Plan changes without mutating nodes")
	case "up":
		fs.BoolVar(&opts.dryRun, "dry-run", false, "Plan changes without mutating nodes")
		fs.BoolVar(&opts.force, "force", false, "Skip guardrail enforcement on up")
	}

	flagArgs, posArgs := splitFlagsAndPositionals(fs, args)
	if err := fs.Parse(flagArgs); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return commonFlags{}, true, nil
		}
		return commonFlags{}, false, err
	}
	opts.nodes = append(posArgs, fs.Args()...)
	return opts, false, nil
}

// splitFlagsAndPositionals allows flags both before and after positional node IDs
// while honoring "--" as the end-of-flags delimiter.
func splitFlagsAndPositionals(fs *flag.FlagSet, args []string) (flagArgs []string, posArgs []string) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			posArgs = append(posArgs, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			posArgs = append(posArgs, arg)
			continue
		}

		trimmed := strings.TrimPrefix(arg, "--")
		if trimmed == arg {
			trimmed = strings.TrimPrefix(arg, "-")
		}
		name, _, hasEq := strings.Cut(trimmed, "=")
		flagArgs = append(flagArgs, arg)
		if hasEq || name == "h" || name == "help" {
			continue
		}
		if f := fs.Lookup(name); f != nil {
			if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && bf.IsBoolFlag() {
				continue
			}
			if i+1 < len(args) {
				i++
				flagArgs = append(flagArgs, args[i])
			}
		}
	}
	return flagArgs, posArgs
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func printNodeSummaries(w io.Writer, summaries []engine.NodeSummary) {
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "NODE\tTAGS\tTRANSPORT\tPOWER\tSUPERVISOR\tWORKLOADS")
	for _, s := range summaries {
		tags := "-"
		if len(s.Tags) > 0 {
			tags = strings.Join(s.Tags, ",")
		}
		pwr := "-"
		if s.Power != "" {
			pwr = s.Power
			if s.RelayNode != "" {
				pwr += " (via " + s.RelayNode + ")"
			}
		}
		sup := "-"
		if s.Supervisor != "" {
			sup = s.Supervisor
		}
		workloads := "-"
		if len(s.Workloads) > 0 {
			parts := make([]string, 0, len(s.Workloads))
			for _, wl := range s.Workloads {
				if wl.Slots > 1 {
					parts = append(parts, fmt.Sprintf("%s (%sx%d)", wl.ID, wl.Type, wl.Slots))
				} else {
					parts = append(parts, fmt.Sprintf("%s (%s)", wl.ID, wl.Type))
				}
			}
			workloads = strings.Join(parts, ", ")
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", s.Node, tags, s.Transport, pwr, sup, workloads)
	}
	_ = tw.Flush()
}

func printNodeStatuses(w io.Writer, statuses []engine.NodeStatus) {
	for i, st := range statuses {
		if i > 0 {
			_, _ = fmt.Fprintln(w)
		}
		reachLabel := "reachable"
		if !st.Reachable {
			reachLabel = "unreachable"
		}
		_, _ = fmt.Fprintf(w, "node %s (%s, %s)\n", st.Node, st.Transport, reachLabel)
		if st.ProbeError != "" {
			_, _ = fmt.Fprintf(w, "  probe_error: %s\n", st.ProbeError)
		}
		if len(st.Guardrails) > 0 {
			_, _ = fmt.Fprintln(w, "  guardrails:")
			for _, g := range st.Guardrails {
				state := "pass"
				if g.Skipped {
					state = "skip"
				} else if !g.Passed {
					state = "fail"
				}
				_, _ = fmt.Fprintf(w, "    - %s: %s (%s)\n", g.Name, state, g.Detail)
			}
		}
		if len(st.Workloads) > 0 {
			_, _ = fmt.Fprintln(w, "  workloads:")
			for _, wl := range st.Workloads {
				_, _ = fmt.Fprintf(w, "    - %s [%s]: %s (slots=%d, draining=%t)\n",
					wl.ID, wl.Type, wl.State, wl.ActiveSlots, wl.Draining)
				if wl.Detail != "" {
					_, _ = fmt.Fprintf(w, "      detail: %s\n", wl.Detail)
				}
				if wl.Error != "" {
					_, _ = fmt.Fprintf(w, "      error: %s\n", wl.Error)
				}
			}
		}
		if st.Error != "" {
			_, _ = fmt.Fprintf(w, "  error: %s\n", st.Error)
		}
	}
}

func printWakeResults(w io.Writer, results []engine.WakeResult) {
	for _, r := range results {
		prefix := ""
		if r.DryRun {
			prefix = "[dry-run] "
		}
		_, _ = fmt.Fprintf(w, "%s%s: %s", prefix, r.Node, r.Action)
		if r.Detail != "" {
			_, _ = fmt.Fprintf(w, " (%s)", r.Detail)
		}
		_, _ = fmt.Fprintln(w)
	}
}

func printActionResults(w io.Writer, results []engine.ActionResult) {
	for _, r := range results {
		prefix := ""
		if r.DryRun {
			prefix = "[dry-run] "
		}
		_, _ = fmt.Fprintf(w, "%s%s %s", prefix, r.Node, r.Operation)
		if r.Forced {
			_, _ = fmt.Fprint(w, " [forced]")
		}
		if r.Detail != "" {
			_, _ = fmt.Fprintf(w, ": %s", r.Detail)
		}
		_, _ = fmt.Fprintln(w)
		if r.Wake != nil {
			_, _ = fmt.Fprintf(w, "  wake: %s (%s)\n", r.Wake.Action, r.Wake.Detail)
		}
		for _, g := range r.Guardrails {
			state := "pass"
			if g.Skipped {
				state = "skip"
			} else if !g.Passed {
				state = "fail"
			}
			_, _ = fmt.Fprintf(w, "  guardrail %s: %s (%s)\n", g.Name, state, g.Detail)
		}
		for _, wl := range r.Workloads {
			_, _ = fmt.Fprintf(w, "  workload %s [%s]: %s (%s)\n", wl.ID, wl.Type, wl.Action, wl.Detail)
		}
	}
}

func printHelp(w io.Writer) {
	_, _ = fmt.Fprint(w, `anton - Lazy compute cluster orchestrator

Usage:
  anton <command> [flags] [node...]

Core Commands:
  list       List configured cluster nodes and capability tags
  status     Probe live reachability, headroom, and workload status
  wake       Wake sleeping node(s) via Wake-on-LAN (direct or relay)
  up         Wake (if needed), check guardrails, and start workloads
  drain      Gracefully drain workloads on node(s) without killing active jobs
  off        Stop/unload workloads on node(s)
  version    Print anton version and build metadata
  help       Show this help message

Common Flags:
  --config <path>   Path to cluster.yaml (overrides ANTON_CONFIG, ./cluster.yaml, ~/.config/anton/cluster.yaml)
  --tag <tag>       Filter target nodes by capability tag
  --dry-run         Plan wake/up/drain/off actions without mutating nodes
  --force           Bypass guardrail failures on 'up'
  --json            Emit machine-readable JSON output
`)
}

func printSubcommandHelp(w io.Writer, subcmd string) bool {
	switch subcmd {
	case "list":
		_, _ = fmt.Fprint(w, "Usage: anton list [--config <path>] [--tag <tag>] [--json] [node...]\n")
		return true
	case "status":
		_, _ = fmt.Fprint(w, "Usage: anton status [--config <path>] [--tag <tag>] [--json] [node...]\n")
		return true
	case "wake":
		_, _ = fmt.Fprint(w, "Usage: anton wake [--config <path>] [--tag <tag>] [--dry-run] [--json] [node...]\n")
		return true
	case "up":
		_, _ = fmt.Fprint(w, "Usage: anton up [--config <path>] [--tag <tag>] [--dry-run] [--force] [--json] [node...]\n")
		return true
	case "drain":
		_, _ = fmt.Fprint(w, "Usage: anton drain [--config <path>] [--tag <tag>] [--dry-run] [--json] [node...]\n")
		return true
	case "off":
		_, _ = fmt.Fprint(w, "Usage: anton off [--config <path>] [--tag <tag>] [--dry-run] [--json] [node...]\n")
		return true
	case "version":
		_, _ = fmt.Fprint(w, "Usage: anton version\n")
		return true
	case "help":
		printHelp(w)
		return true
	default:
		return false
	}
}
