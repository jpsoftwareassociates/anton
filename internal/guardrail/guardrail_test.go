package guardrail

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/jpsoftwareassociates/anton/internal/transport"
)

type fakeTransport struct {
	driver  string
	handler func(ctx context.Context, cmd transport.Command) (transport.Result, error)
	calls   []transport.Command
}

func (f *fakeTransport) Type() string {
	if f.driver != "" {
		return f.driver
	}
	return "fake"
}

func (f *fakeTransport) Probe(context.Context) error {
	return nil
}

func (f *fakeTransport) Exec(ctx context.Context, cmd transport.Command) (transport.Result, error) {
	f.calls = append(f.calls, cmd)
	if f.handler == nil {
		return transport.Result{ExitCode: 1, Stderr: "unexpected exec"}, nil
	}
	return f.handler(ctx, cmd)
}

func commandKey(cmd transport.Command) string {
	if len(cmd.Args) == 0 {
		return cmd.Program
	}
	return cmd.Program + " " + strings.Join(cmd.Args, " ")
}

const (
	linuxDFFixture = `Filesystem     1024-blocks      Used Available Capacity Mounted on
/dev/sda1        102685624  45123456  52345678      47% /
`
	darwinDFFixture = `Filesystem     1024-blocks      Used Available Capacity  Mounted on
/dev/disk3s1s1   239362496  19968064  24244240    46%    /
`
	linuxMeminfoFixture = `MemTotal:       32645888 kB
MemFree:         4123456 kB
MemAvailable:   18456789 kB
Buffers:          512000 kB
Cached:         12345678 kB
SwapTotal:       8388608 kB
SwapFree:        4194304 kB
`
	darwinVMStat16KFixture = `Mach Virtual Memory Statistics: (page size of 16384 bytes)
Pages free:                              276477.
Pages active:                            167725.
Pages inactive:                          181608.
Pages speculative:                        20663.
Pages wired down:                        224658.
`
	darwinVMStat4KFixture = `Mach Virtual Memory Statistics: (page size of 4096 bytes)
Pages free:                              100000.
Pages active:                            200000.
Pages inactive:                           50000.
Pages speculative:                        10000.
`
	darwinSwapFixture = `vm.swapusage: total = 16384.00M  used = 14855.56M  free = 1528.44M  (encrypted)
`
	darwinPMSetACFixture = `Now drawing from 'AC Power'
 -InternalBattery-0 (id=21037155)	100%; charged; 0:00 remaining present: true
`
	darwinPMSetBatteryFixture = `Now drawing from 'Battery Power'
 -InternalBattery-0 (id=21037155)	85%; discharging; 4:12 remaining present: true
`
)

func TestDefaultGuardrails(t *testing.T) {
	gs := DefaultGuardrails()
	if len(gs) != 3 {
		t.Fatalf("len(DefaultGuardrails()) = %d, want 3", len(gs))
	}
	wantNames := []string{"disk", "memory", "ac-power"}
	for i, want := range wantNames {
		if gs[i].Name() != want {
			t.Fatalf("DefaultGuardrails()[%d].Name() = %q, want %q", i, gs[i].Name(), want)
		}
	}
}

func TestEvaluateAllSkipsZeroThresholdsWithoutExec(t *testing.T) {
	tx := &fakeTransport{
		handler: func(context.Context, transport.Command) (transport.Result, error) {
			t.Fatalf("unexpected transport.Exec call when all thresholds are zero/false")
			return transport.Result{}, nil
		},
	}

	evals, err := EvaluateAll(context.Background(), tx, Requirement{}, DefaultGuardrails())
	if err != nil {
		t.Fatalf("EvaluateAll() unexpected error: %v", err)
	}
	if len(tx.calls) != 0 {
		t.Fatalf("expected 0 exec calls, got %d", len(tx.calls))
	}
	if len(evals) != 3 {
		t.Fatalf("len(evals) = %d, want 3", len(evals))
	}
	for _, ev := range evals {
		if !ev.Skipped || !ev.Passed {
			t.Fatalf("expected skipped+passed evaluation for %q, got %+v", ev.Name, ev)
		}
	}
}

