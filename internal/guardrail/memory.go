package guardrail

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/jpsoftwareassociates/anton/internal/transport"
)

const (
	bytesPerKiB = 1024
	bytesPerMiB = 1024 * 1024
	kibPerMiB   = 1024
)

// MemoryGuardrail verifies free RAM and swap headroom across Linux/WSL2 and macOS.
type MemoryGuardrail struct{}

// Name returns the guardrail identifier.
func (MemoryGuardrail) Name() string {
	return "memory"
}

// Evaluate checks whether free RAM and swap meet req.MinFreeRAMMiB and req.MinFreeSwapMiB.
func (g MemoryGuardrail) Evaluate(ctx context.Context, tx transport.Transport, req Requirement) (Evaluation, error) {
	if req.MinFreeRAMMiB < 0 || req.MinFreeSwapMiB < 0 {
		err := fmt.Errorf("guardrail %s: invalid negative memory/swap threshold (ram=%d, swap=%d)",
			g.Name(), req.MinFreeRAMMiB, req.MinFreeSwapMiB)
		return Evaluation{Name: g.Name(), Passed: false, Detail: err.Error()}, err
	}
	if req.MinFreeRAMMiB == 0 && req.MinFreeSwapMiB == 0 {
		return Evaluation{
			Name:    g.Name(),
			Passed:  true,
			Skipped: true,
			Detail:  "skipped (min_free_ram_mib and min_free_swap_mib are 0)",
		}, nil
	}

	osName, err := detectOS(ctx, tx, g.Name())
	if err != nil {
		return Evaluation{Name: g.Name(), Passed: false, Detail: err.Error()}, err
	}

	switch osName {
	case osLinux:
		return g.evaluateLinux(ctx, tx, req)
	case osDarwin:
		return g.evaluateDarwin(ctx, tx, req)
	default:
		err := fmt.Errorf("guardrail %s: unsupported OS %q", g.Name(), osName)
		return Evaluation{Name: g.Name(), Passed: false, Detail: err.Error()}, err
	}
}

func (g MemoryGuardrail) evaluateLinux(ctx context.Context, tx transport.Transport, req Requirement) (Evaluation, error) {
	out, err := execProbe(ctx, tx, g.Name(), transport.Command{
		Program: "cat",
		Args:    []string{"/proc/meminfo"},
	})
	if err != nil {
		return Evaluation{Name: g.Name(), Passed: false, Detail: err.Error()}, err
	}

	needRAM := req.MinFreeRAMMiB > 0
	needSwap := req.MinFreeSwapMiB > 0
	ramKiB, swapKiB, err := parseProcMeminfo(out, needRAM, needSwap)
	if err != nil {
		wrapped := fmt.Errorf("guardrail %s: %w", g.Name(), err)
		return Evaluation{Name: g.Name(), Passed: false, Detail: wrapped.Error()}, wrapped
	}

	passed := true
	var details []string

	if needRAM {
		ramMiB := ramKiB / kibPerMiB
		if ramKiB >= uint64(req.MinFreeRAMMiB)*kibPerMiB {
			details = append(details, fmt.Sprintf("RAM %d MiB free (>= %d MiB required)", ramMiB, req.MinFreeRAMMiB))
		} else {
			passed = false
			details = append(details, fmt.Sprintf("RAM %d MiB free (< %d MiB required)", ramMiB, req.MinFreeRAMMiB))
		}
	}

	if needSwap {
		swapMiB := swapKiB / kibPerMiB
		if swapKiB >= uint64(req.MinFreeSwapMiB)*kibPerMiB {
			details = append(details, fmt.Sprintf("swap %d MiB free (>= %d MiB required)", swapMiB, req.MinFreeSwapMiB))
		} else {
			passed = false
			details = append(details, fmt.Sprintf("swap %d MiB free (< %d MiB required)", swapMiB, req.MinFreeSwapMiB))
		}
	}

	return Evaluation{
		Name:   g.Name(),
		Passed: passed,
		Detail: strings.Join(details, "; "),
	}, nil
}

