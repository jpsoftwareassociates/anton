// Package transport defines the configurable communication seam used to
// probe and execute commands on local or remote cluster nodes.
package transport

import "context"

// Command represents an executable invocation on a target node.
type Command struct {
	Program string
	Args    []string
	Env     map[string]string
	WorkDir string
}

// Result captures the output and exit status of a remote or local command.
type Result struct {
	ExitCode int
	Stdout   string
	Stderr   string
}

// Transport abstracts how the control plane communicates with a node
// (e.g., "local", "ssh", "cloudflared-ssh", or a future "http-agent").
type Transport interface {
	// Type returns the canonical driver identifier (e.g., "local", "ssh", "cloudflared-ssh").
	Type() string

	// Probe verifies that the node is reachable and ready to accept commands.
	Probe(ctx context.Context) error

	// Exec runs a command on the node and returns its captured result.
	Exec(ctx context.Context, cmd Command) (Result, error)
}
