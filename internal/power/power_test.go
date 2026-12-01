package power

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os/exec"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jpsoftwareassociates/anton/internal/transport"
)

type stubTransport struct {
	typeName string
	probeErr error
	execFn   func(ctx context.Context, cmd transport.Command) (transport.Result, error)
}

func (s *stubTransport) Type() string {
	if s.typeName == "" {
		return "stub"
	}
	return s.typeName
}

func (s *stubTransport) Probe(ctx context.Context) error {
	return s.probeErr
}

func (s *stubTransport) Exec(ctx context.Context, cmd transport.Command) (transport.Result, error) {
	if s.execFn != nil {
		return s.execFn(ctx, cmd)
	}
	return transport.Result{}, nil
}

// osExecTransport runs Commands directly using os/exec so Tier 2 relay tests
// exercise real subprocess invocation of the portable relay WoL command.
type osExecTransport struct {
	envOverride []string
}

func (t *osExecTransport) Type() string { return "local-exec" }

func (t *osExecTransport) Probe(ctx context.Context) error { return nil }

func (t *osExecTransport) Exec(ctx context.Context, cmd transport.Command) (transport.Result, error) {
	c := exec.CommandContext(ctx, cmd.Program, cmd.Args...)
	if t.envOverride != nil {
		c.Env = t.envOverride
	}
	var stdout, stderr bytes.Buffer
	c.Stdout = &stdout
	c.Stderr = &stderr
	err := c.Run()
	exitCode := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
			err = nil
		}
	}
	return transport.Result{
		ExitCode: exitCode,
		Stdout:   stdout.String(),
		Stderr:   stderr.String(),
	}, err
}

