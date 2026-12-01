package power

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/jpsoftwareassociates/anton/internal/transport"
)

const (
	// DefaultBroadcast is the limited IPv4 broadcast address used when Target.Broadcast is empty.
	DefaultBroadcast = "255.255.255.255"
	// DefaultPort is the standard UDP Wake-on-LAN port used when Target.Port is zero.
	DefaultPort = 9
	// DefaultPollInterval is the default readiness polling interval for WaitReady.
	DefaultPollInterval = 2 * time.Second
)

const relayWoLScript = `if command -v python3 >/dev/null 2>&1; then
  exec python3 -c 'import socket, sys
pkt = bytes([255]) * 6 + bytes.fromhex(sys.argv[1]) * 16
with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as s:
    s.setsockopt(socket.SOL_SOCKET, socket.SO_BROADCAST, 1)
    s.sendto(pkt, (sys.argv[2], int(sys.argv[3])))' "$1" "$2" "$3"
elif command -v perl >/dev/null 2>&1; then
  exec perl -e 'use Socket;
socket(my $s, PF_INET, SOCK_DGRAM, getprotobyname("udp")) or die $!;
setsockopt($s, SOL_SOCKET, SO_BROADCAST, 1) or die $!;
my $ip = inet_aton($ARGV[1]) or die "invalid broadcast";
send($s, (chr(255) x 6) . (pack("H12", $ARGV[0]) x 16), 0, pack_sockaddr_in($ARGV[2], $ip)) or die $!;' "$1" "$2" "$3"
elif command -v wakeonlan >/dev/null 2>&1; then
  exec wakeonlan -i "$2" -p "$3" "$4"
else
  echo "wake-on-lan relay failed: python3, perl, or wakeonlan is required on relay node" >&2
  exit 127
fi`

// WoLOptions configures a WoLDriver instance.
type WoLOptions struct {
	// RelayResolver maps an awake relay node ID to its Transport for off-LAN WoL forwarding.
	RelayResolver func(nodeID string) (transport.Transport, error)
	// PollInterval sets how often WaitReady polls the readiness probe.
	// Values <= 0 default to DefaultPollInterval (2s).
	PollInterval time.Duration
}

// WoLDriver implements PowerDriver using standard 102-byte Wake-on-LAN UDP magic packets.
type WoLDriver struct {
	relayResolver func(nodeID string) (transport.Transport, error)
	pollInterval  time.Duration
}

var _ PowerDriver = (*WoLDriver)(nil)

// NewWoLDriver creates a Wake-on-LAN PowerDriver with defaults applied.
func NewWoLDriver(opts WoLOptions) *WoLDriver {
	pollInterval := opts.PollInterval
	if pollInterval <= 0 {
		pollInterval = DefaultPollInterval
	}
	return &WoLDriver{
		relayResolver: opts.RelayResolver,
		pollInterval:  pollInterval,
	}
}

// Type returns the canonical driver identifier ("wol").
func (d *WoLDriver) Type() string {
	return "wol"
}

// NormalizeMAC parses a 6-octet hex MAC address delimited uniformly by ':' or '-'
// and returns the canonical lowercase colon-delimited form ("aa:bb:cc:dd:ee:ff").
func NormalizeMAC(mac string) (string, error) {
	b, err := parseMACBytes(mac)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%02x:%02x:%02x:%02x:%02x:%02x", b[0], b[1], b[2], b[3], b[4], b[5]), nil
}

// BuildMagicPacket constructs a standard 102-byte Wake-on-LAN magic packet
// consisting of 6 bytes of 0xFF followed by 16 repetitions of the 6-byte MAC address.
func BuildMagicPacket(mac string) ([102]byte, error) {
	hw, err := parseMACBytes(mac)
	if err != nil {
		return [102]byte{}, err
	}
	return buildMagicPacketFromBytes(hw), nil
}

func buildMagicPacketFromBytes(hw [6]byte) [102]byte {
	var packet [102]byte
	for i := 0; i < 6; i++ {
		packet[i] = 0xFF
	}
	for i := 0; i < 16; i++ {
		copy(packet[6+i*6:], hw[:])
	}
	return packet
}

