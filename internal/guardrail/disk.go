package guardrail

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/jpsoftwareassociates/anton/internal/transport"
)

const kibPerGiB = 1024 * 1024

// DiskGuardrail verifies free root filesystem headroom using `df -Pk /`.
type DiskGuardrail struct{}

// Name returns the guardrail identifier.
func (DiskGuardrail) Name() string {
	return "disk"
}

// Evaluate checks whether free disk space on `/` meets req.MinFreeDiskGiB.
func (g DiskGuardrail) Evaluate(ctx context.Context, tx transport.Transport, req Requirement) (Evaluation, error) {
	if req.MinFreeDiskGiB < 0 {
		err := fmt.Errorf("guardrail %s: invalid negative min_free_disk_gib %d", g.Name(), req.MinFreeDiskGiB)
		return Evaluation{Name: g.Name(), Passed: false, Detail: err.Error()}, err
	}
	if req.MinFreeDiskGiB == 0 {
		return Evaluation{
			Name:    g.Name(),
			Passed:  true,
			Skipped: true,
			Detail:  "skipped (min_free_disk_gib is 0)",
		}, nil
	}

	out, err := execProbe(ctx, tx, g.Name(), transport.Command{
		Program: "df",
		Args:    []string{"-Pk", "/"},
	})
	if err != nil {
		return Evaluation{Name: g.Name(), Passed: false, Detail: err.Error()}, err
	}

	availKiB, err := parseDFFreeKiB(out)
	if err != nil {
		wrapped := fmt.Errorf("guardrail %s: %w", g.Name(), err)
		return Evaluation{Name: g.Name(), Passed: false, Detail: wrapped.Error()}, wrapped
	}

	requiredKiB := uint64(req.MinFreeDiskGiB) * kibPerGiB
	freeGiB := float64(availKiB) / float64(kibPerGiB)
	if availKiB >= requiredKiB {
		return Evaluation{
			Name:   g.Name(),
			Passed: true,
			Detail: fmt.Sprintf("%.2f GiB free on / (>= %d GiB required)", freeGiB, req.MinFreeDiskGiB),
		}, nil
	}

	return Evaluation{
		Name:   g.Name(),
		Passed: false,
		Detail: fmt.Sprintf("%.2f GiB free on / (< %d GiB required)", freeGiB, req.MinFreeDiskGiB),
	}, nil
}

func parseDFFreeKiB(out string) (uint64, error) {
	rawLines := strings.Split(out, "\n")
	lines := make([]string, 0, len(rawLines))
	for _, line := range rawLines {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			lines = append(lines, trimmed)
		}
	}
	if len(lines) != 2 {
		return 0, fmt.Errorf("unexpected df -Pk / output: expected 2 non-empty lines, got %d", len(lines))
	}

	fields := strings.Fields(lines[1])
	if len(fields) < 6 {
		return 0, fmt.Errorf("malformed df -Pk / data line %q", lines[1])
	}

	mount := fields[len(fields)-1]
	if !strings.HasPrefix(mount, "/") {
		return 0, fmt.Errorf("unexpected df -Pk / mount point %q", mount)
	}

	capField := fields[len(fields)-2]
	if !strings.HasSuffix(capField, "%") {
		return 0, fmt.Errorf("malformed df -Pk / capacity %q", capField)
	}
	if _, err := strconv.ParseUint(strings.TrimSuffix(capField, "%"), 10, 64); err != nil {
		return 0, fmt.Errorf("malformed df -Pk / capacity %q: %w", capField, err)
	}

	if _, err := strconv.ParseUint(fields[len(fields)-5], 10, 64); err != nil {
		return 0, fmt.Errorf("malformed df -Pk / total blocks %q: %w", fields[len(fields)-5], err)
	}
	if _, err := strconv.ParseUint(fields[len(fields)-4], 10, 64); err != nil {
		return 0, fmt.Errorf("malformed df -Pk / used blocks %q: %w", fields[len(fields)-4], err)
	}

	availKiB, err := strconv.ParseUint(fields[len(fields)-3], 10, 64)
	if err != nil {
		return 0, errors.New("malformed df -Pk / available blocks")
	}
	return availKiB, nil
}
