package supervisor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/jpsoftwareassociates/anton/internal/transport"
)

const defaultExecStateDir = "~/.local/state/anton"

type execSupervisor struct {
	stateDir string
}

// NewExec constructs a Supervisor that runs backgrounded commands with PID files
// under `~/.local/state/anton/<unit-or-hash>.pid`, optional DrainLatch files,
// and live `kill -0` PID probing on every Status call.
func NewExec() Supervisor {
	return &execSupervisor{stateDir: defaultExecStateDir}
}

func (e *execSupervisor) Type() string {
	return TypeExec
}

func (e *execSupervisor) Start(ctx context.Context, tx transport.Transport, spec Spec) error {
	if err := validateTransport(TypeExec, tx); err != nil {
		return err
	}
	if len(spec.Command) == 0 || strings.TrimSpace(spec.Command[0]) == "" {
		return fmt.Errorf("%s start: %w: command is required", TypeExec, ErrInvalidSpec)
	}
	pidPaths, err := ResolveExecPIDPaths(e.stateDir, spec)
	if err != nil {
		return fmt.Errorf("%s start: %w", TypeExec, err)
	}
	if err := clearDrainLatch(ctx, tx, TypeExec, spec.DrainLatch); err != nil {
		return err
	}
	for _, pidPath := range pidPaths {
		cmd := BuildExecStartCommand(pidPath, spec.Command)
		res, err := tx.Exec(ctx, cmd)
		if err != nil {
			return fmt.Errorf("%s start: %w", TypeExec, err)
		}
		if res.ExitCode != 0 {
			return commandError(TypeExec, "start", res)
		}
	}
	return nil
}

func (e *execSupervisor) Drain(ctx context.Context, tx transport.Transport, spec Spec) error {
	if err := validateTransport(TypeExec, tx); err != nil {
		return err
	}
	if _, err := ResolveExecPIDPaths(e.stateDir, spec); err != nil {
		return fmt.Errorf("%s drain: %w", TypeExec, err)
	}
	return createDrainLatch(ctx, tx, TypeExec, spec.DrainLatch)
}

func (e *execSupervisor) Stop(ctx context.Context, tx transport.Transport, spec Spec) error {
	if err := validateTransport(TypeExec, tx); err != nil {
		return err
	}
	pidPaths, err := ResolveExecPIDPaths(e.stateDir, spec)
	if err != nil {
		return fmt.Errorf("%s stop: %w", TypeExec, err)
	}
	for _, pidPath := range pidPaths {
		cmd := BuildExecStopCommand(pidPath)
		res, err := tx.Exec(ctx, cmd)
		if err != nil {
			return fmt.Errorf("%s stop: %w", TypeExec, err)
		}
		if res.ExitCode != 0 {
			return commandError(TypeExec, "stop", res)
		}
	}
	return nil
}

func (e *execSupervisor) Status(ctx context.Context, tx transport.Transport, spec Spec) (Status, error) {
	if err := validateTransport(TypeExec, tx); err != nil {
		return Status{State: StateUnknown}, err
	}
	pidPaths, err := ResolveExecPIDPaths(e.stateDir, spec)
	if err != nil {
		return Status{State: StateUnknown}, fmt.Errorf("%s status: %w", TypeExec, err)
	}

	cmd := BuildExecStatusCommand(pidPaths)
	res, err := tx.Exec(ctx, cmd)
	if err != nil {
		return Status{State: StateUnknown}, fmt.Errorf("%s status: %w", TypeExec, err)
	}
	if res.ExitCode != 0 {
		return Status{
			State:  StateUnknown,
			Detail: strings.TrimSpace(res.Stderr),
		}, commandError(TypeExec, "status", res)
	}

	activeSlots, slotDetails, parseErr := parseExecStatusOutput(res.Stdout, len(pidPaths))
	if parseErr != nil {
		return Status{
			State:  StateUnknown,
			Detail: strings.TrimSpace(res.Stdout),
		}, fmt.Errorf("%s status: %w", TypeExec, parseErr)
	}

	latchPresent, latchErr := hasDrainLatch(ctx, tx, TypeExec, spec.DrainLatch)
	if latchErr != nil {
		return Status{
			State:       StateUnknown,
			ActiveSlots: activeSlots,
			Detail:      strings.Join(slotDetails, ","),
		}, latchErr
	}

	detail := strings.Join(slotDetails, ",")
	if activeSlots == 0 {
		if latchPresent {
			detail += " (drain latch present)"
		}
		return Status{
			State:       StateStopped,
			ActiveSlots: 0,
			Draining:    false,
			Detail:      detail,
		}, nil
	}

	if latchPresent {
		return Status{
			State:       StateDraining,
			ActiveSlots: activeSlots,
			Draining:    true,
			Detail:      detail,
		}, nil
	}

	return Status{
		State:       StateRunning,
		ActiveSlots: activeSlots,
		Draining:    false,
		Detail:      detail,
	}, nil
}

// ResolveExecPIDPaths returns the deterministic PID file path(s) for Spec
// under stateDir (defaulting to ~/.local/state/anton).
func ResolveExecPIDPaths(stateDir string, spec Spec) ([]string, error) {
	if spec.Slots < 0 {
		return nil, fmt.Errorf("%w: slots %d must be >= 0", ErrInvalidSpec, spec.Slots)
	}
	if strings.TrimSpace(stateDir) == "" {
		stateDir = defaultExecStateDir
	}

	base, err := execBaseName(spec)
	if err != nil {
		return nil, err
	}

	slots := spec.Slots
	if slots <= 1 {
		return []string{stateDir + "/" + base + ".pid"}, nil
	}

	paths := make([]string, 0, slots)
	for i := 1; i <= slots; i++ {
		paths = append(paths, fmt.Sprintf("%s/%s-%d.pid", stateDir, base, i))
	}
	return paths, nil
}

