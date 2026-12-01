package transport

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os/exec"
	"sort"
	"strings"
	"time"
	"unicode"
)

type sshTransport struct {
	opts Options
}

type cloudflaredSSHTransport struct {
	opts Options
}

// NewSSH constructs a Transport that executes commands over system ssh.
func NewSSH(opts Options) (Transport, error) {
	if err := validateSSHOptions(opts); err != nil {
		return nil, err
	}
	opts.Type = TypeSSH
	return &sshTransport{opts: opts}, nil
}

// NewCloudflaredSSH constructs a Transport that executes commands over ssh using
// `cloudflared access ssh --hostname <host>` as ProxyCommand.
func NewCloudflaredSSH(opts Options) (Transport, error) {
	if err := validateCloudflaredOptions(opts); err != nil {
		return nil, err
	}
	opts.Type = TypeCloudflaredSSH
	return &cloudflaredSSHTransport{opts: opts}, nil
}

func (s *sshTransport) Type() string {
	return TypeSSH
}

func (s *sshTransport) Probe(ctx context.Context) error {
	return probeWithTransport(ctx, s)
}

func (s *sshTransport) Exec(ctx context.Context, cmd Command) (Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return Result{ExitCode: -1}, contextError(TypeSSH, "exec", "ssh", -1, "", err)
	}
	if err := validateCommand(TypeSSH, cmd); err != nil {
		return Result{ExitCode: -1}, err
	}
	if _, err := exec.LookPath("ssh"); err != nil {
		return Result{ExitCode: -1}, &Error{
			Driver:   TypeSSH,
			Op:       "exec",
			Program:  "ssh",
			ExitCode: -1,
			Err:      errors.Join(ErrBinaryNotFound, err),
		}
	}
	args := BuildSSHArgs(s.opts, cmd)
	return runSubprocess(ctx, TypeSSH, "exec", "ssh", args, nil, "")
}

func (c *cloudflaredSSHTransport) Type() string {
	return TypeCloudflaredSSH
}

func (c *cloudflaredSSHTransport) Probe(ctx context.Context) error {
	return probeWithTransport(ctx, c)
}

func (c *cloudflaredSSHTransport) Exec(ctx context.Context, cmd Command) (Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return Result{ExitCode: -1}, contextError(TypeCloudflaredSSH, "exec", "ssh", -1, "", err)
	}
	args, err := BuildCloudflaredSSHArgs(c.opts, cmd)
	if err != nil {
		return Result{ExitCode: -1}, err
	}
	for _, bin := range []string{"ssh", "cloudflared"} {
		if _, lookErr := exec.LookPath(bin); lookErr != nil {
			return Result{ExitCode: -1}, &Error{
				Driver:   TypeCloudflaredSSH,
				Op:       "exec",
				Program:  bin,
				ExitCode: -1,
				Err:      errors.Join(ErrBinaryNotFound, lookErr),
			}
		}
	}
	return runSubprocess(ctx, TypeCloudflaredSSH, "exec", "ssh", args, nil, "")
}

// BuildSSHArgs builds deterministic non-interactive ssh CLI arguments with
// BatchMode=yes, ConnectTimeout, and a POSIX shell-quoted remote command.
func BuildSSHArgs(opts Options, cmd Command) []string {
	timeoutSec := connectTimeoutSeconds(opts.ConnectTimeout)
	dest := sshDestination(opts.User, opts.Target)
	remoteCmd := buildRemoteShellCommand(cmd)
	return []string{
		"-o", "BatchMode=yes",
		"-o", fmt.Sprintf("ConnectTimeout=%d", timeoutSec),
		dest,
		remoteCmd,
	}
}

// BuildCloudflaredSSHArgs validates cloudflared-ssh options and command fields
// and builds deterministic ssh CLI arguments with ProxyCommand.
func BuildCloudflaredSSHArgs(opts Options, cmd Command) ([]string, error) {
	if err := validateCloudflaredOptions(opts); err != nil {
		return nil, err
	}
	if err := validateCommand(TypeCloudflaredSSH, cmd); err != nil {
		return nil, err
	}
	timeoutSec := connectTimeoutSeconds(opts.ConnectTimeout)
	dest := sshDestination(opts.User, opts.Host)
	proxyCmd := "ProxyCommand=cloudflared access ssh --hostname " + opts.Host
	remoteCmd := buildRemoteShellCommand(cmd)
	return []string{
		"-o", "BatchMode=yes",
		"-o", fmt.Sprintf("ConnectTimeout=%d", timeoutSec),
		"-o", proxyCmd,
		dest,
		remoteCmd,
	}, nil
}

