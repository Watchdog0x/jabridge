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

func TestAwaitCSRReattachReportsPermissionAndReadErrors(t *testing.T) {
	original := USBDevice{SysPath: "/sys/bus/usb/devices/1-2", VendorID: JabraVendorID, ProductID: 0x24b7, Serial: "SN123"}

	t.Run("permission error after return points to jabridge setup", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		waits := 0
		err := awaitCSRReattach(ctx, original, "1.5.7", csrReattachSteps{
			originalGone: func() bool { return true },
			enumerate:    func() ([]USBDevice, error) { return []USBDevice{original}, nil },
			readVersion: func(_ USBDevice, timeout time.Duration) (string, error) {
				if timeout <= 0 {
					t.Fatalf("non-positive read timeout: %v", timeout)
				}
				return "", fmt.Errorf("selected USB device has no readable management interface: %w", os.ErrPermission)
			},
			wait: func(context.Context) error {
				waits++
				if waits >= 2 {
					return context.DeadlineExceeded
				}
				return nil
			},
		})
		if !errors.Is(err, errCSRCommitUnconfirmed) || !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), "jabridge setup") {
			t.Fatalf("permission reattach err = %v", err)
		}
	})

	t.Run("transient permission error clears when udev catches up", func(t *testing.T) {
		attempts := 0
		err := awaitCSRReattach(context.Background(), original, "1.5.7", csrReattachSteps{
			originalGone: func() bool { return true },
			enumerate:    func() ([]USBDevice, error) { return []USBDevice{original}, nil },
			readVersion: func(_ USBDevice, timeout time.Duration) (string, error) {
				if timeout <= 0 {
					t.Fatalf("non-positive read timeout without ctx deadline: %v", timeout)
				}
				attempts++
				if attempts == 1 {
					return "", os.ErrPermission
				}
				return "1.5.7", nil
			},
			wait: func(context.Context) error { return nil },
		})
		if err != nil || attempts != 2 {
			t.Fatalf("transient permission recovery = %v (attempts=%d)", err, attempts)
		}
	})

	t.Run("generic read error after return reports unreadable instead of no reboot", func(t *testing.T) {
		readErr := errors.New("hidraw read timeout")
		err := awaitCSRReattach(context.Background(), original, "1.5.7", csrReattachSteps{
			originalGone: func() bool { return true },
			enumerate:    func() ([]USBDevice, error) { return []USBDevice{original}, nil },
			readVersion:  func(USBDevice, time.Duration) (string, error) { return "", readErr },
			wait:         func(context.Context) error { return context.DeadlineExceeded },
		})
		if !errors.Is(err, errCSRCommitUnconfirmed) || !errors.Is(err, readErr) || !strings.Contains(err.Error(), "could not be read") {
			t.Fatalf("generic read err = %v", err)
		}
	})

	t.Run("device never detaching reports did not reboot and keeps recovery record", func(t *testing.T) {
		err := awaitCSRReattach(context.Background(), original, "1.5.7", csrReattachSteps{
			originalGone: func() bool { return false },
			enumerate:    func() ([]USBDevice, error) { t.Fatal("should not enumerate while original present"); return nil, nil },
			readVersion:  func(USBDevice, time.Duration) (string, error) { return "", nil },
			wait:         func(context.Context) error { return context.DeadlineExceeded },
		})
		if !errors.Is(err, errCSRCommitUnconfirmed) || !strings.Contains(err.Error(), "did not reboot") {
			t.Fatalf("no-reboot err = %v", err)
		}
	})

	t.Run("old firmware version fails immediately without errCSRCommitUnconfirmed", func(t *testing.T) {
		err := awaitCSRReattach(context.Background(), original, "1.5.7", csrReattachSteps{
			originalGone: func() bool { return true },
			enumerate:    func() ([]USBDevice, error) { return []USBDevice{original}, nil },
			readVersion:  func(USBDevice, time.Duration) (string, error) { return "1.3.8", nil },
			wait:         func(context.Context) error { t.Fatal("should fail immediately on version mismatch"); return nil },
		})
		if err == nil || errors.Is(err, errCSRCommitUnconfirmed) || !strings.Contains(err.Error(), "1.3.8") {
			t.Fatalf("version mismatch err = %v", err)
		}
	})

	t.Run("different serial on same USB port fails immediately", func(t *testing.T) {
		other := original
		other.Serial = "OTHER_SERIAL"
		err := awaitCSRReattach(context.Background(), original, "1.5.7", csrReattachSteps{
			originalGone: func() bool { return true },
			enumerate:    func() ([]USBDevice, error) { return []USBDevice{other}, nil },
			readVersion:  func(USBDevice, time.Duration) (string, error) { t.Fatal("must not query wrong serial"); return "", nil },
			wait:         func(context.Context) error { return nil },
		})
		if err == nil || !strings.Contains(err.Error(), "different serial") {
			t.Fatalf("wrong serial err = %v", err)
		}
	})
}

