package firmware

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Synthetic device-info responses, not a claim that firmware 4.4.1 supports
// this command on the normal management transport.
type dectInfoPeer struct {
	packets [][]byte
	queue   [][]byte
	length  int
	fault   string
	address byte
	readErr error
}

func (p *dectInfoPeer) Write(_ context.Context, request []byte) error {
	p.packets = append(p.packets, bytes.Clone(request))
	address := request[1]
	if p.fault == "timeout" && address == p.address {
		p.readErr = context.DeadlineExceeded
		return nil
	}
	if p.fault == "rejected" && address == p.address {
		p.queue = append(p.queue, []byte{5, 0, address, request[3], 0xc5, 0xfe})
		return nil
	}
	length := p.length
	if length == 0 {
		length = 19
	}
	data := make([]byte, length)
	if length >= 17 {
		image := map[byte]uint32{1: 0x0b0e1111, 10: 0x0b0e1116, 3: 0x0b0e1117}[address]
		if p.fault == "wrong-id" && address == p.address {
			image++
		}
		binary.LittleEndian.PutUint32(data, image)
		binary.LittleEndian.PutUint32(data[4:], 0x100)
		binary.LittleEndian.PutUint32(data[8:], 256)
		binary.LittleEndian.PutUint32(data[12:], 128)
		data[16] = 1
		if p.fault == "geometry" && address == p.address {
			clear(data[8:12])
		}
		if p.fault == "mode" && address == p.address {
			data[16] = 4
		}
	}
	reply := append([]byte{5, 0, address, request[3], 0xc0 | byte(6+length), 15, 0}, data...)
	if p.fault == "correlation" && address == p.address {
		wrongAddress, wrongSequence := bytes.Clone(reply), bytes.Clone(reply)
		wrongAddress[2] = 8
		wrongSequence[3]++
		p.queue = append(p.queue, wrongAddress, wrongSequence)
	}
	p.queue = append(p.queue, reply)
	return nil
}
func (p *dectInfoPeer) Read(context.Context) ([]byte, error) {
	if p.readErr != nil {
		err := p.readErr
		p.readErr = nil
		return nil, err
	}
	if len(p.queue) == 0 {
		return nil, errors.New("fixture has no reply")
	}
	reply := p.queue[0]
	p.queue = p.queue[1:]
	return reply, nil
}

func TestDECTImageInfoStrictObservationsAndSingleAttempts(t *testing.T) {
	for _, tc := range []struct {
		name, fault, want string
		length            int
	}{
		{"17-byte", "", "measured runtime GetInfo image ID 0b0e:1116", 17},
		{"19-byte", "", "measured runtime GetInfo image ID 0b0e:1116", 19},
		{"20-byte", "", "measured runtime GetInfo image ID 0b0e:1116", 20},
		{"correlation", "correlation", "measured runtime GetInfo image ID 0b0e:1116", 19},
		{"NAK", "rejected", "rejected", 19},
		{"timeout", "timeout", "timeout", 19},
		{"truncated", "", "invalid device-info", 16},
		{"gap-18", "", "invalid device-info", 18},
		{"extra", "", "invalid device-info", 21},
		{"geometry", "geometry", "invalid device-info", 19},
		{"mode", "mode", "invalid device-info", 19},
		{"wrong-image", "wrong-id", "does not match the expected image", 19},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, device := newReporterDECT(false)
			peer := &dectInfoPeer{fault: tc.fault, address: 10, length: tc.length}
			checks, err := inspectDECTImageInfo(context.Background(), device, peer, func() error { return nil }, 100*time.Millisecond, time.Second)
			if err != nil || len(checks) != 3 || !strings.Contains(checks[1].Detail, tc.want) {
				t.Fatalf("unexpected observations: %+v %v", checks, err)
			}
			var addresses []byte
			for i, packet := range peer.packets {
				want := make([]byte, 64)
				copy(want, []byte{5, []byte{1, 10, 3}[i], 0, byte(i + 1), 0x46, 15, 0})
				if !bytes.Equal(packet, want) {
					t.Fatalf("unexpected request: %x", packet)
				}
				addresses = append(addresses, packet[1])
			}
			if !reflect.DeepEqual(addresses, []byte{1, 10, 3}) {
				t.Fatal("query repeated or omitted", addresses)
			}
			if strings.Contains(checks[1].Detail, device.Serial) {
				t.Fatal("serial leaked")
			}
		})
	}
}