// Wake dispatches a 102-byte Wake-on-LAN magic packet either directly over UDP
// or via an awake RelayNode's Transport when target.RelayNode is set.
func (d *WoLDriver) Wake(ctx context.Context, target Target) error {
	params, err := resolveWakeParams(target)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("wake %s: %w", nodeLabel(target, params.normMAC), err)
	}

	relayNode := strings.TrimSpace(target.RelayNode)
	if relayNode != "" {
		return d.wakeViaRelay(ctx, target, relayNode, params)
	}
	return sendDirectUDP(ctx, target, params)
}

// WaitReady polls probe at PollInterval until probe returns nil, target.WakeTimeout
// expires, or ctx is cancelled/expires.
func (d *WoLDriver) WaitReady(ctx context.Context, target Target, probe ProbeFunc) error {
	if probe == nil {
		return errors.New("wait ready: probe function must not be nil")
	}
	label := nodeLabel(target, strings.TrimSpace(target.MAC))
	if target.WakeTimeout < 0 {
		return fmt.Errorf("wait ready %s: invalid wake_timeout %s (must be non-negative)", label, target.WakeTimeout)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("wait ready %s: %w", label, err)
	}

	waitCtx := ctx
	if target.WakeTimeout > 0 {
		var cancel context.CancelFunc
		waitCtx, cancel = context.WithTimeout(ctx, target.WakeTimeout)
		defer cancel()
	}

	lastErr := probe(waitCtx)
	if lastErr == nil {
		return nil
	}
	if waitCtx.Err() != nil {
		return waitReadyError(label, target.WakeTimeout, ctx, waitCtx, lastErr)
	}

	ticker := time.NewTicker(d.effectivePollInterval())
	defer ticker.Stop()

	for {
		select {
		case <-waitCtx.Done():
			return waitReadyError(label, target.WakeTimeout, ctx, waitCtx, lastErr)
		case <-ticker.C:
			if waitCtx.Err() != nil {
				return waitReadyError(label, target.WakeTimeout, ctx, waitCtx, lastErr)
			}
			lastErr = probe(waitCtx)
			if lastErr == nil {
				return nil
			}
			if waitCtx.Err() != nil {
				return waitReadyError(label, target.WakeTimeout, ctx, waitCtx, lastErr)
			}
		}
	}
}

func (d *WoLDriver) effectivePollInterval() time.Duration {
	if d.pollInterval <= 0 {
		return DefaultPollInterval
	}
	return d.pollInterval
}

func (d *WoLDriver) wakeViaRelay(ctx context.Context, target Target, relayNode string, params wakeParams) error {
	label := nodeLabel(target, params.normMAC)
	if target.NodeID != "" && relayNode == target.NodeID {
		return fmt.Errorf("wake %s: relay_node %q cannot reference the target node itself", label, relayNode)
	}
	if d.relayResolver == nil {
		return fmt.Errorf("wake %s via relay %q: RelayResolver is nil", label, relayNode)
	}

	tx, err := d.relayResolver(relayNode)
	if err != nil {
		return fmt.Errorf("wake %s: resolve relay_node %q: %w", label, relayNode, err)
	}
	if tx == nil {
		return fmt.Errorf("wake %s: resolve relay_node %q returned nil transport", label, relayNode)
	}

	cmd := buildRelayWoLCommand(params)
	res, err := tx.Exec(ctx, cmd)
	if err != nil {
		if detail := strings.TrimSpace(res.Stderr); detail != "" {
			return fmt.Errorf("wake %s via relay %q: %w (stderr: %s)", label, relayNode, err, detail)
		}
		return fmt.Errorf("wake %s via relay %q: %w", label, relayNode, err)
	}
	if res.ExitCode != 0 {
		detail := strings.TrimSpace(res.Stderr)
		if detail == "" {
			detail = strings.TrimSpace(res.Stdout)
		}
		if detail != "" {
			return fmt.Errorf("wake %s via relay %q: remote command exited with status %d: %s", label, relayNode, res.ExitCode, detail)
		}
		return fmt.Errorf("wake %s via relay %q: remote command exited with status %d", label, relayNode, res.ExitCode)
	}
	return nil
}