func TestNormalizeMAC(t *testing.T) {
	t.Parallel()

	valid := []struct {
		in   string
		want string
	}{
		{in: "00:11:22:33:44:55", want: "00:11:22:33:44:55"},
		{in: "AA:BB:CC:DD:EE:FF", want: "aa:bb:cc:dd:ee:ff"},
		{in: "aa-bb-cc-dd-ee-ff", want: "aa:bb:cc:dd:ee:ff"},
		{in: "Aa-Bb-Cc-Dd-Ee-Ff", want: "aa:bb:cc:dd:ee:ff"},
		{in: "  00:1a:2B:3c:4D:5e\n", want: "00:1a:2b:3c:4d:5e"},
	}

	for _, tc := range valid {
		got, err := NormalizeMAC(tc.in)
		if err != nil {
			t.Fatalf("NormalizeMAC(%q) unexpected error: %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("NormalizeMAC(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	invalid := []string{
		"",
		"   ",
		"not-a-mac",
		"00:11:22:33:44",
		"00:11:22:33:44:55:66",
		"00:11:22:33:44:55:66:77",
		"0:1:2:3:4:5",
		"00:11-22:33:44:55",
		"00-11:22-33-44-55",
		"0011.2233.4455",
		"001122334455",
		"00:11:22:33:44:zz",
		"gg:11:22:33:44:55",
		"00/11/22/33/44/55",
	}

	for _, mac := range invalid {
		if got, err := NormalizeMAC(mac); err == nil {
			t.Fatalf("NormalizeMAC(%q) = %q, expected error", mac, got)
		}
	}
}

func TestBuildMagicPacket(t *testing.T) {
	t.Parallel()

	pkt, err := BuildMagicPacket("00-11-22-AA-BB-cc")
	if err != nil {
		t.Fatalf("BuildMagicPacket unexpected error: %v", err)
	}

	if len(pkt) != 102 {
		t.Fatalf("magic packet length = %d, want 102", len(pkt))
	}

	for i := 0; i < 6; i++ {
		if pkt[i] != 0xFF {
			t.Fatalf("header byte %d = 0x%02x, want 0xFF", i, pkt[i])
		}
	}

	wantMAC := []byte{0x00, 0x11, 0x22, 0xaa, 0xbb, 0xcc}
	for rep := 0; rep < 16; rep++ {
		start := 6 + rep*6
		gotMAC := pkt[start : start+6]
		if !bytes.Equal(gotMAC, wantMAC) {
			t.Fatalf("repetition %d = %x, want %x", rep, gotMAC, wantMAC)
		}
	}

	if _, err := BuildMagicPacket("invalid"); err == nil {
		t.Fatalf("BuildMagicPacket(\"invalid\") expected error, got nil")
	}
}

func TestWoLDriverDefaultsAndType(t *testing.T) {
	t.Parallel()

	dDefault := NewWoLDriver(WoLOptions{})
	if got := dDefault.Type(); got != "wol" {
		t.Fatalf("Type() = %q, want %q", got, "wol")
	}
	if dDefault.pollInterval != 2*time.Second {
		t.Fatalf("default PollInterval = %s, want 2s", dDefault.pollInterval)
	}

	dCustom := NewWoLDriver(WoLOptions{PollInterval: 250 * time.Millisecond})
	if dCustom.pollInterval != 250*time.Millisecond {
		t.Fatalf("custom PollInterval = %s, want 250ms", dCustom.pollInterval)
	}

	var zero WoLDriver
	if zero.effectivePollInterval() != 2*time.Second {
		t.Fatalf("zero-value effectivePollInterval = %s, want 2s", zero.effectivePollInterval())
	}
}

func TestResolveWakeParamsDefaults(t *testing.T) {
	t.Parallel()

	params, err := resolveWakeParams(Target{
		NodeID: "workstation",
		MAC:    "00-11-22-33-44-55",
	})
	if err != nil {
		t.Fatalf("resolveWakeParams() unexpected error: %v", err)
	}
	if params.normMAC != "00:11:22:33:44:55" {
		t.Fatalf("normMAC = %q, want %q", params.normMAC, "00:11:22:33:44:55")
	}
	if params.broadcast != DefaultBroadcast {
		t.Fatalf("default broadcast = %q, want %q", params.broadcast, DefaultBroadcast)
	}
	if params.port != DefaultPort {
		t.Fatalf("default port = %d, want %d", params.port, DefaultPort)
	}
}

func TestWoLDriverWakeValidationAndRelayErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		driver  *WoLDriver
		ctxFn   func() context.Context
		target  Target
		wantErr string
	}{
		{
			name:   "invalid MAC",
			driver: NewWoLDriver(WoLOptions{}),
			ctxFn:  context.Background,
			target: Target{NodeID: "workstation", MAC: "00:11:22:33:44"},
		},
		{
			name:   "invalid broadcast hostname",
			driver: NewWoLDriver(WoLOptions{}),
			ctxFn:  context.Background,
			target: Target{NodeID: "workstation", MAC: "00:11:22:33:44:55", Broadcast: "not-an-ip"},
		},
		{
			name:   "ipv6 broadcast rejected",
			driver: NewWoLDriver(WoLOptions{}),
			ctxFn:  context.Background,
			target: Target{NodeID: "workstation", MAC: "00:11:22:33:44:55", Broadcast: "::1"},
		},
		{
			name:   "broadcast with port rejected",
			driver: NewWoLDriver(WoLOptions{}),
			ctxFn:  context.Background,
			target: Target{NodeID: "workstation", MAC: "00:11:22:33:44:55", Broadcast: "192.168.1.255:9"},
		},
		{
			name:   "negative port",
			driver: NewWoLDriver(WoLOptions{}),
			ctxFn:  context.Background,
			target: Target{NodeID: "workstation", MAC: "00:11:22:33:44:55", Port: -1},
		},
		{
			name:   "port above 65535",
			driver: NewWoLDriver(WoLOptions{}),
			ctxFn:  context.Background,
			target: Target{NodeID: "workstation", MAC: "00:11:22:33:44:55", Port: 65536},
		},
		{
			name:   "cancelled context",
			driver: NewWoLDriver(WoLOptions{}),
			ctxFn: func() context.Context {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				return ctx
			},
			target: Target{NodeID: "workstation", MAC: "00:11:22:33:44:55"},
		},
		{
			name:   "relay_node without RelayResolver",
			driver: NewWoLDriver(WoLOptions{}),
			ctxFn:  context.Background,
			target: Target{NodeID: "workstation", MAC: "00:11:22:33:44:55", RelayNode: "anchor"},
		},
		{
			name: "relay_node references self",
			driver: NewWoLDriver(WoLOptions{
				RelayResolver: func(string) (transport.Transport, error) {
					return &stubTransport{}, nil
				},
			}),
			ctxFn:  context.Background,
			target: Target{NodeID: "anchor", MAC: "00:11:22:33:44:55", RelayNode: "anchor"},
		},
		{
			name: "relay_node resolver error",
			driver: NewWoLDriver(WoLOptions{
				RelayResolver: func(nodeID string) (transport.Transport, error) {
					return nil, errors.New("unknown relay node")
				},
			}),
			ctxFn:  context.Background,
			target: Target{NodeID: "workstation", MAC: "00:11:22:33:44:55", RelayNode: "anchor"},
		},
		{
			name: "relay_node resolver nil transport",
			driver: NewWoLDriver(WoLOptions{
				RelayResolver: func(nodeID string) (transport.Transport, error) {
					return nil, nil
				},
			}),
			ctxFn:  context.Background,
			target: Target{NodeID: "workstation", MAC: "00:11:22:33:44:55", RelayNode: "anchor"},
		},
		{
			name: "relay exec non-zero exit code",
			driver: NewWoLDriver(WoLOptions{
				RelayResolver: func(nodeID string) (transport.Transport, error) {
					return &stubTransport{
						execFn: func(context.Context, transport.Command) (transport.Result, error) {
							return transport.Result{ExitCode: 127, Stderr: "python3 missing"}, nil
						},
					}, nil
				},
			}),
			ctxFn:   context.Background,
			target:  Target{NodeID: "workstation", MAC: "00:11:22:33:44:55", RelayNode: "anchor"},
			wantErr: "python3 missing",
		},
		{
			name: "relay exec transport error",
			driver: NewWoLDriver(WoLOptions{
				RelayResolver: func(nodeID string) (transport.Transport, error) {
					return &stubTransport{
						execFn: func(context.Context, transport.Command) (transport.Result, error) {
							return transport.Result{Stderr: "ssh broken pipe"}, errors.New("ssh unreachable")
						},
					}, nil
				},
			}),
			ctxFn:   context.Background,
			target:  Target{NodeID: "workstation", MAC: "00:11:22:33:44:55", RelayNode: "anchor"},
			wantErr: "ssh unreachable",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.driver.Wake(tc.ctxFn(), tc.target)
			if err == nil {
				t.Fatalf("Wake() succeeded unexpectedly, expected error")
			}
			if tc.wantErr != "" && !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Wake() error = %q, want substring %q", err.Error(), tc.wantErr)
			}
		})
	}
}