func TestDECTImageInfoGuardRejectsForbiddenRequests(t *testing.T) {
	t.Setenv(HardwareWriteEnv, HardwareWriteAck)
	oldRisk := commandLineRiskAccepted.Load()
	commandLineRiskAccepted.Store(true)
	t.Cleanup(func() { commandLineRiskAccepted.Store(oldRisk) })
	for _, mutate := range []func([]byte){
		func(p []byte) { p[1] = 8 }, func(p []byte) { p[1] = 2 },
		func(p []byte) { p[4] = 0x86 }, func(p []byte) { p[4] = 0x47 },
		func(p []byte) { p[5] = 7 }, func(p []byte) { p[5] = 2 },
		func(p []byte) { p[6] = 1 }, func(p []byte) { p[6] = 2 },
		func(p []byte) { p[6] = 3 }, func(p []byte) { p[6] = 5 },
		func(p []byte) { p[7] = 3 }, func(p []byte) { p[63] = 1 },
	} {
		peer := &dectInfoPeer{}
		guard := &dectInfoReadOnlyIO{next: peer, validate: func() error { return nil }}
		packet := make([]byte, 64)
		copy(packet, []byte{5, 1, 0, 1, 0x46, 15, 0})
		mutate(packet)
		if err := guard.Write(context.Background(), packet); !errors.Is(err, errManagementNotSent) || len(peer.packets) != 0 {
			t.Fatal("forbidden request reached transport", packet, err)
		}
	}
	for _, field := range []int{1, 4, 5, 6} {
		for value := 0; value < 256; value++ {
			if field == 1 && (value == 1 || value == 10 || value == 3) || field == 4 && value == 0x46 || field == 5 && value == 15 || field == 6 && value == 0 {
				continue
			}
			peer := &dectInfoPeer{}
			guard := &dectInfoReadOnlyIO{next: peer, validate: func() error { return nil }}
			packet := make([]byte, 64)
			copy(packet, []byte{5, 1, 0, 1, 0x46, 15, 0})
			packet[field] = byte(value)
			if err := guard.Write(context.Background(), packet); !errors.Is(err, errManagementNotSent) || len(peer.packets) != 0 {
				t.Fatalf("forbidden field %d value %02x reached transport", field, value)
			}
		}
	}
	for _, length := range []int{0, 6, 7, 33, 63, 65} {
		peer := &dectInfoPeer{}
		guard := &dectInfoReadOnlyIO{next: peer, validate: func() error { return nil }}
		packet := make([]byte, length)
		copy(packet, []byte{5, 1, 0, 1, 0x46, 15, 0})
		if err := guard.Write(context.Background(), packet); !errors.Is(err, errManagementNotSent) || len(peer.packets) != 0 {
			t.Fatal("malformed canonical length accepted", length, err)
		}
	}
}

type blockedDECTInfoPeer struct{ dectInfoPeer }

