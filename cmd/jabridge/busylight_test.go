package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Watchdog0x/jabridge/daemon"
	"github.com/Watchdog0x/jabridge/daemon/ipc"
	"github.com/Watchdog0x/jabridge/daemon/pipewire"
	"github.com/Watchdog0x/jabridge/internal/completion"
	"golang.org/x/sys/unix"
)

type busylightPacket struct {
	dest    byte
	seq     byte
	flags   byte
	class   byte
	op      byte
	payload []byte
}

func startFakeBusylightHID(t *testing.T, expectedPath string, handler func(pkt busylightPacket) (replyClass, replyOp byte, replyPayload []byte)) func() []busylightPacket {
	t.Helper()
	oldOpen := openHidrawRaw
	oldLocate := controlUSBParent
	oldCmdTimeout := busylightCommandTimeout
	oldReadTimeout := busylightReadbackTimeout
	oldRetryDelay := busylightReadbackRetryDelay

	busylightCommandTimeout = 500 * time.Millisecond
	busylightReadbackTimeout = 250 * time.Millisecond
	busylightReadbackRetryDelay = 10 * time.Millisecond

	controlUSBParent = func(string) (string, error) {
		return "", errNoControlUSBParent
	}

	var (
		mu       sync.Mutex
		recorded []busylightPacket
		wg       sync.WaitGroup
	)

	openHidrawRaw = func(path string, _ *controlPermit) (*hidrawConn, error) {
		if path != expectedPath {
			return nil, errors.New("unexpected hidraw path: " + path)
		}
		fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET, 0)
		if err != nil {
			return nil, err
		}
		clientFile := os.NewFile(uintptr(fds[0]), "fake-hidraw-client")
		serverFile := os.NewFile(uintptr(fds[1]), "fake-hidraw-server")

		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { _ = serverFile.Close() }()
			buf := make([]byte, 128)
			for {
				n, err := serverFile.Read(buf)
				if err != nil || n < 7 {
					return
				}
				length := int(buf[4] & 0x3f)
				if length < 6 || 1+length > n {
					return
				}
				pkt := busylightPacket{
					dest:    buf[1],
					seq:     buf[3],
					flags:   buf[4] & 0xc0,
					class:   buf[5],
					op:      buf[6],
					payload: append([]byte(nil), buf[7:1+length]...),
				}
				mu.Lock()
				recorded = append(recorded, pkt)
				mu.Unlock()

				rClass, rOp, rPayload := handler(pkt)
				reply := make([]byte, gnpReportLen)
				reply[0] = gnpReportID
				reply[1] = 0x00
				reply[2] = pkt.dest
				reply[3] = pkt.seq
				switch rClass {
				case 0xff:
					reply[4] = 0xc0 | 5
					reply[5] = 0xff
				case 0xfe:
					reply[4] = 0xc0 | 6
					reply[5] = 0xfe
					reply[6] = rOp // NAK code
				default:
					reply[4] = 0xc0 | byte(6+len(rPayload))
					reply[5] = rClass
					reply[6] = rOp
					copy(reply[7:], rPayload)
				}
				if _, err := serverFile.Write(reply); err != nil {
					return
				}
			}
		}()

		return &hidrawConn{f: clientFile, path: path, reportSize: gnpReportLen}, nil
	}

	t.Cleanup(func() {
		openHidrawRaw = oldOpen
		controlUSBParent = oldLocate
		busylightCommandTimeout = oldCmdTimeout
		busylightReadbackTimeout = oldReadTimeout
		busylightReadbackRetryDelay = oldRetryDelay
		wg.Wait()
	})

	return func() []busylightPacket {
		mu.Lock()
		defer mu.Unlock()
		return append([]busylightPacket(nil), recorded...)
	}
}