func TestWoLDriverRelayCommandArgsAndDefaults(t *testing.T) {
	t.Parallel()

	var resolvedNode string
	var captured transport.Command
	driver := NewWoLDriver(WoLOptions{
		RelayResolver: func(nodeID string) (transport.Transport, error) {
			resolvedNode = nodeID
			return &stubTransport{
				execFn: func(_ context.Context, cmd transport.Command) (transport.Result, error) {
					captured = cmd
					return transport.Result{ExitCode: 0}, nil
				},
			}, nil
		},
	})

	err := driver.Wake(context.Background(), Target{
		NodeID:    "workstation",
		MAC:       "AA-BB-CC-11-22-33",
		RelayNode: "anchor",
	})
	if err != nil {
		t.Fatalf("Wake() unexpected error: %v", err)
	}
	if resolvedNode != "anchor" {
		t.Fatalf("RelayResolver called with %q, want %q", resolvedNode, "anchor")
	}
	if captured.Program != "sh" {
		t.Fatalf("Command.Program = %q, want %q", captured.Program, "sh")
	}
	if len(captured.Args) != 7 || captured.Args[0] != "-c" {
		t.Fatalf("unexpected Command.Args: %#v", captured.Args)
	}
	script := captured.Args[1]
	if !strings.Contains(script, "python3 -c") || !strings.Contains(script, "SO_BROADCAST") {
		t.Fatalf("relay script missing python3 SO_BROADCAST WoL logic: %s", script)
	}
	if captured.Args[3] != "aabbcc112233" {
		t.Fatalf("macHex arg = %q, want %q", captured.Args[3], "aabbcc112233")
	}
	if captured.Args[4] != "255.255.255.255" {
		t.Fatalf("default broadcast arg = %q, want %q", captured.Args[4], "255.255.255.255")
	}
	if captured.Args[5] != "9" {
		t.Fatalf("default port arg = %q, want %q", captured.Args[5], "9")
	}
	if captured.Args[6] != "aa:bb:cc:11:22:33" {
		t.Fatalf("normalized MAC arg = %q, want %q", captured.Args[6], "aa:bb:cc:11:22:33")
	}
}