func TestDiskGuardrail(t *testing.T) {
	t.Run("linux df passes and fails around exact threshold", func(t *testing.T) {
		tx := &fakeTransport{
			handler: func(_ context.Context, cmd transport.Command) (transport.Result, error) {
				if commandKey(cmd) != "df -Pk /" {
					t.Fatalf("unexpected command: %s", commandKey(cmd))
				}
				return transport.Result{Stdout: linuxDFFixture}, nil
			},
		}

		// 52345678 KiB ~= 49.92 GiB
		ev, err := (DiskGuardrail{}).Evaluate(context.Background(), tx, Requirement{MinFreeDiskGiB: 49})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !ev.Passed || ev.Skipped {
			t.Fatalf("expected Passed=true, Skipped=false; got %+v", ev)
		}

		ev, err = (DiskGuardrail{}).Evaluate(context.Background(), tx, Requirement{MinFreeDiskGiB: 50})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if ev.Passed || ev.Skipped {
			t.Fatalf("expected Passed=false, Skipped=false; got %+v", ev)
		}
	})

	t.Run("macos df fixture and spaced filesystem name", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			stdout string
			reqGiB int
			wantOK bool
		}{
			{
				name:   "macos apfs passes",
				stdout: darwinDFFixture, // 24244240 KiB ~= 23.12 GiB
				reqGiB: 20,
				wantOK: true,
			},
			{
				name:   "macos apfs exact boundary fail",
				stdout: darwinDFFixture,
				reqGiB: 24,
				wantOK: false,
			},
			{
				name: "filesystem name containing spaces",
				stdout: "Filesystem 1024-blocks Used Available Capacity Mounted on\n" +
					"map auto_home 10485760 2097152 8388608 20% /\n",
				reqGiB: 8,
				wantOK: true,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				tx := &fakeTransport{
					handler: func(context.Context, transport.Command) (transport.Result, error) {
						return transport.Result{Stdout: tc.stdout}, nil
					},
				}
				ev, err := (DiskGuardrail{}).Evaluate(context.Background(), tx, Requirement{MinFreeDiskGiB: tc.reqGiB})
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if ev.Passed != tc.wantOK {
					t.Fatalf("Passed = %v, want %v (detail=%q)", ev.Passed, tc.wantOK, ev.Detail)
				}
			})
		}
	})

	t.Run("failure modes fail closed", func(t *testing.T) {
		cases := []struct {
			name   string
			req    Requirement
			res    transport.Result
			runErr error
		}{
			{
				name: "negative threshold",
				req:  Requirement{MinFreeDiskGiB: -1},
			},
			{
				name:   "transport error",
				req:    Requirement{MinFreeDiskGiB: 10},
				runErr: errors.New("ssh connection refused"),
			},
			{
				name: "non-zero exit",
				req:  Requirement{MinFreeDiskGiB: 10},
				res:  transport.Result{ExitCode: 1, Stderr: "df: /: Permission denied"},
			},
			{
				name: "empty output",
				req:  Requirement{MinFreeDiskGiB: 10},
				res:  transport.Result{Stdout: ""},
			},
			{
				name: "header only",
				req:  Requirement{MinFreeDiskGiB: 10},
				res:  transport.Result{Stdout: "Filesystem 1024-blocks Used Available Capacity Mounted on\n"},
			},
			{
				name: "too few columns",
				req:  Requirement{MinFreeDiskGiB: 10},
				res:  transport.Result{Stdout: "Header\n/dev/sda1 100 50 /\n"},
			},
			{
				name: "non-numeric available",
				req:  Requirement{MinFreeDiskGiB: 10},
				res:  transport.Result{Stdout: "Header\n/dev/sda1 100 50 NaN 50% /\n"},
			},
			{
				name: "missing percent on capacity",
				req:  Requirement{MinFreeDiskGiB: 10},
				res:  transport.Result{Stdout: "Header\n/dev/sda1 100 50 50 50 /\n"},
			},
			{
				name: "non-root mount",
				req:  Requirement{MinFreeDiskGiB: 10},
				res:  transport.Result{Stdout: "Header\n/dev/sda1 100 50 50 50% relative\n"},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				tx := &fakeTransport{
					handler: func(context.Context, transport.Command) (transport.Result, error) {
						return tc.res, tc.runErr
					},
				}
				ev, err := (DiskGuardrail{}).Evaluate(context.Background(), tx, tc.req)
				if err == nil {
					t.Fatalf("expected error, got nil (eval=%+v)", ev)
				}
				if ev.Passed {
					t.Fatalf("expected Passed=false on error, got %+v", ev)
				}
			})
		}
	})
}

