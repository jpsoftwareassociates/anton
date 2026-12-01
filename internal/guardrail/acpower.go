package guardrail

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jpsoftwareassociates/anton/internal/transport"
)

// ACPowerGuardrail verifies that a host is drawing from external AC power.
type ACPowerGuardrail struct{}

// Name returns the guardrail identifier.
func (ACPowerGuardrail) Name() string {
	return "ac-power"
}

// Evaluate checks whether the target host is on AC power when req.RequiresACPower is true.
func (g ACPowerGuardrail) Evaluate(ctx context.Context, tx transport.Transport, req Requirement) (Evaluation, error) {
	if !req.RequiresACPower {
		return Evaluation{
			Name:    g.Name(),
			Passed:  true,
			Skipped: true,
			Detail:  "skipped (requires_ac_power is false)",
		}, nil
	}

	osName, err := detectOS(ctx, tx, g.Name())
	if err != nil {
		return Evaluation{Name: g.Name(), Passed: false, Detail: err.Error()}, err
	}

	switch osName {
	case osLinux:
		out, err := execProbe(ctx, tx, g.Name(), transport.Command{
			Program: "sh",
			Args: []string{
				"-c",
				`for f in /sys/class/power_supply/*/online; do [ -r "$f" ] && printf "%s=%s\n" "$f" "$(cat "$f")"; done`,
			},
		})
		if err != nil {
			return Evaluation{Name: g.Name(), Passed: false, Detail: err.Error()}, err
		}

		onAC, detail, parseErr := parseLinuxACPower(out)
		if parseErr != nil {
			wrapped := fmt.Errorf("guardrail %s: %w", g.Name(), parseErr)
			return Evaluation{Name: g.Name(), Passed: false, Detail: wrapped.Error()}, wrapped
		}
		return Evaluation{
			Name:   g.Name(),
			Passed: onAC,
			Detail: detail,
		}, nil

	case osDarwin:
		out, err := execProbe(ctx, tx, g.Name(), transport.Command{
			Program: "pmset",
			Args:    []string{"-g", "batt"},
		})
		if err != nil {
			return Evaluation{Name: g.Name(), Passed: false, Detail: err.Error()}, err
		}

		onAC, detail, parseErr := parseMacOSACPower(out)
		if parseErr != nil {
			wrapped := fmt.Errorf("guardrail %s: %w", g.Name(), parseErr)
			return Evaluation{Name: g.Name(), Passed: false, Detail: wrapped.Error()}, wrapped
		}
		return Evaluation{
			Name:   g.Name(),
			Passed: onAC,
			Detail: detail,
		}, nil

	default:
		err := fmt.Errorf("guardrail %s: unsupported OS %q", g.Name(), osName)
		return Evaluation{Name: g.Name(), Passed: false, Detail: err.Error()}, err
	}
}

func parseLinuxACPower(out string) (bool, string, error) {
	var total int
	var onlineSources []string

	for _, rawLine := range strings.Split(out, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}

		source := line
		val := line
		if left, right, ok := strings.Cut(line, "="); ok {
			source = strings.TrimSpace(left)
			val = strings.TrimSpace(right)
		}

		switch val {
		case "1":
			total++
			onlineSources = append(onlineSources, source)
		case "0":
			total++
		default:
			return false, "", fmt.Errorf("unparseable /sys/class/power_supply/*/online line %q", line)
		}
	}

	if total == 0 {
		return false, "", errors.New("no readable /sys/class/power_supply/*/online sensors found")
	}
	if len(onlineSources) > 0 {
		return true, fmt.Sprintf("AC power online (%s)", strings.Join(onlineSources, ", ")), nil
	}
	return false, "on battery power (all /sys/class/power_supply/*/online sensors report 0)", nil
}

func parseMacOSACPower(out string) (bool, string, error) {
	const prefix = "Now drawing from '"
	for _, rawLine := range strings.Split(out, "\n") {
		line := strings.TrimSpace(rawLine)
		idx := strings.Index(line, prefix)
		if idx < 0 {
			continue
		}
		rest := line[idx+len(prefix):]
		endIdx := strings.IndexByte(rest, '\'')
		if endIdx < 0 {
			return false, "", fmt.Errorf("malformed pmset -g batt line %q", line)
		}
		source := rest[:endIdx]
		switch source {
		case "AC Power":
			return true, "drawing from 'AC Power'", nil
		case "Battery Power", "UPS Power":
			return false, fmt.Sprintf("drawing from %q (AC power required)", source), nil
		default:
			return false, "", fmt.Errorf("unknown power source %q in pmset -g batt output", source)
		}
	}

	return false, "", errors.New("unparseable pmset -g batt output: missing power source header")
}