func TestWoLDriverWaitReady(t *testing.T) {
	t.Parallel()

	t.Run("succeeds immediately without sleeping PollInterval", func(t *testing.T) {
		driver := NewWoLDriver(WoLOptions{PollInterval: 10 * time.Second})
		start := time.Now()
		var calls atomic.Int32
		err := driver.WaitReady(context.Background(), Target{
			NodeID:      "workstation",
			WakeTimeout: 10 * time.Second,
		}, func(ctx context.Context) error {
			calls.Add(1)
			return nil
		})
		if err != nil {
			t.Fatalf("WaitReady() unexpected error: %v", err)
		}
		if calls.Load() != 1 {
			t.Fatalf("probe calls = %d, want 1", calls.Load())
		}
		if elapsed := time.Since(start); elapsed >= time.Second {
			t.Fatalf("WaitReady() took %s on immediate readiness, expected <1s", elapsed)
		}
	})

	t.Run("polls until probe succeeds", func(t *testing.T) {
		driver := NewWoLDriver(WoLOptions{PollInterval: 10 * time.Millisecond})
		var calls atomic.Int32
		err := driver.WaitReady(context.Background(), Target{
			NodeID:      "workstation",
			WakeTimeout: 2 * time.Second,
		}, func(ctx context.Context) error {
			if calls.Add(1) < 3 {
				return errors.New("still booting")
			}
			return nil
		})
		if err != nil {
			t.Fatalf("WaitReady() unexpected error: %v", err)
		}
		if calls.Load() != 3 {
			t.Fatalf("probe calls = %d, want 3", calls.Load())
		}
	})

	t.Run("times out on WakeTimeout with clear error", func(t *testing.T) {
		driver := NewWoLDriver(WoLOptions{PollInterval: 10 * time.Millisecond})
		err := driver.WaitReady(context.Background(), Target{
			NodeID:      "workstation",
			WakeTimeout: 45 * time.Millisecond,
		}, func(ctx context.Context) error {
			return errors.New("connection refused")
		})
		if err == nil {
			t.Fatalf("WaitReady() succeeded unexpectedly, expected timeout error")
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("WaitReady() error = %v, expected context.DeadlineExceeded", err)
		}
		for _, substr := range []string{"workstation", "wake_timeout", "connection refused"} {
			if !strings.Contains(err.Error(), substr) {
				t.Fatalf("WaitReady() error = %q, want substring %q", err.Error(), substr)
			}
		}
	})

	t.Run("respects parent context cancellation", func(t *testing.T) {
		driver := NewWoLDriver(WoLOptions{PollInterval: 10 * time.Millisecond})
		ctx, cancel := context.WithCancel(context.Background())
		var calls atomic.Int32
		err := driver.WaitReady(ctx, Target{
			NodeID:      "workstation",
			WakeTimeout: 5 * time.Second,
		}, func(ctx context.Context) error {
			if calls.Add(1) == 2 {
				cancel()
			}
			return errors.New("unreachable")
		})
		if err == nil {
			t.Fatalf("WaitReady() succeeded unexpectedly, expected cancellation error")
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("WaitReady() error = %v, expected context.Canceled", err)
		}
	})

	t.Run("rejects nil probe and negative timeout", func(t *testing.T) {
		driver := NewWoLDriver(WoLOptions{})
		if err := driver.WaitReady(context.Background(), Target{NodeID: "workstation"}, nil); err == nil {
			t.Fatalf("expected error for nil probe")
		}
		if err := driver.WaitReady(context.Background(), Target{NodeID: "workstation", WakeTimeout: -time.Second}, func(context.Context) error { return nil }); err == nil {
			t.Fatalf("expected error for negative WakeTimeout")
		}
	})
}

