// Package transport defines the configurable communication seam used to
// probe and execute commands on local or remote cluster nodes.
package transport

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

const (
	// TypeLocal executes commands directly on the local host.
	TypeLocal = "local"
	// TypeSSH executes commands over system ssh.
	TypeSSH = "ssh"
	// TypeCloudflaredSSH executes commands over ssh with cloudflared ProxyCommand.
	TypeCloudflaredSSH = "cloudflared-ssh"

	// DefaultConnectTimeout is used for remote transports when ConnectTimeout <= 0.
	DefaultConnectTimeout = 10 * time.Second

	defaultWaitDelay = 2 * time.Second
)

var (
	// ErrInvalidOption indicates invalid transport options or command fields.
	ErrInvalidOption = errors.New("invalid transport option")
	// ErrBinaryNotFound indicates a required transport or command binary is missing from PATH.
	ErrBinaryNotFound = errors.New("required binary not found")
	// ErrTimeout indicates the transport operation exceeded the context deadline.
	ErrTimeout = errors.New("transport operation timed out")
	// ErrCanceled indicates the transport operation was canceled via context.
	ErrCanceled = errors.New("transport operation canceled")
	// ErrNonZeroExit indicates a probe command exited with a non-zero status code.
	ErrNonZeroExit = errors.New("command exited with non-zero status")
)

// Error provides structured context for transport failures such as invalid
// configuration, missing binaries, context cancellation/timeouts, and failed probes.
type Error struct {
	Driver   string
	Op       string
	Program  string
	ExitCode int
	Stderr   string
	Err      error
}

// Error formats a human-readable error message while preserving wrapped errors.
func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString("transport")
	if e.Driver != "" {
		b.WriteString(" (")
		b.WriteString(e.Driver)
		b.WriteByte(')')
	}
	if e.Op != "" {
		b.WriteByte(' ')
		b.WriteString(e.Op)
	}
	if e.Program != "" {
		b.WriteString(" [")
		b.WriteString(e.Program)
		b.WriteByte(']')
	}
	if e.ExitCode != 0 {
		fmt.Fprintf(&b, " exited %d", e.ExitCode)
	}
	if e.Err != nil {
		b.WriteString(": ")
		b.WriteString(e.Err.Error())
	}
	if s := strings.TrimSpace(e.Stderr); s != "" {
		b.WriteString(": ")
		b.WriteString(s)
	}
	return b.String()
}

// Unwrap returns the underlying sentinel or cause error.
func (e *Error) Unwrap() error {
	return e.Err
}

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

// Options configures a Transport instance independently of config file schemas.
type Options struct {
	Type           string
	Target         string
	Host           string
	User           string
	ConnectTimeout time.Duration
}

// New constructs a Transport from Options.
func New(opts Options) (Transport, error) {
	switch opts.Type {
	case TypeLocal:
		return NewLocal(), nil
	case TypeSSH:
		return NewSSH(opts)
	case TypeCloudflaredSSH:
		return NewCloudflaredSSH(opts)
	default:
		return nil, &Error{
			Driver: opts.Type,
			Op:     "new",
			Err:    fmt.Errorf("%w: unsupported transport type %q", ErrInvalidOption, opts.Type),
		}
	}
}

func validateCommand(driver string, cmd Command) error {
	if strings.TrimSpace(cmd.Program) == "" {
		return &Error{
			Driver: driver,
			Op:     "exec",
			Err:    fmt.Errorf("%w: command program is required", ErrInvalidOption),
		}
	}
	for k := range cmd.Env {
		if !isValidEnvKey(k) {
			return &Error{
				Driver:  driver,
				Op:      "exec",
				Program: cmd.Program,
				Err:     fmt.Errorf("%w: invalid environment variable name %q", ErrInvalidOption, k),
			}
		}
	}
	return nil
}

func isValidEnvKey(key string) bool {
	if key == "" {
		return false
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		isAlpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if i == 0 {
			if !isAlpha {
				return false
			}
		} else if !isAlpha && !isDigit {
			return false
		}
	}
	return true
}

func runSubprocess(ctx context.Context, driver, op, program string, args []string, env []string, workDir string) (Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return Result{ExitCode: -1}, contextError(driver, op, program, -1, "", err)
	}

	c := exec.CommandContext(ctx, program, args...)
	c.WaitDelay = defaultWaitDelay
	if workDir != "" {
		c.Dir = workDir
	}
	if env != nil {
		c.Env = env
	}

	var stdoutBuf, stderrBuf bytes.Buffer
	c.Stdout = &stdoutBuf
	c.Stderr = &stderrBuf

	err := c.Run()
	res := Result{
		Stdout: stdoutBuf.String(),
		Stderr: stderrBuf.String(),
	}

	if err == nil {
		return res, nil
	}

	exitCode := -1
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		exitCode = exitErr.ExitCode()
		res.ExitCode = exitCode
	} else {
		res.ExitCode = -1
	}

	if ctxErr := ctx.Err(); ctxErr != nil {
		return res, contextError(driver, op, program, res.ExitCode, res.Stderr, ctxErr)
	}

	if errors.Is(err, exec.ErrNotFound) {
		return res, &Error{
			Driver:   driver,
			Op:       op,
			Program:  program,
			ExitCode: -1,
			Stderr:   res.Stderr,
			Err:      errors.Join(ErrBinaryNotFound, err),
		}
	}

	if exitErr != nil {
		return res, nil
	}

	return res, &Error{
		Driver:   driver,
		Op:       op,
		Program:  program,
		ExitCode: -1,
		Stderr:   res.Stderr,
		Err:      err,
	}
}

func contextError(driver, op, program string, exitCode int, stderr string, ctxErr error) error {
	sentinel := ErrCanceled
	if errors.Is(ctxErr, context.DeadlineExceeded) {
		sentinel = ErrTimeout
	}
	return &Error{
		Driver:   driver,
		Op:       op,
		Program:  program,
		ExitCode: exitCode,
		Stderr:   stderr,
		Err:      errors.Join(sentinel, ctxErr),
	}
}

func probeWithTransport(ctx context.Context, tx Transport) error {
	res, err := tx.Exec(ctx, Command{Program: "true"})
	if err != nil {
		var te *Error
		if errors.As(err, &te) {
			return &Error{
				Driver:   tx.Type(),
				Op:       "probe",
				Program:  te.Program,
				ExitCode: te.ExitCode,
				Stderr:   te.Stderr,
				Err:      te.Err,
			}
		}
		return &Error{
			Driver:   tx.Type(),
			Op:       "probe",
			Program:  "true",
			ExitCode: -1,
			Err:      err,
		}
	}
	if res.ExitCode != 0 {
		return &Error{
			Driver:   tx.Type(),
			Op:       "probe",
			Program:  "true",
			ExitCode: res.ExitCode,
			Stderr:   res.Stderr,
			Err:      ErrNonZeroExit,
		}
	}
	return nil
}