func TestMemoryGuardrail(t *testing.T) {
	t.Run("linux proc meminfo scenarios", func(t *testing.T) {
		cases := []struct {
			name    string
			meminfo string
			req     Requirement
			wantOK  bool
		}{
			{
				name:    "ram and swap pass",
				meminfo: linuxMeminfoFixture, // 18024 MiB RAM, 4096 MiB swap
				req:     Requirement{MinFreeRAMMiB: 16384, MinFreeSwapMiB: 4096},
				wantOK:  true,
			},
			{
				name:    "ram below threshold",
				meminfo: linuxMeminfoFixture,
				req:     Requirement{MinFreeRAMMiB: 20000, MinFreeSwapMiB: 512},
				wantOK:  false,
			},
			{
				name:    "swap below threshold",
				meminfo: linuxMeminfoFixture,
				req:     Requirement{MinFreeRAMMiB: 2048, MinFreeSwapMiB: 5000},
				wantOK:  false,
			},
			{
				name:    "fallback to MemFree when MemAvailable absent",
				meminfo: "MemTotal: 8192000 kB\nMemFree: 2097152 kB\n",
				req:     Requirement{MinFreeRAMMiB: 2048},
				wantOK:  true,
			},
			{
				name:    "ram only ignores missing SwapFree",
				meminfo: "MemAvailable: 2097152 kB\n",
				req:     Requirement{MinFreeRAMMiB: 1024},
				wantOK:  true,
			},
			{
				name:    "swap only ignores missing MemAvailable",
				meminfo: "SwapFree: 1048576 kB\n",
				req:     Requirement{MinFreeSwapMiB: 1024},
				wantOK:  true,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				tx := &fakeTransport{
					handler: func(_ context.Context, cmd transport.Command) (transport.Result, error) {
						switch commandKey(cmd) {
						case "uname -s":
							return transport.Result{Stdout: "Linux\n"}, nil
						case "cat /proc/meminfo":
							return transport.Result{Stdout: tc.meminfo}, nil
						default:
							return transport.Result{ExitCode: 1, Stderr: "unexpected command"}, nil
						}
					},
				}
				ev, err := (MemoryGuardrail{}).Evaluate(context.Background(), tx, tc.req)
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if ev.Passed != tc.wantOK {
					t.Fatalf("Passed = %v, want %v (detail=%q)", ev.Passed, tc.wantOK, ev.Detail)
				}
			})
		}
	})

	t.Run("macos vm_stat and sysctl swapusage scenarios", func(t *testing.T) {
		cases := []struct {
			name        string
			vmStat      string
			swap        string
			req         Requirement
			wantOK      bool
			wantVMStat  bool
			wantSwapCmd bool
		}{
			{
				// (276477 + 181608 + 20663) * 16384 / 1048576 = 7480.4375 MiB
				name:        "apple silicon 16k pages and swap pass",
				vmStat:      darwinVMStat16KFixture,
				swap:        darwinSwapFixture, // 1528.44 MiB
				req:         Requirement{MinFreeRAMMiB: 7000, MinFreeSwapMiB: 1528},
				wantOK:      true,
				wantVMStat:  true,
				wantSwapCmd: true,
			},
			{
				// (100000 + 50000 + 10000) * 4096 / 1048576 = 625 MiB
				name:        "intel 4k pages pass",
				vmStat:      darwinVMStat4KFixture,
				swap:        "vm.swapusage: total = 2.00G  used = 512.00M  free = 1.50G\n",
				req:         Requirement{MinFreeRAMMiB: 625, MinFreeSwapMiB: 1536},
				wantOK:      true,
				wantVMStat:  true,
				wantSwapCmd: true,
			},
			{
				name:        "ram below threshold",
				vmStat:      darwinVMStat16KFixture,
				swap:        darwinSwapFixture,
				req:         Requirement{MinFreeRAMMiB: 8192, MinFreeSwapMiB: 512},
				wantOK:      false,
				wantVMStat:  true,
				wantSwapCmd: true,
			},
			{
				name:        "swap below threshold",
				vmStat:      darwinVMStat16KFixture,
				swap:        darwinSwapFixture,
				req:         Requirement{MinFreeRAMMiB: 1024, MinFreeSwapMiB: 1529},
				wantOK:      false,
				wantVMStat:  true,
				wantSwapCmd: true,
			},
			{
				name:        "ram only skips sysctl swapusage",
				vmStat:      darwinVMStat16KFixture,
				req:         Requirement{MinFreeRAMMiB: 2048},
				wantOK:      true,
				wantVMStat:  true,
				wantSwapCmd: false,
			},
			{
				name:        "swap only skips vm_stat",
				swap:        "vm.swapusage: total = 1024.00M  used = 0.00M  free=524288K\n",
				req:         Requirement{MinFreeSwapMiB: 512},
				wantOK:      true,
				wantVMStat:  false,
				wantSwapCmd: true,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var sawVMStat, sawSwap bool
				tx := &fakeTransport{
					handler: func(_ context.Context, cmd transport.Command) (transport.Result, error) {
						switch commandKey(cmd) {
						case "uname -s":
							return transport.Result{Stdout: "Darwin\n"}, nil
						case "vm_stat":
							sawVMStat = true
							return transport.Result{Stdout: tc.vmStat}, nil
						case "sysctl vm.swapusage":
							sawSwap = true
							return transport.Result{Stdout: tc.swap}, nil
						default:
							return transport.Result{ExitCode: 1, Stderr: "unexpected command"}, nil
						}
					},
				}

				ev, err := (MemoryGuardrail{}).Evaluate(context.Background(), tx, tc.req)
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if ev.Passed != tc.wantOK {
					t.Fatalf("Passed = %v, want %v (detail=%q)", ev.Passed, tc.wantOK, ev.Detail)
				}
				if sawVMStat != tc.wantVMStat {
					t.Fatalf("sawVMStat = %v, want %v", sawVMStat, tc.wantVMStat)
				}
				if sawSwap != tc.wantSwapCmd {
					t.Fatalf("sawSwap = %v, want %v", sawSwap, tc.wantSwapCmd)
				}
			})
		}
	})

	t.Run("malformed outputs and unsupported OS fail closed", func(t *testing.T) {
		cases := []struct {
			name    string
			uname   string
			meminfo string
			vmStat  string
			swap    string
			req     Requirement
		}{
			{
				name: "negative ram threshold",
				req:  Requirement{MinFreeRAMMiB: -1},
			},
			{
				name: "negative swap threshold",
				req:  Requirement{MinFreeSwapMiB: -1},
			},
			{
				name:  "unsupported os",
				uname: "FreeBSD\n",
				req:   Requirement{MinFreeRAMMiB: 512},
			},
			{
				name:  "empty uname",
				uname: "\n",
				req:   Requirement{MinFreeRAMMiB: 512},
			},
			{
				name:    "linux missing meminfo fields",
				uname:   "Linux\n",
				meminfo: "Buffers: 1024 kB\n",
				req:     Requirement{MinFreeRAMMiB: 512},
			},
			{
				name:    "linux missing SwapFree",
				uname:   "Linux\n",
				meminfo: "MemAvailable: 2097152 kB\n",
				req:     Requirement{MinFreeSwapMiB: 512},
			},
			{
				name:    "linux malformed unit",
				uname:   "Linux\n",
				meminfo: "MemAvailable: 2048 MB\n",
				req:     Requirement{MinFreeRAMMiB: 512},
			},
			{
				name:   "macos vm_stat missing page size",
				uname:  "Darwin\n",
				vmStat: "Pages free: 1000.\n",
				req:    Requirement{MinFreeRAMMiB: 512},
			},
			{
				name:   "macos vm_stat missing Pages free",
				uname:  "Darwin\n",
				vmStat: "Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages active: 1000.\n",
				req:    Requirement{MinFreeRAMMiB: 512},
			},
			{
				name:   "macos vm_stat non-numeric Pages free",
				uname:  "Darwin\n",
				vmStat: "Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free: abc.\n",
				req:    Requirement{MinFreeRAMMiB: 512},
			},
			{
				name:  "macos swapusage missing free",
				uname: "Darwin\n",
				swap:  "vm.swapusage: total = 1024.00M  used = 0.00M\n",
				req:   Requirement{MinFreeSwapMiB: 512},
			},
			{
				name:  "macos swapusage unknown unit",
				uname: "Darwin\n",
				swap:  "vm.swapusage: total = 1024.00M  used = 0.00M  free = 512.00Z\n",
				req:   Requirement{MinFreeSwapMiB: 512},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				tx := &fakeTransport{
					handler: func(_ context.Context, cmd transport.Command) (transport.Result, error) {
						switch commandKey(cmd) {
						case "uname -s":
							return transport.Result{Stdout: tc.uname}, nil
						case "cat /proc/meminfo":
							return transport.Result{Stdout: tc.meminfo}, nil
						case "vm_stat":
							return transport.Result{Stdout: tc.vmStat}, nil
						case "sysctl vm.swapusage":
							return transport.Result{Stdout: tc.swap}, nil
						default:
							return transport.Result{ExitCode: 1, Stderr: "unexpected command"}, nil
						}
					},
				}
				ev, err := (MemoryGuardrail{}).Evaluate(context.Background(), tx, tc.req)
				if err == nil {
					t.Fatalf("expected error, got nil (eval=%+v)", ev)
				}
				if ev.Passed {
					t.Fatalf("expected Passed=false, got %+v", ev)
				}
			})
		}
	})
}

