package firmware

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

type dectIdentityFaultIO struct {
	peer             *engage75ManagementPeer
	address, op      byte
	occurrence, seen int
	fault            string
	readTimeout      bool
}

func (p *dectIdentityFaultIO) Write(ctx context.Context, packet []byte) error {
	match := len(packet) > 6 && packet[1] == p.address && packet[6] == p.op
	if match {
		p.seen++
	}
	match = match && p.seen == p.occurrence
	if match {
		switch p.fault {
		case "timeout":
			return context.DeadlineExceeded
		case "read-timeout":
			p.readTimeout = true
			return nil
		case "nak":
			return errSitelRejected
		case "transport":
			return errors.New("fixture transport failure")
		}
	}
	if err := p.peer.Write(ctx, packet); err != nil {
		return err
	}
	if match && p.fault == "extra-byte" {
		i := len(p.peer.queue) - 1
		p.peer.queue[i][4]++
		p.peer.queue[i] = append(p.peer.queue[i], 0)
	}
	return nil
}
func (p *dectIdentityFaultIO) Read(ctx context.Context) ([]byte, error) {
	if p.readTimeout {
		<-ctx.Done()
		p.readTimeout = false
		return nil, ctx.Err()
	}
	return p.peer.Read(ctx)
}

func TestDECTIdentityErrorsNameComponent(t *testing.T) {
	for _, tc := range []struct {
		name        string
		address, op byte
		occurrence  int
		fault       string
		want        []string
		dock        bool
	}{
		{"headset-timeout", 10, 0x11, 1, "timeout", []string{"headset", "address 10", "0x11", "timeout"}, false},
		{"base-second-PID", 1, 0x11, 2, "extra-byte", []string{"base", "address 1", "0x11", "3 bytes, expected 2"}, false},
		{"display-version-rejected", 3, 3, 1, "nak", []string{"engage 75 display identity:", "display", "address 3", "0x03", "rejected"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			archive := syntheticEngage75Archive()
			w := newEngage75World(archive, 0x35)
			io := &dectIdentityFaultIO{peer: &engage75ManagementPeer{world: w}, address: tc.address, op: tc.op, occurrence: tc.occurrence, fault: tc.fault}
			_, err := (&sitelRuntime{io: io}).identifyDECT(context.Background(), w.base.device(), archive)
			if err == nil {
				t.Fatal("fault was accepted")
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("missing %q in %v", want, err)
				}
			}
			if strings.Contains(err.Error(), "dock") != tc.dock {
				t.Error("dock advice attributed to wrong component", err)
			}
			if tc.fault == "timeout" && !errors.Is(err, context.DeadlineExceeded) {
				t.Error("identity lost underlying timeout", err)
			}
			if tc.fault == "nak" && !errors.Is(err, errSitelRejected) {
				t.Error("identity lost rejection cause", err)
			}
			if w.entries != 0 || len(w.boots) != 0 || w.saved != nil || w.base.erases+w.head.erases+w.mmi.erases != 0 {
				t.Fatal("identity check changed firmware or recovery")
			}
		})
	}
}

type dectTranscriptIO struct {
	next    csrStageIO
	packets [][]byte
}

func (p *dectTranscriptIO) Write(ctx context.Context, data []byte) error {
	p.packets = append(p.packets, append([]byte(nil), data...))
	return p.next.Write(ctx, data)
}
func (p *dectTranscriptIO) Read(ctx context.Context) ([]byte, error) { return p.next.Read(ctx) }