func validateSSHOptions(opts Options) error {
	if err := validateRemoteIdentifier(TypeSSH, "target", opts.Target, false); err != nil {
		return err
	}
	if opts.User != "" {
		if err := validateRemoteIdentifier(TypeSSH, "user", opts.User, true); err != nil {
			return err
		}
	}
	if opts.ConnectTimeout < 0 {
		return &Error{
			Driver: TypeSSH,
			Op:     "new",
			Err:    fmt.Errorf("%w: connect timeout must be >= 0", ErrInvalidOption),
		}
	}
	return nil
}

func validateCloudflaredOptions(opts Options) error {
	if err := validateRemoteIdentifier(TypeCloudflaredSSH, "host", opts.Host, true); err != nil {
		return err
	}
	if opts.User != "" {
		if err := validateRemoteIdentifier(TypeCloudflaredSSH, "user", opts.User, true); err != nil {
			return err
		}
	}
	if opts.ConnectTimeout < 0 {
		return &Error{
			Driver: TypeCloudflaredSSH,
			Op:     "new",
			Err:    fmt.Errorf("%w: connect timeout must be >= 0", ErrInvalidOption),
		}
	}
	return nil
}

func validateRemoteIdentifier(driver, field, value string, disallowAtAndShell bool) error {
	if strings.TrimSpace(value) == "" {
		return &Error{
			Driver: driver,
			Op:     "new",
			Err:    fmt.Errorf("%w: %s is required", ErrInvalidOption, field),
		}
	}
	if strings.HasPrefix(value, "-") {
		return &Error{
			Driver: driver,
			Op:     "new",
			Err:    fmt.Errorf("%w: %s %q must not start with '-'", ErrInvalidOption, field, value),
		}
	}
	for _, r := range value {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return &Error{
				Driver: driver,
				Op:     "new",
				Err:    fmt.Errorf("%w: %s %q must not contain whitespace or control characters", ErrInvalidOption, field, value),
			}
		}
		if disallowAtAndShell && strings.ContainsRune("@;&|$`'\"\\()<>*?[]{}~#!", r) {
			return &Error{
				Driver: driver,
				Op:     "new",
				Err:    fmt.Errorf("%w: %s %q contains disallowed character %q", ErrInvalidOption, field, value, r),
			}
		}
	}
	return nil
}

func connectTimeoutSeconds(d time.Duration) int {
	if d <= 0 {
		d = DefaultConnectTimeout
	}
	sec := int(math.Ceil(d.Seconds()))
	if sec < 1 {
		return 1
	}
	return sec
}

func sshDestination(user, target string) string {
	if user != "" && !strings.Contains(target, "@") {
		return user + "@" + target
	}
	return target
}

func buildRemoteShellCommand(cmd Command) string {
	var parts []string
	if cmd.WorkDir != "" {
		parts = append(parts, "cd "+shellQuote(cmd.WorkDir)+" &&")
	}
	if len(cmd.Env) > 0 {
		keys := make([]string, 0, len(cmd.Env))
		for k := range cmd.Env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts = append(parts, "env")
		for _, k := range keys {
			parts = append(parts, shellQuote(k+"="+cmd.Env[k]))
		}
	}
	if cmd.Program != "" {
		parts = append(parts, shellQuote(cmd.Program))
	}
	for _, arg := range cmd.Args {
		parts = append(parts, shellQuote(arg))
	}
	return strings.Join(parts, " ")
}

func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	if isShellSafeBare(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func isShellSafeBare(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		isLower := c >= 'a' && c <= 'z'
		isUpper := c >= 'A' && c <= 'Z'
		isDigit := c >= '0' && c <= '9'
		switch {
		case isLower || isUpper || isDigit:
		case c == '_' || c == '-' || c == '.' || c == '/' || c == ':':
		default:
			return false
		}
	}
	return true
}