// Tier 2 Behavioral Runtime Proof: real OS UDP socket packet transmission.
func TestWoLDriverWakeLoopbackUDP(t *testing.T) {
	t.Parallel()

	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ListenPacket(udp4, 127.0.0.1:0): %v", err)
	}
	defer func() { _ = pc.Close() }()

	port := pc.LocalAddr().(*net.UDPAddr).Port
	mac := "AA-BB-CC-DD-EE-FF"
	wantPacket, err := BuildMagicPacket(mac)
	if err != nil {
		t.Fatalf("BuildMagicPacket(%q): %v", mac, err)
	}

	driver := NewWoLDriver(WoLOptions{})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := driver.Wake(ctx, Target{
		NodeID:    "workstation",
		MAC:       mac,
		Broadcast: "127.0.0.1",
		Port:      port,
	}); err != nil {
		t.Fatalf("Wake() direct UDP failed: %v", err)
	}

	if err := pc.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatalf("SetReadDeadline: %v", err)
	}
	buf := make([]byte, 256)
	n, _, err := pc.ReadFrom(buf)
	if err != nil {
		t.Fatalf("ReadFrom loopback UDP socket failed: %v", err)
	}
	if n != 102 {
		t.Fatalf("received %d bytes over UDP, want 102", n)
	}
	if !bytes.Equal(buf[:n], wantPacket[:]) {
		t.Fatalf("received UDP payload did not match expected 102-byte magic packet")
	}
}

// Tier 2 Behavioral Runtime Proof: real relay subprocess executing python3/perl UDP send over loopback socket.
func TestWoLDriverRelayWakeLoopbackUDP(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell relay command runs on Linux/macOS relay nodes")
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available on test host")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		if _, errPerl := exec.LookPath("perl"); errPerl != nil {
			t.Skip("neither python3 nor perl available on test host")
		}
	}

	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ListenPacket(udp4, 127.0.0.1:0): %v", err)
	}
	defer func() { _ = pc.Close() }()

	port := pc.LocalAddr().(*net.UDPAddr).Port
	mac := "00:11:22:33:44:55"
	wantPacket, err := BuildMagicPacket(mac)
	if err != nil {
		t.Fatalf("BuildMagicPacket(%q): %v", mac, err)
	}

	driver := NewWoLDriver(WoLOptions{
		RelayResolver: func(nodeID string) (transport.Transport, error) {
			if nodeID != "anchor" {
				t.Fatalf("unexpected relay nodeID %q", nodeID)
			}
			return &osExecTransport{}, nil
		},
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := driver.Wake(ctx, Target{
		NodeID:    "workstation",
		MAC:       mac,
		Broadcast: "127.0.0.1",
		Port:      port,
		RelayNode: "anchor",
	}); err != nil {
		t.Fatalf("Wake() via real relay subprocess failed: %v", err)
	}

	if err := pc.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatalf("SetReadDeadline: %v", err)
	}
	buf := make([]byte, 256)
	n, _, err := pc.ReadFrom(buf)
	if err != nil {
		t.Fatalf("ReadFrom loopback UDP socket failed: %v", err)
	}
	if n != 102 {
		t.Fatalf("received %d bytes over relayed UDP, want 102", n)
	}
	if !bytes.Equal(buf[:n], wantPacket[:]) {
		t.Fatalf("received relayed UDP payload did not match expected 102-byte magic packet")
	}

	// Verify clean failure diagnostic when no WoL runtime exists on relay PATH.
	emptyPathDriver := NewWoLDriver(WoLOptions{
		RelayResolver: func(nodeID string) (transport.Transport, error) {
			return &osExecTransport{envOverride: []string{"PATH=/nonexistent"}}, nil
		},
	})
	err = emptyPathDriver.Wake(ctx, Target{
		NodeID:    "workstation",
		MAC:       mac,
		Broadcast: "127.0.0.1",
		Port:      port,
		RelayNode: "anchor",
	})
	if err == nil {
		t.Fatalf("expected error when relay PATH lacks python3/perl/wakeonlan")
	}
	if !strings.Contains(err.Error(), "127") {
		t.Fatalf("expected exit status 127 diagnostic, got: %v", err)
	}
}