func TestACPowerGuardrail(t *testing.T) {
	t.Run("linux sysfs power_supply scenarios", func(t *testing.T) {
		cases := []struct {
			name    string
			stdout  string
			wantOK  bool
			wantErr bool
		}{
			{
				name:   "single AC online",
				stdout: "/sys/class/power_supply/AC/online=1\n",
				wantOK: true,
			},
			{
				name:   "single AC offline (battery)",
				stdout: "/sys/class/power_supply/ACAD/online=0\n",
				wantOK: false,
			},
			{
				name: "multiple supplies with one online",
				stdout: "/sys/class/power_supply/ucsi-source-psy/online=0\n" +
					"/sys/class/power_supply/ADP1/online=1\n",
				wantOK: true,
			},
			{
				name: "multiple supplies all offline",
				stdout: "/sys/class/power_supply/ucsi-source-psy/online=0\n" +
					"/sys/class/power_supply/ADP1/online=0\n",
				wantOK: false,
			},
			{
				name:    "no power_supply sensors fails closed",
				stdout:  "",
				wantOK:  false,
				wantErr: true,
			},
			{
				name:    "garbage sensor value fails closed",
				stdout:  "/sys/class/power_supply/AC/online=unknown\n",
				wantOK:  false,
				wantErr: true,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				tx := &fakeTransport{
					handler: func(_ context.Context, cmd transport.Command) (transport.Result, error) {
						switch {
						case commandKey(cmd) == "uname -s":
							return transport.Result{Stdout: "Linux\n"}, nil
						case cmd.Program == "sh":
							return transport.Result{Stdout: tc.stdout}, nil
						default:
							return transport.Result{ExitCode: 1, Stderr: "unexpected command"}, nil
						}
					},
				}

				ev, err := (ACPowerGuardrail{}).Evaluate(context.Background(), tx, Requirement{RequiresACPower: true})
				if (err != nil) != tc.wantErr {
					t.Fatalf("err = %v, wantErr = %v (eval=%+v)", err, tc.wantErr, ev)
				}
				if ev.Passed != tc.wantOK {
					t.Fatalf("Passed = %v, want %v (detail=%q)", ev.Passed, tc.wantOK, ev.Detail)
				}
			})
		}
	})

	t.Run("macos pmset scenarios", func(t *testing.T) {
		cases := []struct {
			name    string
			stdout  string
			wantOK  bool
			wantErr bool
		}{
			{
				name:   "drawing from AC Power with battery",
				stdout: darwinPMSetACFixture,
				wantOK: true,
			},
			{
				name:   "drawing from AC Power desktop without battery",
				stdout: "Now drawing from 'AC Power'\n",
				wantOK: true,
			},
			{
				name:   "drawing from Battery Power",
				stdout: darwinPMSetBatteryFixture,
				wantOK: false,
			},
			{
				name:   "drawing from UPS Power",
				stdout: "Now drawing from 'UPS Power'\n",
				wantOK: false,
			},
			{
				name:    "empty pmset output fails closed",
				stdout:  "",
				wantOK:  false,
				wantErr: true,
			},
			{
				name:    "unparseable pmset header fails closed",
				stdout:  "Battery status unknown\n",
				wantOK:  false,
				wantErr: true,
			},
			{
				name:    "unknown power source fails closed",
				stdout:  "Now drawing from 'Solar Power'\n",
				wantOK:  false,
				wantErr: true,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				tx := &fakeTransport{
					handler: func(_ context.Context, cmd transport.Command) (transport.Result, error) {
						switch commandKey(cmd) {
						case "uname -s":
							return transport.Result{Stdout: "Darwin\n"}, nil
						case "pmset -g batt":
							return transport.Result{Stdout: tc.stdout}, nil
						default:
							return transport.Result{ExitCode: 1, Stderr: "unexpected command"}, nil
						}
					},
				}

				ev, err := (ACPowerGuardrail{}).Evaluate(context.Background(), tx, Requirement{RequiresACPower: true})
				if (err != nil) != tc.wantErr {
					t.Fatalf("err = %v, wantErr = %v (eval=%+v)", err, tc.wantErr, ev)
				}
				if ev.Passed != tc.wantOK {
					t.Fatalf("Passed = %v, want %v (detail=%q)", ev.Passed, tc.wantOK, ev.Detail)
				}
			})
		}
	})
}

