package main

import (
	"fmt"
	"io"
	"os"
	"runtime"
)

// Build metadata, overridden via -ldflags at release time.
var (
	version = "0.1.0-dev"
	commit  = "none"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printHelp(stdout)
		return 0
	}

	switch args[0] {
	case "version", "-v", "--version":
		_, _ = fmt.Fprintf(stdout, "anton %s (commit %s, %s %s/%s)\n",
			version, commit, runtime.Version(), runtime.GOOS, runtime.GOARCH)
		return 0
	case "help", "-h", "--help":
		printHelp(stdout)
		return 0
	case "list", "status", "wake", "up", "drain", "off":
		_, _ = fmt.Fprintf(stderr, "anton %s: not yet implemented (see Milestone 1 tracking issues)\n", args[0])
		return 2
	default:
		_, _ = fmt.Fprintf(stderr, "anton: unknown command %q\n\n", args[0])
		printHelp(stderr)
		return 1
	}
}

func printHelp(w io.Writer) {
	_, _ = fmt.Fprint(w, `anton - Lazy compute cluster orchestrator

Usage:
  anton <command> [flags]

Core Commands:
  list       List configured cluster nodes and capability tags
  status     Probe live reachability, headroom, and workload status
  wake       Wake sleeping node(s) via Wake-on-LAN (direct or relay)
  up         Wake (if needed), check guardrails, and start workloads
  drain      Gracefully drain workloads on node(s) without killing active jobs
  off        Stop/unload workloads on node(s)
  version    Print anton version and build metadata
  help       Show this help message
`)
}