func execBaseName(spec Spec) (string, error) {
	if u := strings.TrimSpace(spec.Unit); u != "" {
		return sanitizeUnitName(u), nil
	}
	if len(spec.Command) > 0 && strings.TrimSpace(spec.Command[0]) != "" {
		sum := sha256.Sum256([]byte(strings.Join(spec.Command, "\x00")))
		return "exec-" + hex.EncodeToString(sum[:6]), nil
	}
	return "", fmt.Errorf("%w: unit or command is required", ErrInvalidSpec)
}

func sanitizeUnitName(unit string) string {
	var b strings.Builder
	b.Grow(len(unit))
	modified := false
	for i := 0; i < len(unit); i++ {
		c := unit[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-' {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
			modified = true
		}
	}
	name := b.String()
	if modified || name == "" || name == "." || name == ".." {
		sum := sha256.Sum256([]byte(unit))
		if name == "" || name == "." || name == ".." {
			name = "unit"
		}
		return name + "-" + hex.EncodeToString(sum[:4])
	}
	return name
}

// BuildExecStartCommand builds the POSIX shell command that validates the
// executable, clears any stale PID file, starts the command detached from
// stdio/SIGHUP, and atomically records its PID.
func BuildExecStartCommand(pidPath string, command []string) transport.Command {
	pidExpr := shellPathExpr(pidPath)
	quotedCmd := make([]string, 0, len(command))
	for _, arg := range command {
		quotedCmd = append(quotedCmd, shellQuote(arg))
	}
	cmdStr := strings.Join(quotedCmd, " ")
	progExpr := shellQuote(command[0])

	script := `command -v ` + progExpr + ` >/dev/null 2>&1 || { echo "command not found: "` + progExpr + ` >&2; exit 127; }
mkdir -p "$(dirname ` + pidExpr + `)"
if [ -f ` + pidExpr + ` ]; then
  old_pid=$(cat ` + pidExpr + ` 2>/dev/null || true)
  case "$old_pid" in
    ''|*[!0-9]*) rm -f ` + pidExpr + ` ;;
    *)
      if kill -0 "$old_pid" 2>/dev/null; then
        exit 0
      fi
      rm -f ` + pidExpr + `
      ;;
  esac
fi
(trap '' HUP; exec ` + cmdStr + `) </dev/null >/dev/null 2>&1 &
pid=$!
printf '%s\n' "$pid" > ` + pidExpr + `.tmp && mv ` + pidExpr + `.tmp ` + pidExpr

	return transport.Command{
		Program: "sh",
		Args:    []string{"-c", script},
	}
}

// BuildExecStopCommand builds the POSIX shell command that gracefully terminates
// a tracked PID (SIGTERM then SIGKILL fallback) and removes the PID file.
func BuildExecStopCommand(pidPath string) transport.Command {
	pidExpr := shellPathExpr(pidPath)
	script := `if [ -f ` + pidExpr + ` ]; then
  pid=$(cat ` + pidExpr + ` 2>/dev/null || true)
  case "$pid" in
    ''|*[!0-9]*) ;;
    *)
      if kill -0 "$pid" 2>/dev/null; then
        kill -TERM "$pid" 2>/dev/null || true
        i=0
        while [ "$i" -lt 20 ] && kill -0 "$pid" 2>/dev/null; do
          sleep 0.1 2>/dev/null || sleep 1
          i=$((i + 1))
        done
        if kill -0 "$pid" 2>/dev/null; then
          kill -KILL "$pid" 2>/dev/null || true
        fi
      fi
      ;;
  esac
  rm -f ` + pidExpr + `
fi`

	return transport.Command{
		Program: "sh",
		Args:    []string{"-c", script},
	}
}

// BuildExecStatusCommand builds the POSIX shell command that probes live PID
// liveness via `kill -0` and cleans up any stale PID files left after
// suspend/hibernation.
func BuildExecStatusCommand(pidPaths []string) transport.Command {
	var sb strings.Builder
	for i, p := range pidPaths {
		if i > 0 {
			sb.WriteByte('\n')
		}
		pidExpr := shellPathExpr(p)
		sb.WriteString(`if [ -f ` + pidExpr + ` ]; then
  pid=$(cat ` + pidExpr + ` 2>/dev/null || true)
  case "$pid" in
    ''|*[!0-9]*)
      rm -f ` + pidExpr + `
      echo "stale"
      ;;
    *)
      if kill -0 "$pid" 2>/dev/null; then
        echo "running:$pid"
      else
        rm -f ` + pidExpr + `
        echo "stale:$pid"
      fi
      ;;
  esac
else
  echo "stopped"
fi`)
	}
	return transport.Command{
		Program: "sh",
		Args:    []string{"-c", sb.String()},
	}
}

func parseExecStatusOutput(stdout string, expectedSlots int) (int, []string, error) {
	trimmed := strings.TrimSpace(stdout)
	if trimmed == "" {
		return 0, nil, fmt.Errorf("%w: empty exec status probe output", ErrCommandFailed)
	}
	lines := strings.Split(trimmed, "\n")
	details := make([]string, 0, len(lines))
	active := 0
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		switch {
		case strings.HasPrefix(line, "running:"):
			active++
			details = append(details, line)
		case line == "stopped" || line == "stale" || strings.HasPrefix(line, "stale:"):
			details = append(details, line)
		default:
			return 0, nil, fmt.Errorf("%w: unexpected exec probe line %q", ErrCommandFailed, line)
		}
	}
	if len(details) != expectedSlots {
		return 0, nil, fmt.Errorf("%w: expected %d slot probe lines, got %d", ErrCommandFailed, expectedSlots, len(details))
	}
	return active, details, nil
}