func TestDECTInspectionKeepsStrictIdentityAndContinues(t *testing.T) {
	for _, tc := range []struct {
		addr, op    byte
		n           int
		fault, role string
	}{
		{10, 0x11, 1, "read-timeout", "headset"}, {1, 0x11, 2, "read-timeout", "base"},
		{1, 0x11, 2, "extra-byte", "base"}, {10, 3, 1, "nak", "headset"},
		{3, 3, 1, "nak", "display"}, {10, 2, 1, "transport", "headset"},
	} {
		t.Run(fmt.Sprintf("%d/%d/%s", tc.addr, tc.op, tc.fault), func(t *testing.T) {
			archive := syntheticEngage75Archive()
			w := newEngage75World(archive, 0x35)
			fault := &dectIdentityFaultIO{peer: &engage75ManagementPeer{world: w}, address: tc.addr, op: tc.op, occurrence: tc.n, fault: tc.fault}
			transcript := &dectTranscriptIO{next: fault}
			report, err := inspectDECTComponents(context.Background(), w.base.device(), transcript, func() error { return nil }, time.Millisecond, 100*time.Millisecond)
			if err != nil || report.IdentityPassed {
				t.Fatalf("fault accepted or report lost: %+v %v", report, err)
			}
			for _, want := range []string{tc.role, fmt.Sprintf("address %d", tc.addr), fmt.Sprintf("0x%02x", tc.op)} {
				if !strings.Contains(report.InstallerIdentity, want) {
					t.Error("wrong stop", report.InstallerIdentity, want)
				}
			}
			display, radio := false, false
			for _, check := range report.Checks {
				display = display || check.Role == "display"
				radio = radio || check.Role == "radio"
			}
			if !display || !radio {
				t.Fatal("independent components omitted")
			}
			counts := map[[2]byte]int{}
			for _, packet := range transcript.packets {
				if packet[4] != 0x46 || packet[5] != 2 || !allowedDECTIdentityQuery(packet[1], packet[6], w.base.device().Serial != "") {
					t.Fatal("non-read packet", packet[:7])
				}
				counts[[2]byte{packet[1], packet[6]}]++
			}
			for key, count := range counts {
				limit := 1
				if key[1] == 0x11 && (key[0] == 1 || key[0] == 8) {
					limit = 2
				}
				if count > limit {
					t.Fatal("step resent", key, count)
				}
			}
			if w.entries != 0 || len(w.boots) != 0 || w.saved != nil || w.base.erases+w.head.erases+w.mmi.erases != 0 {
				t.Fatal("inspection changed firmware")
			}
		})
	}
}

func TestDECTInspectionSuccessfulAttemptAndSerialRedaction(t *testing.T) {
	w := newEngage75World(syntheticEngage75Archive(), 0x35)
	w.headSerial = "PRIVATE_COMPONENT_SERIAL"
	device := w.base.device()
	device.Serial = "PRIVATE_USB_SERIAL"
	transcript := &dectTranscriptIO{next: &engage75ManagementPeer{world: w}}
	report, err := inspectDECTComponents(context.Background(), device, transcript, func() error { return nil }, time.Millisecond, 100*time.Millisecond)
	if err != nil || !report.IdentityPassed {
		t.Fatalf("valid attempt refused: %+v %v", report, err)
	}
	if strings.Contains(fmt.Sprint(report), "PRIVATE_") {
		t.Fatal("serial leaked")
	}
	counts := map[[2]byte]int{}
	for _, p := range transcript.packets {
		counts[[2]byte{p[1], p[6]}]++
	}
	if counts[[2]byte{1, 0x11}] != 2 || counts[[2]byte{8, 0x11}] != 0 || counts[[2]byte{1, 1}] != 0 {
		t.Fatal("base query plan changed", counts)
	}
	if w.saved != nil || w.entries != 0 {
		t.Fatal("inspection prepared an installation")
	}
}

func TestDECTInspectionRejectsCommandsBeforeWriting(t *testing.T) {
	for _, change := range []string{"class", "flags", "op", "address"} {
		t.Run(change, func(t *testing.T) {
			w := newEngage75World(syntheticEngage75Archive(), 0x35)
			record := &dectTranscriptIO{next: &engage75ManagementPeer{world: w}}
			guard := &dectReadOnlyIO{next: record, validate: func() error { return nil }}
			p := make([]byte, 64)
			copy(p, []byte{5, 1, 0, 1, 0x46, 2, 0x11})
			switch change {
			case "class":
				p[5] = 7
			case "flags":
				p[4] = 0x86
			case "op":
				p[6] = 0x80
			case "address":
				p[1] = 4
			}
			if err := guard.Write(context.Background(), p); !errors.Is(err, errManagementNotSent) || len(record.packets) != 0 {
				t.Fatal("unsafe query reached IO", err)
			}
		})
	}
}

func TestDECTInspectionDiscardsEverChangedDevice(t *testing.T) {
	w := newEngage75World(syntheticEngage75Archive(), 0x35)
	count := 0
	record := &dectTranscriptIO{next: &engage75ManagementPeer{world: w}}
	report, err := inspectDECTComponents(context.Background(), w.base.device(), record, func() error {
		count++
		if count == 5 {
			return errors.New("changed")
		}
		return nil
	}, time.Millisecond, 100*time.Millisecond)
	if !errors.Is(err, ErrDECTInspectionChanged) || report.InstallerIdentity != "" || len(report.Checks) != 0 {
		t.Fatal("changed device kept a verdict", report, err)
	}
	if len(record.packets) > 2 {
		t.Fatal("queries continued after replacement", len(record.packets))
	}
}