func (g MemoryGuardrail) evaluateDarwin(ctx context.Context, tx transport.Transport, req Requirement) (Evaluation, error) {
	passed := true
	var details []string

	if req.MinFreeRAMMiB > 0 {
		out, err := execProbe(ctx, tx, g.Name(), transport.Command{
			Program: "vm_stat",
		})
		if err != nil {
			return Evaluation{Name: g.Name(), Passed: false, Detail: err.Error()}, err
		}

		freeBytes, err := parseVMStatFreeBytes(out)
		if err != nil {
			wrapped := fmt.Errorf("guardrail %s: %w", g.Name(), err)
			return Evaluation{Name: g.Name(), Passed: false, Detail: wrapped.Error()}, wrapped
		}

		ramMiB := freeBytes / bytesPerMiB
		if freeBytes >= uint64(req.MinFreeRAMMiB)*bytesPerMiB {
			details = append(details, fmt.Sprintf("RAM %d MiB available (>= %d MiB required)", ramMiB, req.MinFreeRAMMiB))
		} else {
			passed = false
			details = append(details, fmt.Sprintf("RAM %d MiB available (< %d MiB required)", ramMiB, req.MinFreeRAMMiB))
		}
	}

	if req.MinFreeSwapMiB > 0 {
		out, err := execProbe(ctx, tx, g.Name(), transport.Command{
			Program: "sysctl",
			Args:    []string{"vm.swapusage"},
		})
		if err != nil {
			return Evaluation{Name: g.Name(), Passed: false, Detail: err.Error()}, err
		}

		freeSwapMiB, err := parseSysctlSwapFreeMiB(out)
		if err != nil {
			wrapped := fmt.Errorf("guardrail %s: %w", g.Name(), err)
			return Evaluation{Name: g.Name(), Passed: false, Detail: wrapped.Error()}, wrapped
		}

		if freeSwapMiB >= float64(req.MinFreeSwapMiB) {
			details = append(details, fmt.Sprintf("swap %.2f MiB free (>= %d MiB required)", freeSwapMiB, req.MinFreeSwapMiB))
		} else {
			passed = false
			details = append(details, fmt.Sprintf("swap %.2f MiB free (< %d MiB required)", freeSwapMiB, req.MinFreeSwapMiB))
		}
	}

	return Evaluation{
		Name:   g.Name(),
		Passed: passed,
		Detail: strings.Join(details, "; "),
	}, nil
}

func parseProcMeminfo(out string, needRAM, needSwap bool) (ramKiB uint64, swapKiB uint64, err error) {
	var (
		hasAvail bool
		availKiB uint64
		hasFree  bool
		freeKiB  uint64
		hasSwap  bool
	)

	for _, rawLine := range strings.Split(out, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		key, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		switch key {
		case "MemAvailable":
			v, parseErr := parseMeminfoKiB(rest, key)
			if parseErr != nil {
				return 0, 0, parseErr
			}
			availKiB = v
			hasAvail = true
		case "MemFree":
			v, parseErr := parseMeminfoKiB(rest, key)
			if parseErr != nil {
				return 0, 0, parseErr
			}
			freeKiB = v
			hasFree = true
		case "SwapFree":
			v, parseErr := parseMeminfoKiB(rest, key)
			if parseErr != nil {
				return 0, 0, parseErr
			}
			swapKiB = v
			hasSwap = true
		}
	}

	if needRAM {
		switch {
		case hasAvail:
			ramKiB = availKiB
		case hasFree:
			ramKiB = freeKiB
		default:
			return 0, 0, errors.New("unparseable /proc/meminfo: missing MemAvailable and MemFree")
		}
	}

	if needSwap && !hasSwap {
		return 0, 0, errors.New("unparseable /proc/meminfo: missing SwapFree")
	}

	return ramKiB, swapKiB, nil
}

func parseMeminfoKiB(rawVal, key string) (uint64, error) {
	fields := strings.Fields(rawVal)
	if len(fields) == 0 || len(fields) > 2 {
		return 0, fmt.Errorf("malformed /proc/meminfo entry for %s: %q", key, strings.TrimSpace(rawVal))
	}
	v, err := strconv.ParseUint(fields[0], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("malformed /proc/meminfo value for %s: %w", key, err)
	}
	if len(fields) == 2 && !strings.EqualFold(fields[1], "kB") {
		return 0, fmt.Errorf("unsupported /proc/meminfo unit %q for %s", fields[1], key)
	}
	return v, nil
}