func TestSetBusylightPresenceBTHeadsetWorksWithoutExperimentalEnv(t *testing.T) {
	t.Setenv(experimentalWritesEnv, "")
	dongle := &jabra_DeviceInfo{
		deviceID: 1, productID: 0x24c8, isDongle: true,
		deviceName: "Jabra Link 380", deviceConnection: deviceConnectionType_USB,
		hidrawPath: "/dev/hidraw-dongle",
	}
	headset := &jabra_DeviceInfo{
		deviceID: 2, productID: 0x24b9, deviceName: "Jabra Evolve2 85",
		deviceConnection: deviceConnectionType_BT, parentDeviceID: 1,
		hidrawPath: "/dev/hidraw-dongle",
	}
	withDeviceState(t, devices{1: dongle, 2: headset}, 2, 1)

	var current byte
	packets := startFakeBusylightHID(t, "/dev/hidraw-dongle", func(pkt busylightPacket) (byte, byte, []byte) {
		if pkt.dest == 4 && pkt.class == gnpClassStatus && pkt.op == gnpOpBusyStatePresence {
			if pkt.flags == gnpFlagCmd && len(pkt.payload) == 2 && pkt.payload[1] == 0x01 {
				current = pkt.payload[0]
				return 0xff, 0, nil
			}
			if pkt.flags == gnpFlagQuery {
				return gnpClassStatus, gnpOpBusyStatePresence, []byte{current}
			}
		}
		return 0xfe, 0x03, nil
	})

	sender := &jabraBusylightSender{}
	if err := sender.SetBusylight(true); err != nil {
		t.Fatalf("SetBusylight(true) failed: %v", err)
	}
	if err := sender.SetBusylight(false); err != nil {
		t.Fatalf("SetBusylight(false) failed: %v", err)
	}

	got := packets()
	if len(got) != 4 {
		t.Fatalf("expected 4 packets (write+read ON, write+read OFF), got %d: %+v", len(got), got)
	}
	if got[0].dest != 4 || got[0].class != 0x12 || got[0].op != 0x08 || !bytes.Equal(got[0].payload, []byte{1, 1}) {
		t.Fatalf("ON write packet = %+v, want dest=4 0x12/0x08 [1 1]", got[0])
	}
	if got[1].dest != 4 || got[1].flags != gnpFlagQuery || got[1].class != 0x12 || got[1].op != 0x08 {
		t.Fatalf("ON readback packet = %+v, want dest=4 query 0x12/0x08", got[1])
	}
	if got[2].dest != 4 || got[2].class != 0x12 || got[2].op != 0x08 || !bytes.Equal(got[2].payload, []byte{0, 1}) {
		t.Fatalf("OFF write packet = %+v, want dest=4 0x12/0x08 [0 1]", got[2])
	}
}

func TestSetBusylightDirectUSBAcceptsACKWhenReadbackUnsupportedAndDetectsMismatch(t *testing.T) {
	t.Setenv(experimentalWritesEnv, "")
	headset := &jabra_DeviceInfo{
		deviceID: 1, productID: 0x0e36, deviceName: "Jabra Evolve2 30 SE",
		deviceConnection: deviceConnectionType_USB, hidrawPath: "/dev/hidraw-usb",
	}
	withDeviceState(t, devices{1: headset}, 1, -1)

	t.Run("accept-ack-when-readback-naks", func(t *testing.T) {
		packets := startFakeBusylightHID(t, "/dev/hidraw-usb", func(pkt busylightPacket) (byte, byte, []byte) {
			if pkt.dest == gnpSrcHost && pkt.class == gnpClassStatus && pkt.op == gnpOpBusyStatePresence && pkt.flags == gnpFlagCmd {
				return 0xff, 0, nil
			}
			return 0xfe, 0x03, nil
		})
		if err := (&jabraBusylightSender{}).SetBusylight(true); err != nil {
			t.Fatalf("SetBusylight failed when readback NAKed: %v", err)
		}
		got := packets()
		if len(got) != 2 || got[0].dest != gnpSrcHost || !bytes.Equal(got[0].payload, []byte{1, 1}) {
			t.Fatalf("packets = %+v", got)
		}
	})

	t.Run("readback-mismatch-returns-error", func(t *testing.T) {
		startFakeBusylightHID(t, "/dev/hidraw-usb", func(pkt busylightPacket) (byte, byte, []byte) {
			if pkt.dest == gnpSrcHost && pkt.class == gnpClassStatus && pkt.op == gnpOpBusyStatePresence {
				if pkt.flags == gnpFlagCmd {
					return 0xff, 0, nil
				}
				return gnpClassStatus, gnpOpBusyStatePresence, []byte{0} // stays off
			}
			return 0xfe, 0x03, nil
		})
		err := (&jabraBusylightSender{}).SetBusylight(true)
		if err == nil || !strings.Contains(err.Error(), "readback remained off") {
			t.Fatalf("expected readback mismatch error, got %v", err)
		}
	})
}