func TestEvaluateAllNilAndErrorHandling(t *testing.T) {
	t.Run("nil transport with configured threshold fails closed", func(t *testing.T) {
		evals, err := EvaluateAll(context.Background(), nil, Requirement{
			MinFreeDiskGiB:  1,
			MinFreeRAMMiB:   1,
			RequiresACPower: true,
		}, DefaultGuardrails())
		if err == nil {
			t.Fatal("expected error for nil transport, got nil")
		}
		if len(evals) != 3 {
			t.Fatalf("len(evals) = %d, want 3", len(evals))
		}
		for _, ev := range evals {
			if ev.Passed {
				t.Fatalf("expected Passed=false for %q with nil transport, got %+v", ev.Name, ev)
			}
		}
	})

	t.Run("nil guardrail element fails closed", func(t *testing.T) {
		evals, err := EvaluateAll(context.Background(), transport.NewLocal(), Requirement{}, []Guardrail{nil})
		if err == nil {
			t.Fatal("expected error for nil guardrail, got nil")
		}
		if len(evals) != 1 || evals[0].Passed {
			t.Fatalf("unexpected evaluations: %+v", evals)
		}
	})

	t.Run("canceled context fails closed", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		evals, err := EvaluateAll(ctx, transport.NewLocal(), Requirement{MinFreeDiskGiB: 1}, DefaultGuardrails())
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if len(evals) != 3 || evals[0].Passed {
			t.Fatalf("expected disk guardrail to fail closed, got %+v", evals)
		}
	})
}