func TestDECTInspectionRejectsUnsupportedWithoutIO(t *testing.T) {
	for _, pid := range []uint16{0x1111, 0x2e57, 0x24c9, 0xffff} {
		calls := 0
		_, err := inspectDECTComponents(context.Background(), USBDevice{VendorID: JabraVendorID, ProductID: pid}, nil, func() error { calls++; return nil }, time.Second, time.Second)
		if err == nil || calls != 0 {
			t.Fatal("unsupported target reached binding", pid, calls)
		}
	}
}

func TestDECTReadinessErrorRetainsFirstAndLast(t *testing.T) {
	n := 0
	_, err := retryDECTIdentity(context.Background(), func(context.Context) (sitelDECTIdentity, error) {
		n++
		if n == 1 {
			return sitelDECTIdentity{}, dectFailure("headset", 10, 0x11, context.DeadlineExceeded)
		}
		return sitelDECTIdentity{}, dectFailure("base", 1, 0x11, errors.New("transport"))
	}, func(context.Context) error {
		if n == 2 {
			return context.DeadlineExceeded
		}
		return nil
	})
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "first failure: DECT headset (address 10)") || !strings.Contains(err.Error(), "last failure: DECT base (address 1)") {
		t.Fatal("readiness lost its earlier cause", err)
	}
}

func TestDECTProductIDDecoderKeepsExactGuard(t *testing.T) {
	for _, tc := range []struct {
		data  []byte
		valid bool
	}{{nil, false}, {[]byte{0x13}, false}, {[]byte{0x13, 0x11}, true}, {[]byte{0x13, 0x11, 0}, false}, {[]byte{0, 0}, false}, {[]byte{255, 255}, false}} {
		_, err := decodeDECTProductID(tc.data)
		if (err == nil) != tc.valid {
			t.Fatal("product ID guard changed", len(tc.data), tc.valid, err)
		}
	}
}
func TestDECTInspectionBudgetAndRiskState(t *testing.T) {
	state := t.TempDir()
	t.Setenv("JABRIDGE_FIRMWARE_STATE_DIR", state)
	risk := commandLineRiskAccepted.Load()
	w := newEngage75World(syntheticEngage75Archive(), 0x35)
	fault := &dectIdentityFaultIO{peer: &engage75ManagementPeer{world: w}, address: 1, op: 0x11, occurrence: 1, fault: "read-timeout"}
	record := &dectTranscriptIO{next: fault}
	start := time.Now()
	report, err := inspectDECTComponents(context.Background(), w.base.device(), record, func() error { return nil }, time.Second, 5*time.Millisecond)
	if err != nil || report.IdentityPassed || time.Since(start) > 250*time.Millisecond || len(record.packets) != 1 {
		t.Fatal("inspection exceeded budget or replayed", err, time.Since(start), len(record.packets))
	}
	if commandLineRiskAccepted.Load() != risk {
		t.Fatal("inspection changed hardware-write risk state")
	}
	entries, err := os.ReadDir(state)
	if err != nil || len(entries) != 0 {
		t.Fatal("inspection created a recovery file", entries, err)
	}
}
func TestDECTInspectionReportsMissingRadioWithoutInventingIdentity(t *testing.T) {
	w := newEngage75World(syntheticEngage75Archive(), 0x35)
	w.radioVersion = ""
	report, err := inspectDECTComponents(context.Background(), w.base.device(), &engage75ManagementPeer{world: w}, func() error { return nil }, time.Millisecond, 100*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, check := range report.Checks {
		if check.Role == "radio" {
			found = true
			if check.State == "PASS" {
				t.Fatal("missing radio marked as read", check)
			}
		}
	}
	if !found {
		t.Fatal("radio observation missing")
	}
}

type genericDECTManagementPeer struct {
	world       *sitelDECTWorld
	queue       [][]byte
	rejectOps   map[[2]byte]bool
	headVersion string
}

func (p *genericDECTManagementPeer) Write(ctx context.Context, packet []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(packet) != 64 || packet[0] != 5 || packet[5] != 2 || packet[4] != 0x46 {
		return errors.New("unexpected DECT management query")
	}
	address, op := packet[1], packet[6]
	if p.rejectOps[[2]byte{address, op}] {
		p.queue = append(p.queue, []byte{5, 0, address, packet[3], 0xc5, 0xfe})
		return nil
	}
	var endpoint *sitelTestDevice
	switch address {
	case 1:
		endpoint = p.world.base
	case 10:
		endpoint = p.world.head
	case 2:
		endpoint = p.world.usb
	}
	if endpoint == nil {
		return fmt.Errorf("unexpected DECT address %d", address)
	}
	var data []byte
	switch op {
	case 0x11:
		data = []byte{byte(endpoint.pid), byte(endpoint.pid >> 8)}
	case 0x13:
		data = []byte{byte(endpoint.bootPID), byte(endpoint.bootPID >> 8)}
	case 0x14:
		data = []byte{4}
	case 1:
		s := fmt.Sprintf("component-%d", address)
		if address == 10 {
			s = p.world.headSerial
		}
		data = append([]byte{byte(len(s))}, []byte(s)...)
	case 2:
		data = []byte{1, 2, address}
	case 3:
		v := endpoint.version
		if address == 10 && p.headVersion != "" {
			v = p.headVersion
		}
		data = append([]byte{byte(len(v))}, []byte(v)...)
	case 0x22:
		data = []byte{1}
	case 0x21:
		v := "5.17.1"
		data = append([]byte{byte(len(v))}, []byte(v)...)
	default:
		return fmt.Errorf("unexpected DECT op 0x%02x", op)
	}
	reply := append([]byte{5, 0, address, packet[3], 0xc0 | byte(6+len(data)), 2, op}, data...)
	p.queue = append(p.queue, reply)
	return nil
}

func (p *genericDECTManagementPeer) Read(ctx context.Context) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(p.queue) == 0 {
		return nil, errors.New("generic DECT peer has no queued reply")
	}
	reply := p.queue[0]
	p.queue = p.queue[1:]
	return reply, nil
}