func TestSetBusylightFallsBackToLegacyAndReturnsErrNotSupported(t *testing.T) {
	t.Setenv(experimentalWritesEnv, "")
	dongle := &jabra_DeviceInfo{
		deviceID: 1, productID: 0x24c8, isDongle: true,
		deviceName: "Jabra Link 380", deviceConnection: deviceConnectionType_USB,
		hidrawPath: "/dev/hidraw-link380",
	}
	headset := &jabra_DeviceInfo{
		deviceID: 2, productID: 0x24b7, deviceName: "Jabra Evolve2 65",
		deviceConnection: deviceConnectionType_BT, parentDeviceID: 1,
	}
	withDeviceState(t, devices{1: dongle, 2: headset}, 2, 1)

	t.Run("bt-falls-back-to-dongle-legacy", func(t *testing.T) {
		packets := startFakeBusylightHID(t, "/dev/hidraw-link380", func(pkt busylightPacket) (byte, byte, []byte) {
			// Only legacy 0x04/0x22 on dongle address 0x01 succeeds.
			if pkt.dest == gnpSrcDongle && pkt.class == gnpClassLegacyStatus && pkt.op == gnpOpBusylight && bytes.Equal(pkt.payload, []byte{1}) {
				return 0xff, 0, nil
			}
			return 0xfe, 0x03, nil
		})
		if err := (&jabraBusylightSender{}).SetBusylight(true); err != nil {
			t.Fatalf("legacy dongle fallback failed: %v", err)
		}
		got := packets()
		if len(got) != 3 {
			t.Fatalf("expected 3 attempts (0x12/0x08@4, 0x04/0x22@4, 0x04/0x22@1), got %d: %+v", len(got), got)
		}
		if got[0].dest != 4 || got[0].class != 0x12 || got[0].op != 0x08 {
			t.Fatalf("attempt 0 = %+v", got[0])
		}
		if got[1].dest != 4 || got[1].class != 0x04 || got[1].op != 0x22 {
			t.Fatalf("attempt 1 = %+v", got[1])
		}
		if got[2].dest != 1 || got[2].class != 0x04 || got[2].op != 0x22 {
			t.Fatalf("attempt 2 = %+v", got[2])
		}
	})

	t.Run("all-nak-returns-not-supported", func(t *testing.T) {
		startFakeBusylightHID(t, "/dev/hidraw-link380", func(busylightPacket) (byte, byte, []byte) {
			return 0xfe, 0x03, nil
		})
		err := (&jabraBusylightSender{}).SetBusylight(true)
		if !errors.Is(err, ErrNotSupported) {
			t.Fatalf("err = %v, want ErrNotSupported", err)
		}
	})
}

func TestSelectBusylightTargetDeterministicPriority(t *testing.T) {
	dongle := &jabra_DeviceInfo{
		deviceID: 1, productID: 0x24c8, isDongle: true,
		deviceName: "Jabra Link 380", deviceConnection: deviceConnectionType_USB,
		hidrawPath: "/dev/hidraw-dongle",
	}
	usbHeadsetA := &jabra_DeviceInfo{
		deviceID: 2, productID: 0x0e36, deviceName: "Headset A",
		deviceConnection: deviceConnectionType_USB, hidrawPath: "/dev/hidraw-a",
		gnpDestination: 8, gnpDestinationKnown: true,
	}
	usbHeadsetB := &jabra_DeviceInfo{
		deviceID: 5, productID: 0x24b9, deviceName: "Headset B",
		deviceConnection: deviceConnectionType_USB, hidrawPath: "/dev/hidraw-b",
		gnpDestination: 3, gnpDestinationKnown: true,
	}

	// Selected headset B wins over lower-ID headset A and dongle across repeated iterations.
	withDeviceState(t, devices{1: dongle, 2: usbHeadsetA, 5: usbHeadsetB}, 5, 1)
	for range 30 {
		target, err := selectBusylightTarget()
		if err != nil {
			t.Fatal(err)
		}
		if target.device.deviceID != 5 || target.transport.hidrawPath != "/dev/hidraw-b" || target.destination != 3 {
			t.Fatalf("selected target = %+v, want device 5 (/dev/hidraw-b, dest 3)", target)
		}
	}

	// With no headset selected, lowest-ID headset A wins over headset B and dongle deterministically.
	withDeviceState(t, devices{1: dongle, 2: usbHeadsetA, 5: usbHeadsetB}, -1, 1)
	for range 30 {
		target, err := selectBusylightTarget()
		if err != nil {
			t.Fatal(err)
		}
		if target.device.deviceID != 2 || target.transport.hidrawPath != "/dev/hidraw-a" || target.destination != 8 {
			t.Fatalf("unselected headset target = %+v, want device 2 (/dev/hidraw-a, dest 8)", target)
		}
	}

	// With only dongles connected, selected dongle wins at destination 1.
	withDeviceState(t, devices{1: dongle}, -1, 1)
	target, err := selectBusylightTarget()
	if err != nil {
		t.Fatal(err)
	}
	if target.device.deviceID != 1 || target.destination != gnpSrcDongle {
		t.Fatalf("dongle target = %+v, want device 1 dest 1", target)
	}
}