// Tier 2 behavioral runtime proof against the real host OS over transport.NewLocal().
func TestTier2DefaultGuardrailsLocalRuntime(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skipf("tier 2 host guardrail runtime check only applies to linux and darwin (got %s)", runtime.GOOS)
	}

	tx := transport.NewLocal()
	ctx := context.Background()

	t.Run("nominal host headroom passes disk and memory probes", func(t *testing.T) {
		req := Requirement{
			MinFreeDiskGiB: 1,
			MinFreeRAMMiB:  1,
		}
		evals, err := EvaluateAll(ctx, tx, req, DefaultGuardrails())
		if err != nil {
			t.Fatalf("EvaluateAll(local) unexpected error: %v", err)
		}
		if len(evals) != 3 {
			t.Fatalf("len(evals) = %d, want 3", len(evals))
		}
		if !evals[0].Passed || evals[0].Skipped {
			t.Fatalf("expected disk probe to pass, got %+v", evals[0])
		}
		if !evals[1].Passed || evals[1].Skipped {
			t.Fatalf("expected memory probe to pass, got %+v", evals[1])
		}
		if !evals[2].Skipped || !evals[2].Passed {
			t.Fatalf("expected ac-power probe to be skipped, got %+v", evals[2])
		}
		t.Logf("Tier 2 nominal local evaluations: disk=%q memory=%q", evals[0].Detail, evals[1].Detail)
	})

	t.Run("impossibly high thresholds fail without probe errors", func(t *testing.T) {
		req := Requirement{
			MinFreeDiskGiB: 1_000_000_000,
			MinFreeRAMMiB:  1_000_000_000,
		}
		evals, err := EvaluateAll(ctx, tx, req, DefaultGuardrails())
		if err != nil {
			t.Fatalf("EvaluateAll(local) unexpected probe error: %v", err)
		}
		if evals[0].Passed || evals[0].Skipped {
			t.Fatalf("expected disk probe to fail threshold, got %+v", evals[0])
		}
		if evals[1].Passed || evals[1].Skipped {
			t.Fatalf("expected memory probe to fail threshold, got %+v", evals[1])
		}
	})

	t.Run("real swap probe executes cleanly without parse errors", func(t *testing.T) {
		ev, err := (MemoryGuardrail{}).Evaluate(ctx, tx, Requirement{MinFreeSwapMiB: 1})
		if err != nil {
			t.Fatalf("MemoryGuardrail(swap) local runtime probe failed: %v", err)
		}
		if ev.Skipped || ev.Detail == "" {
			t.Fatalf("expected non-skipped swap evaluation, got %+v", ev)
		}
		t.Logf("Tier 2 local swap probe: passed=%v detail=%q", ev.Passed, ev.Detail)
	})

	t.Run("real AC power probe behavior on host", func(t *testing.T) {
		ev, err := (ACPowerGuardrail{}).Evaluate(ctx, tx, Requirement{RequiresACPower: true})
		switch runtime.GOOS {
		case "darwin":
			if err != nil {
				t.Fatalf("pmset -g batt local runtime probe failed: %v", err)
			}
			if ev.Skipped || ev.Detail == "" {
				t.Fatalf("expected concrete pmset evaluation, got %+v", ev)
			}
			t.Logf("Tier 2 darwin AC power probe: passed=%v detail=%q", ev.Passed, ev.Detail)
		case "linux":
			matches, _ := filepath.Glob("/sys/class/power_supply/*/online")
			hasReadable := false
			for _, p := range matches {
				if _, readErr := os.ReadFile(p); readErr == nil {
					hasReadable = true
					break
				}
			}
			if hasReadable {
				if err != nil {
					t.Fatalf("linux power_supply probe failed unexpectedly: %v", err)
				}
				if ev.Skipped || ev.Detail == "" {
					t.Fatalf("expected concrete power_supply evaluation, got %+v", ev)
				}
			} else {
				if err == nil || ev.Passed {
					t.Fatalf("expected fail-closed error when no /sys/class/power_supply/*/online exists, got ev=%+v err=%v", ev, err)
				}
			}
			t.Logf("Tier 2 linux AC power probe (hasReadable=%v): passed=%v err=%v detail=%q", hasReadable, ev.Passed, err, ev.Detail)
		}
	})
}