func TestDECTInspectionGeneralizedProfilesAndRoles(t *testing.T) {
	for _, tc := range []struct {
		pid         uint16
		supported   bool
		role3       string
		role2       string
		wantDisplay bool
	}{
		{0x1113, true, "display controller", "radio", true},
		{0x1142, true, "display controller", "radio", true},
		{0x1123, true, "", "", false},
		{0x114f, true, "", "", false},
		{0x1126, true, "", "", false},
		{0x1021, true, "", "", false},
		{0x1016, true, "", "USB controller", false},
		{0x1111, false, "", "", false},
		{0x1119, false, "", "", false},
		{0x2e57, false, "", "", false},
	} {
		if got := DECTInspectionSupported(tc.pid); got != tc.supported {
			t.Fatalf("DECTInspectionSupported(0x%04x) = %v, want %v", tc.pid, got, tc.supported)
		}
		if got := DECTComponentRole(tc.pid, 3); got != tc.role3 {
			t.Fatalf("DECTComponentRole(0x%04x, 3) = %q, want %q", tc.pid, got, tc.role3)
		}
		if got := DECTComponentRole(tc.pid, 2); got != tc.role2 {
			t.Fatalf("DECTComponentRole(0x%04x, 2) = %q, want %q", tc.pid, got, tc.role2)
		}
	}

	// Engage 65 (0x1123): passes cleanly, skips display/radio/base-resources, enforces profile allowlist.
	w65 := makeSitelDECTWorld(sitelDECTProfiles[1])
	w65.base.pid = 0x1123
	dev65 := w65.base.device()
	transcript65 := &dectTranscriptIO{next: &genericDECTManagementPeer{world: w65}}
	report65, err := inspectDECTComponents(context.Background(), dev65, transcript65, func() error { return nil }, time.Millisecond, 200*time.Millisecond)
	if err != nil || !report65.IdentityPassed {
		t.Fatalf("Engage 65 inspection failed: %+v %v", report65, err)
	}
	for _, p := range transcript65.packets {
		if p[1] == 3 || p[1] == 2 {
			t.Fatalf("Engage 65 queried Engage-75-only address %d", p[1])
		}
		if p[1] == 1 && (p[6] == 9 || p[6] == 6 || p[6] == 7) {
			t.Fatalf("Engage 65 queried Engage-75-only base op 0x%02x", p[6])
		}
	}
	// Engage 65 3.4.1 headset rejecting 0x11/0x13 while answering version 3.4.1
	// passes normal identity; child DeviceIds are verified in bootloader mode.
	peer65Old := &genericDECTManagementPeer{
		world:       w65,
		rejectOps:   map[[2]byte]bool{{10, 0x11}: true, {10, 0x13}: true},
		headVersion: "3.4.1",
	}
	report65Old, err := inspectDECTComponents(context.Background(), dev65, peer65Old, func() error { return nil }, time.Millisecond, 200*time.Millisecond)
	if err != nil || !report65Old.IdentityPassed {
		t.Fatalf("Engage 65 old headset with deferred 0x11/0x13 should pass normal identity: %+v %v", report65Old, err)
	}
	if !strings.Contains(report65Old.HeadsetPresence, "docked per its version reply") {
		t.Fatalf("Engage 65 old headset summary missing presence evidence: %+v", report65Old)
	}

	// Engage 75 SE (0x1142): display version NAK still blocks, while display 0x11 NAK is deferred.
	w75SE := newEngage75World(syntheticEngage75Archive(), 0x35)
	w75SE.base.pid = 0x1142
	dev75SE := w75SE.base.device()
	report75SE, err := inspectDECTComponents(context.Background(), dev75SE, &dectIdentityFaultIO{peer: &engage75ManagementPeer{world: w75SE}, address: 3, op: 3, occurrence: 1, fault: "nak"}, func() error { return nil }, time.Millisecond, 200*time.Millisecond)
	if err != nil || report75SE.IdentityPassed || !strings.Contains(report75SE.InstallerIdentity, "display (address 3) version (0x03): rejected") {
		t.Fatalf("Engage 75 SE display version NAK not reported accurately: %+v %v", report75SE, err)
	}

	// Legacy Pro 9450 (0x1021) and Pro 920 (0x1016): tolerate legacy optional NAKs and omit sound prompts.
	for _, idx := range []int{2, 3} {
		profile := sitelDECTProfiles[idx]
		w := makeSitelDECTWorld(profile)
		peer := &genericDECTManagementPeer{
			world: w,
			rejectOps: map[[2]byte]bool{
				{1, 0x13}:  true,
				{1, 0x14}:  true,
				{10, 1}:    true,
				{10, 0x13}: true,
			},
		}
		if profile.USBImagePID != 0 {
			peer.rejectOps[[2]byte{2, 1}] = true
			peer.rejectOps[[2]byte{2, 0x13}] = true
		}
		record := &dectTranscriptIO{next: peer}
		report, err := inspectDECTComponents(context.Background(), w.base.device(), record, func() error { return nil }, time.Millisecond, 200*time.Millisecond)
		if err != nil || !report.IdentityPassed {
			t.Fatalf("%s legacy inspection failed: %+v %v", profile.Name, report, err)
		}
		sawUSB := false
		for _, p := range record.packets {
			if p[6] == 0x21 || p[6] == 0x22 {
				t.Fatalf("%s legacy inspection queried sound prompts op 0x%02x", profile.Name, p[6])
			}
			if p[1] == 2 {
				sawUSB = true
			}
		}
		if (profile.USBImagePID != 0) != sawUSB {
			t.Fatalf("%s USB controller query mismatch: sawUSB=%v", profile.Name, sawUSB)
		}
	}

	// Profile-scoped read-only guard refuses Engage-75-only addresses on Engage 65.
	p65 := sitelDECTProfiles[1]
	guard65 := &dectReadOnlyIO{next: &dectTranscriptIO{next: &genericDECTManagementPeer{world: w65}}, validate: func() error { return nil }, profile: &p65}
	for _, bad := range [][2]byte{{3, 0x11}, {2, 3}, {1, 9}} {
		pkt := make([]byte, 64)
		copy(pkt, []byte{5, bad[0], 0, 1, 0x46, 2, bad[1]})
		if err := guard65.Write(context.Background(), pkt); !errors.Is(err, errManagementNotSent) {
			t.Fatalf("Engage 65 guard allowed %v: %v", bad, err)
		}
	}
}

func TestDECTReadinessGuidanceCoversAllComponents(t *testing.T) {
	for _, tc := range []struct {
		role        string
		address, op byte
	}{
		{"headset", 10, 0x11},
		{"display", 3, 0x11},
		{"base", 1, 0x14},
	} {
		t.Run(tc.role, func(t *testing.T) {
			_, err := retryDECTIdentity(context.Background(), func(context.Context) (sitelDECTIdentity, error) {
				return sitelDECTIdentity{}, dectFailure(tc.role, tc.address, tc.op, errSitelRejected)
			}, func(context.Context) error {
				return context.DeadlineExceeded
			})
			if err == nil || !strings.Contains(err.Error(), "Run jabridge debug for a read-only component check.") {
				t.Fatalf("missing debug guidance for %s failure: %v", tc.role, err)
			}
		})
	}
}