func parseVMStatFreeBytes(out string) (uint64, error) {
	lines := strings.Split(out, "\n")
	var pageSize uint64
	var hasFree bool
	var freePages, inactivePages, speculativePages uint64

	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}

		if pageSize == 0 && strings.Contains(line, "page size of ") {
			ps, err := parseVMStatPageSize(line)
			if err != nil {
				return 0, err
			}
			pageSize = ps
			continue
		}

		key, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.Trim(strings.TrimSpace(key), `"`)
		switch key {
		case "Pages free":
			v, err := parseVMStatPages(rest, key)
			if err != nil {
				return 0, err
			}
			freePages = v
			hasFree = true
		case "Pages inactive":
			v, err := parseVMStatPages(rest, key)
			if err != nil {
				return 0, err
			}
			inactivePages = v
		case "Pages speculative":
			v, err := parseVMStatPages(rest, key)
			if err != nil {
				return 0, err
			}
			speculativePages = v
		}
	}

	if pageSize == 0 {
		return 0, errors.New("unparseable vm_stat output: missing page size header")
	}
	if !hasFree {
		return 0, errors.New("unparseable vm_stat output: missing Pages free")
	}

	totalPages := freePages + inactivePages + speculativePages
	if pageSize > 0 && totalPages > math.MaxUint64/pageSize {
		return math.MaxUint64, nil
	}
	return totalPages * pageSize, nil
}

func parseVMStatPageSize(line string) (uint64, error) {
	const marker = "page size of "
	idx := strings.Index(line, marker)
	if idx < 0 {
		return 0, fmt.Errorf("malformed vm_stat header %q", line)
	}
	rest := line[idx+len(marker):]
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return 0, fmt.Errorf("malformed vm_stat header %q", line)
	}
	ps, err := strconv.ParseUint(fields[0], 10, 64)
	if err != nil || ps == 0 {
		return 0, fmt.Errorf("invalid vm_stat page size in %q", line)
	}
	return ps, nil
}

func parseVMStatPages(rawVal, key string) (uint64, error) {
	trimmed := strings.TrimSuffix(strings.TrimSpace(rawVal), ".")
	if trimmed == "" {
		return 0, fmt.Errorf("empty vm_stat value for %s", key)
	}
	v, err := strconv.ParseUint(trimmed, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("malformed vm_stat value for %s: %w", key, err)
	}
	return v, nil
}

func parseSysctlSwapFreeMiB(out string) (float64, error) {
	trimmed := strings.TrimSpace(out)
	if trimmed == "" {
		return 0, errors.New("unparseable sysctl vm.swapusage output: empty")
	}

	// Expected format: "vm.swapusage: total = 16384.00M  used = 14855.56M  free = 1528.44M  (encrypted)"
	tokens := strings.Fields(trimmed)
	for i := 0; i < len(tokens); i++ {
		var rawFree string
		switch {
		case tokens[i] == "free" && i+2 < len(tokens) && tokens[i+1] == "=":
			rawFree = tokens[i+2]
		case strings.HasPrefix(tokens[i], "free="):
			rawFree = strings.TrimPrefix(tokens[i], "free=")
		default:
			continue
		}

		return parseSizeMiB(rawFree)
	}

	return 0, fmt.Errorf("unparseable sysctl vm.swapusage output: missing free field in %q", trimmed)
}

func parseSizeMiB(raw string) (float64, error) {
	if raw == "" {
		return 0, errors.New("empty swap size")
	}
	last := raw[len(raw)-1]
	var mult float64
	var numStr string
	switch last {
	case 'B', 'b':
		mult = 1.0 / bytesPerMiB
		numStr = raw[:len(raw)-1]
	case 'K', 'k':
		mult = 1.0 / kibPerMiB
		numStr = raw[:len(raw)-1]
	case 'M', 'm':
		mult = 1.0
		numStr = raw[:len(raw)-1]
	case 'G', 'g':
		mult = 1024.0
		numStr = raw[:len(raw)-1]
	case 'T', 't':
		mult = 1024.0 * 1024.0
		numStr = raw[:len(raw)-1]
	default:
		return 0, fmt.Errorf("missing or unknown swap unit in %q", raw)
	}

	val, err := strconv.ParseFloat(numStr, 64)
	if err != nil || math.IsNaN(val) || math.IsInf(val, 0) || val < 0 {
		return 0, fmt.Errorf("invalid swap size %q", raw)
	}
	return val * mult, nil
}