func (p *blockedDECTInfoPeer) Read(ctx context.Context) ([]byte, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestDECTImageInfoBudgetCancellationAndState(t *testing.T) {
	t.Setenv("JABRIDGE_FIRMWARE_STATE_DIR", t.TempDir())
	risk := commandLineRiskAccepted.Load()
	_, _, device := newReporterDECT(false)
	peer := &blockedDECTInfoPeer{}
	start := time.Now()
	checks, err := inspectDECTImageInfo(context.Background(), device, peer, func() error { return nil }, time.Second, 5*time.Millisecond)
	if err != nil || len(checks) != 3 || len(peer.packets) != 1 || time.Since(start) > 250*time.Millisecond || checks[1].State != "NOT TESTED" || checks[2].State != "NOT TESTED" {
		t.Fatalf("budget or single attempt violated: %+v %v packets=%d", checks, err, len(peer.packets))
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	fresh := &dectInfoPeer{}
	checks, err = inspectDECTImageInfo(ctx, device, fresh, func() error { return nil }, time.Second, time.Second)
	if err != nil || len(checks) != 3 || len(fresh.packets) != 0 {
		t.Fatal("cancelled check sent traffic", checks, err)
	}
	entries, err := os.ReadDir(os.Getenv("JABRIDGE_FIRMWARE_STATE_DIR"))
	if err != nil || len(entries) != 0 || commandLineRiskAccepted.Load() != risk {
		t.Fatal("read experiment changed persistent state or permissions", entries, err)
	}
}

func TestDECTImageInfoRejectsUnsupportedOrChanged(t *testing.T) {
	for _, pid := range []uint16{0x1111, 0x1119, 0x1125, 0x1021, 0x1016, 0x24c9, 0x4051} {
		_, _, device := newReporterDECT(false)
		device.ProductID = pid
		peer := &dectInfoPeer{}
		if _, err := inspectDECTImageInfo(context.Background(), device, peer, func() error { return nil }, time.Second, time.Second); err == nil || len(peer.packets) != 0 {
			t.Fatal("unsupported PID reached transport", pid, err)
		}
	}
	for _, kind := range []string{"vendor", "dongle", "unbound"} {
		_, _, device := newReporterDECT(false)
		switch kind {
		case "vendor":
			device.VendorID = 0xffff
		case "dongle":
			device.ViaDongle = true
		case "unbound":
			device.attachment = nil
		}
		peer := &dectInfoPeer{}
		if _, err := inspectDECTImageInfo(context.Background(), device, peer, func() error { return nil }, time.Second, time.Second); err == nil || len(peer.packets) != 0 {
			t.Fatal("unsupported binding reached transport", kind, err)
		}
	}
	for _, at := range []int{1, 2, 3} {
		_, _, device := newReporterDECT(false)
		peer := &dectInfoPeer{}
		calls := 0
		validate := func() error {
			calls++
			if calls == at {
				return errors.New("replacement")
			}
			return nil // A later restored fingerprint must not salvage stale data.
		}
		checks, err := inspectDECTImageInfo(context.Background(), device, peer, validate, time.Second, time.Second)
		if !errors.Is(err, ErrDECTInspectionChanged) || checks != nil || len(peer.packets) > 1 {
			t.Fatal("changed device result or further queries escaped", at, checks, err)
		}
	}
}

func TestDECTImageInfoPublicFixtureMatchesRealInspection(t *testing.T) {
	_, _, device := newReporterDECT(false)
	checks, err := inspectDECTImageInfo(context.Background(), device, &dectInfoPeer{}, func() error { return nil }, time.Second, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	for i := range checks {
		checks[i].ElapsedMS = 0
	}
	data, err := json.MarshalIndent(checks, "", "  ")
	if err != nil || bytes.Contains(data, []byte(device.Serial)) {
		t.Fatal("public observation serialization failed or leaked", err)
	}
	expected, err := os.ReadFile("testdata/dect-image-info-public-result.json")
	if err != nil || strings.TrimSpace(string(expected)) != string(data) {
		t.Fatalf("public fixture does not match real GetInfo observations: %v\n%s", err, data)
	}
}

func TestDECTImageInfoGeneralizedNonLegacyBases(t *testing.T) {
	for _, tc := range []struct {
		name          string
		pid           uint16
		wantAddresses []byte
		baseImage     uint32
		wantBaseHex   string
	}{
		{"engage75-se-1142", 0x1142, []byte{1, 10, 3}, 0x0b0e1111, "0b0e:1111"},
		{"engage65-1123", 0x1123, []byte{1, 10}, 0x0b0e1119, "0b0e:1119"},
		{"engage45-se-1126", 0x1126, []byte{1, 10}, 0x0b0e1125, "0b0e:1125"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !DECTImageInfoSupported(tc.pid) {
				t.Fatalf("DECTImageInfoSupported(0x%04x) = false, want true", tc.pid)
			}
			_, _, device := newReporterDECT(false)
			device.ProductID = tc.pid
			peer := &profiledDECTInfoPeer{baseImage: tc.baseImage}
			checks, err := inspectDECTImageInfo(context.Background(), device, peer, func() error { return nil }, 100*time.Millisecond, time.Second)
			if err != nil {
				t.Fatalf("inspectDECTImageInfo(0x%04x) failed: %v", tc.pid, err)
			}
			if len(checks) != len(tc.wantAddresses) {
				t.Fatalf("len(checks) = %d, want %d (%+v)", len(checks), len(tc.wantAddresses), checks)
			}
			var gotAddresses []byte
			for _, pkt := range peer.packets {
				gotAddresses = append(gotAddresses, pkt[1])
			}
			if !reflect.DeepEqual(gotAddresses, tc.wantAddresses) {
				t.Fatalf("queried addresses = %v, want %v", gotAddresses, tc.wantAddresses)
			}
			if checks[0].State != "INFO" || !strings.Contains(checks[0].Detail, "expected image "+tc.wantBaseHex) {
				t.Fatalf("unexpected base check: %+v", checks[0])
			}
		})
	}

	// Verify Engage 65 guard actively rejects address 3 before transport.
	peer := &dectInfoPeer{}
	guard := &dectInfoReadOnlyIO{next: peer, validate: func() error { return nil }, allowedAddresses: []byte{1, 10}}
	pkt := make([]byte, 64)
	copy(pkt, []byte{5, 3, 0, 1, 0x46, 15, 0})
	if err := guard.Write(context.Background(), pkt); !errors.Is(err, errManagementNotSent) || len(peer.packets) != 0 {
		t.Fatalf("Engage 65 GetInfo guard allowed address 3: err=%v packets=%d", err, len(peer.packets))
	}
}

type profiledDECTInfoPeer struct {
	dectInfoPeer
	baseImage uint32
}

func (p *profiledDECTInfoPeer) Write(ctx context.Context, request []byte) error {
	if err := p.dectInfoPeer.Write(ctx, request); err != nil {
		return err
	}
	if request[1] == 1 && len(p.queue) > 0 && len(p.queue[len(p.queue)-1]) >= 11 {
		binary.LittleEndian.PutUint32(p.queue[len(p.queue)-1][7:11], p.baseImage)
	}
	return nil
}

func TestDecodeSitelInfo20ByteTriplet(t *testing.T) {
	// Real Engage 75 SE (0b0e:1142) headset (5.19.3) address 10 runtime GetInfo reply.
	raw := []byte{
		0x16, 0x11, 0x0e, 0x0b, // ID: 0x0b0e1116
		0x00, 0x01, 0x00, 0x00, // ImageInfoOffset: 0x100
		0x00, 0x10, 0x00, 0x00, // SectorSize: 4096
		0xf6, 0x03, 0x00, 0x00, // WriteSize: 1014
		0x01,             // Mode: 1 (Main)
		0x05, 0x13, 0x03, // Version: 5.19.3
	}
	info, err := decodeSitelInfo(raw)
	if err != nil {
		t.Fatalf("decodeSitelInfo(20-byte 5.19.3) failed: %v", err)
	}
	if info.ID != 0x0b0e1116 || info.ImageInfoOffset != 0x100 || info.SectorSize != 4096 || info.WriteSize != 1014 || info.Mode != 1 || info.VersionTriplet != "5.19.3" {
		t.Fatalf("unexpected decoded info: %+v", info)
	}

	// Patch-only non-zero version (0.0.1) must not trigger legacy 4096 -> 65536 rewrite.
	patchOnly := bytes.Clone(raw)
	patchOnly[17], patchOnly[18], patchOnly[19] = 0, 0, 1
	info, err = decodeSitelInfo(patchOnly)
	if err != nil || info.SectorSize != 4096 || info.VersionTriplet != "0.0.1" {
		t.Fatalf("unexpected 0.0.1 decode: %+v %v", info, err)
	}

	// All-zero 20-byte version still applies legacy 4096 -> 65536 normalization.
	allZero := bytes.Clone(raw)
	allZero[17], allZero[18], allZero[19] = 0, 0, 0
	info, err = decodeSitelInfo(allZero)
	if err != nil || info.SectorSize != 65536 || info.VersionTriplet != "0.0.0" {
		t.Fatalf("unexpected 0.0.0 decode: %+v %v", info, err)
	}

	for _, badLen := range []int{0, 16, 18, 21} {
		if _, err := decodeSitelInfo(make([]byte, badLen)); err == nil {
			t.Fatalf("decodeSitelInfo accepted invalid length %d", badLen)
		}
	}

	// Verify inspectDECTImageInfo formats the 3-byte version on 20-byte headset replies.
	_, _, device := newReporterDECT(false)
	device.ProductID = 0x1142
	peer := &captured20ByteDECTInfoPeer{headsetPayload: raw}
	checks, err := inspectDECTImageInfo(context.Background(), device, peer, func() error { return nil }, 100*time.Millisecond, time.Second)
	if err != nil || len(checks) != 3 {
		t.Fatalf("inspectDECTImageInfo failed: %+v %v", checks, err)
	}
	if checks[1].State != "INFO" || !strings.Contains(checks[1].Detail, "measured runtime GetInfo image ID 0b0e:1116; mode 1; sector 4096 bytes; write block 1014 bytes; version 5.19.3;") {
		t.Fatalf("unexpected headset observation: %+v", checks[1])
	}
}

type captured20ByteDECTInfoPeer struct {
	queue          [][]byte
	headsetPayload []byte
}

func (p *captured20ByteDECTInfoPeer) Write(_ context.Context, request []byte) error {
	address := request[1]
	if address != 10 {
		p.queue = append(p.queue, []byte{5, 0, address, request[3], 0xc5, 0xfe})
		return nil
	}
	reply := append([]byte{5, 0, address, request[3], 0xc0 | byte(6+len(p.headsetPayload)), 15, 0}, p.headsetPayload...)
	p.queue = append(p.queue, reply)
	return nil
}

func (p *captured20ByteDECTInfoPeer) Read(context.Context) ([]byte, error) {
	if len(p.queue) == 0 {
		return nil, errors.New("fixture has no reply")
	}
	reply := p.queue[0]
	p.queue = p.queue[1:]
	return reply, nil
}