func sendDirectUDP(ctx context.Context, target Target, params wakeParams) error {
	label := nodeLabel(target, params.normMAC)
	conn, err := net.ListenUDP("udp4", nil)
	if err != nil {
		return fmt.Errorf("wake %s: open UDP socket: %w", label, err)
	}
	defer func() {
		_ = conn.Close()
	}()

	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetWriteDeadline(deadline); err != nil {
			return fmt.Errorf("wake %s: set UDP write deadline: %w", label, err)
		}
	}

	dst := &net.UDPAddr{
		IP:   params.broadcastIP,
		Port: params.port,
	}
	n, err := conn.WriteToUDP(params.packet[:], dst)
	if err != nil {
		return fmt.Errorf("wake %s: send magic packet to %s: %w", label, dst.String(), err)
	}
	if n != len(params.packet) {
		return fmt.Errorf("wake %s: short UDP write to %s (%d of %d bytes)", label, dst.String(), n, len(params.packet))
	}
	return nil
}

type wakeParams struct {
	packet      [102]byte
	normMAC     string
	macHex      string
	broadcastIP net.IP
	broadcast   string
	port        int
}

func resolveWakeParams(target Target) (wakeParams, error) {
	hw, err := parseMACBytes(target.MAC)
	if err != nil {
		return wakeParams{}, err
	}

	packet := buildMagicPacketFromBytes(hw)
	normMAC := fmt.Sprintf("%02x:%02x:%02x:%02x:%02x:%02x", hw[0], hw[1], hw[2], hw[3], hw[4], hw[5])
	macHex := fmt.Sprintf("%02x%02x%02x%02x%02x%02x", hw[0], hw[1], hw[2], hw[3], hw[4], hw[5])
	label := nodeLabel(target, normMAC)

	bcast := strings.TrimSpace(target.Broadcast)
	if bcast == "" {
		bcast = DefaultBroadcast
	}
	ip := net.ParseIP(bcast)
	if ip == nil || ip.To4() == nil {
		return wakeParams{}, fmt.Errorf("wake %s: invalid IPv4 broadcast address %q", label, target.Broadcast)
	}
	ip4 := ip.To4()

	port := target.Port
	if port == 0 {
		port = DefaultPort
	}
	if port < 1 || port > 65535 {
		return wakeParams{}, fmt.Errorf("wake %s: invalid WoL port %d (must be 1..65535)", label, target.Port)
	}

	return wakeParams{
		packet:      packet,
		normMAC:     normMAC,
		macHex:      macHex,
		broadcastIP: ip4,
		broadcast:   ip4.String(),
		port:        port,
	}, nil
}

func buildRelayWoLCommand(params wakeParams) transport.Command {
	return transport.Command{
		Program: "sh",
		Args: []string{
			"-c",
			relayWoLScript,
			"anton-wol",
			params.macHex,
			params.broadcast,
			strconv.Itoa(params.port),
			params.normMAC,
		},
	}
}

func parseMACBytes(mac string) ([6]byte, error) {
	var out [6]byte
	s := strings.TrimSpace(mac)
	if s == "" {
		return out, errors.New("invalid MAC address: empty")
	}
	if len(s) != 17 {
		return out, fmt.Errorf("invalid MAC address %q: expected 6 hex octets separated by ':' or '-'", mac)
	}
	sep := s[2]
	if sep != ':' && sep != '-' {
		return out, fmt.Errorf("invalid MAC address %q: expected ':' or '-' separator", mac)
	}

	for i := 0; i < 6; i++ {
		if i > 0 && s[i*3-1] != sep {
			return out, fmt.Errorf("invalid MAC address %q: inconsistent separator", mac)
		}
		hi, okHi := decodeHexNibble(s[i*3])
		lo, okLo := decodeHexNibble(s[i*3+1])
		if !okHi || !okLo {
			return out, fmt.Errorf("invalid MAC address %q: non-hexadecimal octet", mac)
		}
		out[i] = (hi << 4) | lo
	}
	return out, nil
}

func decodeHexNibble(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	default:
		return 0, false
	}
}

func nodeLabel(target Target, fallback string) string {
	if id := strings.TrimSpace(target.NodeID); id != "" {
		return fmt.Sprintf("%q", id)
	}
	if fallback != "" {
		return fmt.Sprintf("%q", fallback)
	}
	return "target"
}

func waitReadyError(label string, wakeTimeout time.Duration, parentCtx, waitCtx context.Context, lastErr error) error {
	if parentErr := parentCtx.Err(); parentErr != nil {
		return fmt.Errorf("node %s did not become ready: %w (last probe error: %v)", label, parentErr, lastErr)
	}
	return fmt.Errorf("node %s did not become ready within wake_timeout %s: %w (last probe error: %v)", label, wakeTimeout, waitCtx.Err(), lastErr)
}