func TestSetBusylightRespectsLink390ExclusiveControlGate(t *testing.T) {
	port := t.TempDir()
	if err := os.WriteFile(filepath.Join(port, "idVendor"), []byte("0b0e\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(port, "idProduct"), []byte("2e57\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dongle := &jabra_DeviceInfo{
		deviceID: 1, vendorID: jabraVendorID, productID: 0x2e57, isDongle: true,
		deviceName: "Jabra Link 390", deviceConnection: deviceConnectionType_USB,
		usbDevicePath: port, hidrawPath: "/dev/hidraw-390",
	}
	headset := &jabra_DeviceInfo{
		deviceID: 2, productID: 0x24b9, deviceName: "Jabra Evolve2 85",
		deviceConnection: deviceConnectionType_BT, parentDeviceID: 1,
	}
	withDeviceState(t, devices{1: dongle, 2: headset}, 2, 1)

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	exclusive, err := link390ControlGate.exclusive(ctx, port, "")
	if err != nil {
		t.Fatal(err)
	}
	defer exclusive.release()

	err = (&jabraBusylightSender{}).SetBusylight(true)
	if !errors.Is(err, errControlBusy) {
		t.Fatalf("SetBusylight during exclusive Link 390 op = %v, want errControlBusy", err)
	}
}

type busylightCLITestAPI struct {
	jabraAPIBridge
	ctrl *daemon.BusylightController
}

func (a *busylightCLITestAPI) SetBusylightMode(mode string) error {
	parsed, err := daemon.ParseBusylightMode(mode)
	if err != nil {
		return err
	}
	return a.ctrl.SetMode(parsed)
}

func (a *busylightCLITestAPI) GetBusylightMode() string { return a.ctrl.Mode().String() }

func (a *busylightCLITestAPI) GetBusylightStatus() ipc.BusylightStatus { return a.ctrl.Status() }

func TestBusylightCLIAndCompletion(t *testing.T) {
	var (
		sentMu sync.Mutex
		sent   []bool
	)
	ctrl := daemon.NewBusylightController(busylightFuncSender(func(on bool) error {
		sentMu.Lock()
		sent = append(sent, on)
		sentMu.Unlock()
		return nil
	}))
	ctrl.OnCallStateChange(pipewire.CallState{InCall: true, AppName: "Brave"})
	api := &busylightCLITestAPI{ctrl: ctrl}

	listener, err := net.Listen("unix", filepath.Join(t.TempDir(), "busylight-cli.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			ipc.HandleConnection(conn, api)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	client, err := ipc.Dial(ctx, listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close(); _ = listener.Close(); <-done }()

	// Status read
	var out bytes.Buffer
	args, err := parseBusylightArgs(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := runBusylightWithClient(ctx, client, args, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Busylight mode: auto", "Light: on", "Call: active (Brave)"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("status output missing %q:\n%s", want, out.String())
		}
	}

	// Set off with --json
	out.Reset()
	args, err = parseBusylightArgs([]string{"off", "--json"})
	if err != nil {
		t.Fatal(err)
	}
	if err := runBusylightWithClient(ctx, client, args, &out); err != nil {
		t.Fatal(err)
	}
	var got ipc.BusylightStatus
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("invalid JSON output %q: %v", out.String(), err)
	}
	if got.Mode != "off" || got.Active || got.On || !got.InCall || got.App != "Brave" {
		t.Fatalf("JSON status = %+v", got)
	}
	sentMu.Lock()
	gotSent := append([]bool(nil), sent...)
	sentMu.Unlock()
	if len(gotSent) != 2 || !gotSent[0] || gotSent[1] {
		t.Fatalf("hardware busylight calls = %v, want [true false]", gotSent)
	}

	// Invalid arg rejected
	if _, err := parseBusylightArgs([]string{"blink"}); err == nil {
		t.Fatal("invalid busylight mode accepted")
	}

	// Help prints usage cleanly
	helpArgs, err := parseBusylightArgs([]string{"--help"})
	if err != nil || !helpArgs.Help {
		t.Fatalf("help args = %+v, err=%v", helpArgs, err)
	}

	// Bash completion covers top-level busylight, its modes, and ipc busylight.
	if _, err := exec.LookPath("bash"); err == nil {
		for _, tc := range []struct {
			words string
			index string
			want  []string
		}{
			{words: "jabridge ''", index: "1", want: []string{"busylight"}},
			{words: "jabridge busylight ''", index: "2", want: []string{"auto", "on", "off", "status", "--json"}},
			{words: "jabridge ipc busylight ''", index: "3", want: []string{"auto", "on", "off"}},
		} {
			cmd := exec.Command("bash")
			cmd.Stdin = strings.NewReader(completion.JabridgeBash + "\nCOMP_WORDS=(" + tc.words + ")\nCOMP_CWORD=" + tc.index + "\n_jabridge_completion\nprintf '%s\\n' \"${COMPREPLY[@]}\"\n")
			compOut, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("bash completion (%s) failed: %v\n%s", tc.words, err, compOut)
			}
			for _, w := range tc.want {
				if !strings.Contains(string(compOut), w) {
					t.Fatalf("completion for %q missing %q:\n%s", tc.words, w, compOut)
				}
			}
		}
	}
}

type busylightFuncSender func(on bool) error

func (f busylightFuncSender) SetBusylight(on bool) error { return f(on) }

func TestSetBusylightTargetAddressesSpecificInstanceEvenWhenAnotherSelected(t *testing.T) {
	t.Setenv(experimentalWritesEnv, "")
	headsetA := &jabra_DeviceInfo{
		deviceID: 2, instance: "inst-a", productID: 0x0e36, deviceName: "Headset A",
		deviceConnection: deviceConnectionType_USB, hidrawPath: "/dev/hidraw-a",
		gnpDestination: 8, gnpDestinationKnown: true,
	}
	headsetB := &jabra_DeviceInfo{
		deviceID: 5, instance: "inst-b", productID: 0x24b9, deviceName: "Headset B",
		deviceConnection: deviceConnectionType_USB, hidrawPath: "/dev/hidraw-b",
		gnpDestination: 8, gnpDestinationKnown: true,
	}
	// Headset B is currently selected, but we explicitly target Headset A to turn it off.
	withDeviceState(t, devices{2: headsetA, 5: headsetB}, 5, -1)

	packets := startFakeBusylightHID(t, "/dev/hidraw-a", func(pkt busylightPacket) (byte, byte, []byte) {
		if pkt.dest == 8 && pkt.class == gnpClassStatus && pkt.op == gnpOpBusyStatePresence {
			if pkt.flags == gnpFlagCmd {
				return 0xff, 0, nil
			}
			return gnpClassStatus, gnpOpBusyStatePresence, []byte{0}
		}
		return 0xfe, 0x03, nil
	})

	sender := &jabraBusylightSender{}
	if err := sender.SetBusylightTarget(daemon.BusylightTarget{ID: 2, Instance: "inst-a"}, false); err != nil {
		t.Fatalf("SetBusylightTarget(headset A, false) failed: %v", err)
	}
	got := packets()
	if len(got) != 2 || !bytes.Equal(got[0].payload, []byte{0, 1}) {
		t.Fatalf("headset A packets = %+v, want OFF write + readback", got)
	}

	// Stale instance must be rejected instead of writing to a reused ID.
	err := sender.SetBusylightTarget(daemon.BusylightTarget{ID: 2, Instance: "stale-inst"}, false)
	if !errors.Is(err, ErrNotSupported) {
		t.Fatalf("stale instance err = %v, want ErrNotSupported", err)
	}
}

func TestResolveBusylightTargetsFiltersIneligibleDevices(t *testing.T) {
	// Selected BT-only headset has no hidraw transport; fallback USB headset does.
	btOnly := &jabra_DeviceInfo{
		deviceID: 1, instance: "bt-only", productID: 0x24b9, deviceName: "BT Only",
		deviceConnection: deviceConnectionType_BT, parentDeviceID: 99,
	}
	usbEligible := &jabra_DeviceInfo{
		deviceID: 2, instance: "usb-ok", productID: 0x0e36, deviceName: "USB Headset",
		deviceConnection: deviceConnectionType_USB, hidrawPath: "/dev/hidraw-ok",
	}
	withDeviceState(t, devices{1: btOnly, 2: usbEligible}, 1, -1)

	active, hasActive, reachable := (&jabraBusylightSender{}).ResolveBusylightTargets()
	if !hasActive || active != (daemon.BusylightTarget{ID: 2, Instance: "usb-ok"}) {
		t.Fatalf("resolved active = %+v, hasActive=%v, want usb-ok", active, hasActive)
	}
	if reachable[daemon.BusylightTarget{ID: 1, Instance: "bt-only"}] {
		t.Fatalf("ineligible BT-only device included in reachable: %+v", reachable)
	}
	if !reachable[daemon.BusylightTarget{ID: 2, Instance: "usb-ok"}] {
		t.Fatalf("eligible USB headset missing from reachable: %+v", reachable)
	}
}