func TestConfirmCSRCommitRecord(t *testing.T) {
	prev := firmwareRecoveryState{
		Phase:                csrOTACommitting,
		USBPort:              "1-2",
		TargetIdentitySHA256: strings.Repeat("a", 64),
	}
	nextAttachment := strings.Repeat("b", 64)

	t.Run("refuses empty or unchanged attachment without querying device", func(t *testing.T) {
		for _, att := range []string{"", prev.TargetIdentitySHA256} {
			called := false
			installed, err := confirmCSRCommitRecord(prev, att, func() (string, error) {
				called = true
				return "1.5.7", nil
			}, "1.5.7")
			if installed || !errors.Is(err, errCSRCommitUnconfirmed) || called {
				t.Fatalf("attachment=%q -> installed=%v err=%v called=%v", att, installed, err, called)
			}
		}
	})

	t.Run("confirms matching version after reconnect", func(t *testing.T) {
		installed, err := confirmCSRCommitRecord(prev, nextAttachment, func() (string, error) {
			return "1.5.7", nil
		}, "1.5.7")
		if err != nil || !installed {
			t.Fatalf("matching version = (%v, %v)", installed, err)
		}
	})

	t.Run("returns false when reconnected device still has older version", func(t *testing.T) {
		installed, err := confirmCSRCommitRecord(prev, nextAttachment, func() (string, error) {
			return "1.3.8", nil
		}, "1.5.7")
		if err != nil || installed {
			t.Fatalf("old version = (%v, %v)", installed, err)
		}
	})

	t.Run("wraps permission error from version read", func(t *testing.T) {
		installed, err := confirmCSRCommitRecord(prev, nextAttachment, func() (string, error) {
			return "", os.ErrPermission
		}, "1.5.7")
		if installed || !errors.Is(err, errCSRCommitUnconfirmed) || !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), "jabridge setup") {
			t.Fatalf("unreadable reconnect = (%v, %v)", installed, err)
		}
	})
}

func TestCSROTACommitRecoveryStateRoundTripAndValidation(t *testing.T) {
	t.Setenv("JABRIDGE_FIRMWARE_STATE_DIR", t.TempDir())
	valid := firmwareRecoveryState{
		FormatVersion:        firmwareRecoveryStateVersion,
		ArchiveSHA256:        strings.Repeat("1", 64),
		ProductName:          "Jabra Evolve2 85",
		FirmwareVersion:      "1.5.7",
		TargetUSBPIDs:        []string{"0x24b7"},
		Attempt:              1,
		USBPort:              "1-2",
		Phase:                csrOTACommitting,
		TargetIdentitySHA256: strings.Repeat("a", 64),
	}
	if err := saveFirmwareRecoveryState(valid); err != nil {
		t.Fatalf("save valid csr-ota-committing state: %v", err)
	}
	loaded, err := loadFirmwareRecoveryState()
	if err != nil || loaded.Phase != csrOTACommitting || loaded.TargetIdentitySHA256 != valid.TargetIdentitySHA256 {
		t.Fatalf("load valid state = (%+v, %v)", loaded, err)
	}

	for _, tc := range []struct {
		name  string
		alter func(*firmwareRecoveryState)
	}{
		{"non-zero protocol", func(s *firmwareRecoveryState) { s.Protocol = 7 }},
		{"missing USB port", func(s *firmwareRecoveryState) { s.USBPort = "" }},
		{"empty attachment digest", func(s *firmwareRecoveryState) { s.TargetIdentitySHA256 = "" }},
		{"short attachment digest", func(s *firmwareRecoveryState) { s.TargetIdentitySHA256 = "abcd" }},
		{"non-hex attachment digest", func(s *firmwareRecoveryState) { s.TargetIdentitySHA256 = strings.Repeat("z", 64) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := valid
			tc.alter(&bad)
			if err := saveFirmwareRecoveryState(bad); err != nil {
				t.Fatalf("save bad fixture: %v", err)
			}
			if _, err := loadFirmwareRecoveryState(); err == nil {
				t.Fatalf("invalid csr-ota-committing state (%s) was accepted", tc.name)
			}
		})
	}
}

func TestCsrOtaUpdaterRecordCommitOrderAndAbort(t *testing.T) {
	opts := CsrOtaOptions{AckTimeout: time.Millisecond, EraseTimeout: time.Millisecond, VerifyTimeout: time.Millisecond, ReattachWait: time.Millisecond}

	t.Run("recordCommit runs before writeDfuFromSquif", func(t *testing.T) {
		transport := &commitTransport{mode: "ack"}
		updater := NewCsrOtaUpdater(transport, opts, 64, 8, 0x24b7)
		var order []string
		updater.recordCommit = func() error {
			if transport.committed {
				t.Fatal("recordCommit ran after writeDfuFromSquif was already sent")
			}
			order = append(order, "recordCommit")
			return nil
		}
		updater.verifyReattach = func() error {
			if !transport.committed {
				t.Fatal("verifyReattach ran before writeDfuFromSquif")
			}
			order = append(order, "verifyReattach")
			return nil
		}
		if err := updater.FlashAll([]OtaPartition{{ID: 254, Data: make([]byte, 16)}}, [3]byte{1, 5, 7}); err != nil {
			t.Fatalf("FlashAll failed: %v", err)
		}
		if strings.Join(order, ",") != "recordCommit,verifyReattach" {
			t.Fatalf("callback order = %v", order)
		}
	})

	t.Run("recordCommit failure aborts before sending commit", func(t *testing.T) {
		transport := &commitTransport{mode: "ack"}
		updater := NewCsrOtaUpdater(transport, opts, 64, 8, 0x24b7)
		saveErr := errors.New("disk full")
		updater.recordCommit = func() error { return saveErr }
		updater.verifyReattach = func() error { t.Fatal("verifyReattach must not run after recordCommit failure"); return nil }
		err := updater.FlashAll([]OtaPartition{{ID: 254, Data: make([]byte, 16)}}, [3]byte{1, 5, 7})
		if !errors.Is(err, saveErr) || transport.committed {
			t.Fatalf("recordCommit failure: err=%v committed=%v", err, transport.committed)
		}
	})
}

func TestCSROTAAddress(t *testing.T) {
	if got := csrOTAAddress(USBDevice{ProductID: 0x24b7}); got != 8 {
		t.Fatalf("headset address = %d, want 8", got)
	}
	if got := csrOTAAddress(USBDevice{ProductID: 0x24c7}); got != 1 {
		t.Fatalf("dongle address = %d, want 1", got)
	}
}
