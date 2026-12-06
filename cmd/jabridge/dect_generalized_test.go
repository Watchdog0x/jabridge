package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Watchdog0x/jabridge/daemon/ipc"
	firmwaretool "github.com/Watchdog0x/jabridge/internal/firmware"
)

func TestDECTGeneralizedServiceSupportAndPortScoping(t *testing.T) {
	for _, tc := range []struct {
		name           string
		pid            uint16
		wantInspect    bool
		wantImageInfo  bool
		wantPortScoped bool
	}{
		{"engage75", 0x1113, true, true, true},
		{"engage75-se", 0x1142, true, true, true},
		{"engage65", 0x1123, true, true, true},
		{"engage65-se", 0x114f, true, true, true},
		{"engage45-se", 0x1126, true, true, true},
		{"pro9450-legacy", 0x1021, true, false, true},
		{"pro920-legacy", 0x1016, true, false, true},
		{"engage75-boot", 0x1111, false, false, false},
		{"engage65-boot", 0x1119, false, false, false},
		{"non-dect", 0x24c7, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := firmwaretool.DECTInspectionSupported(tc.pid); got != tc.wantInspect {
				t.Fatalf("DECTInspectionSupported(0x%04x) = %v, want %v", tc.pid, got, tc.wantInspect)
			}
			if got := firmwaretool.DECTImageInfoSupported(tc.pid); got != tc.wantImageInfo {
				t.Fatalf("DECTImageInfoSupported(0x%04x) = %v, want %v", tc.pid, got, tc.wantImageInfo)
			}
			if got := controlPortScopedPID(tc.pid); got != tc.wantPortScoped {
				t.Fatalf("controlPortScopedPID(0x%04x) = %v, want %v", tc.pid, got, tc.wantPortScoped)
			}
			if scopedControlPID(tc.pid) {
				t.Fatalf("scopedControlPID(0x%04x) unexpectedly true for DECT/non-Link390 PID", tc.pid)
			}
		})
	}
}

func TestDECTGeneralizedBridgeAndDebugOutput(t *testing.T) {
	for _, tc := range []struct {
		name          string
		pid           uint16
		wantImageInfo bool
	}{
		{"engage75-se-1142", 0x1142, true},
		{"engage65-1123", 0x1123, true},
		{"engage45-se-1126", 0x1126, true},
		{"pro9450-1021", 0x1021, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := dectTestRegistry(t)
			if err := os.WriteFile(filepath.Join(d.usbDevicePath, "idProduct"), []byte(fmt.Sprintf("%04x\n", tc.pid)), 0600); err != nil {
				t.Fatal(err)
			}
			updateDeviceByID(d.deviceID, func(cur *jabra_DeviceInfo) { cur.productID = tc.pid })

			oldComp := inspectDECTComponents
			oldInfo := inspectDECTImageInfo
			t.Cleanup(func() {
				inspectDECTComponents = oldComp
				inspectDECTImageInfo = oldInfo
			})

			compCalls, infoCalls := 0, 0
			inspectDECTComponents = func(_ context.Context, binding *firmwaretool.ControlBinding) (firmwaretool.DECTComponentReport, error) {
				compCalls++
				return firmwaretool.DECTComponentReport{
					IdentityPassed:    true,
					InstallerIdentity: "one installer identity attempt would pass with these replies",
					Checks:            []firmwaretool.DECTComponentCheck{{Role: "base", Address: 1, Query: "product ID (0x11)", Step: "base probe", State: "PASS", Detail: "matched"}},
				}, nil
			}
			inspectDECTImageInfo = func(_ context.Context, binding *firmwaretool.ControlBinding) ([]firmwaretool.DECTComponentCheck, error) {
				infoCalls++
				return []firmwaretool.DECTComponentCheck{{Role: "base", Address: 1, Query: "runtime GetInfo (0x0f/0x00)", State: "INFO", Detail: "measured image ID fixture"}}, nil
			}

			backend := newTUIServiceTestBackend(t, &jabraAPIBridge{})
			device := ipc.DeviceInfo{ID: d.deviceID, PID: tc.pid, Connection: "usb"}

			var compOut bytes.Buffer
			writeDECTComponentDiagnostic(context.Background(), &compOut, backend.client, device, true)
			if compCalls != 1 || !strings.Contains(compOut.String(), "DECT components (read-only, performed by the service)") || !strings.Contains(compOut.String(), "matched") {
				t.Fatalf("unexpected component diagnostic for 0x%04x: calls=%d out=%s", tc.pid, compCalls, compOut.String())
			}

			var infoOut bytes.Buffer
			writeDECTImageInfoDiagnostic(context.Background(), &infoOut, backend.client, device, true)
			if tc.wantImageInfo {
				if infoCalls != 1 || !strings.Contains(infoOut.String(), "measured image ID fixture") {
					t.Fatalf("unexpected image info diagnostic for 0x%04x: calls=%d out=%s", tc.pid, infoCalls, infoOut.String())
				}
			} else {
				if infoCalls != 0 || infoOut.Len() != 0 {
					t.Fatalf("legacy DECT 0x%04x should not emit image info diagnostic: calls=%d out=%s", tc.pid, infoCalls, infoOut.String())
				}
				if _, err := (&jabraAPIBridge{}).DECTImageInfo(context.Background(), d.deviceID); err == nil || infoCalls != 0 {
					t.Fatalf("legacy DECT 0x%04x should fail DECTImageInfo without IO: err=%v calls=%d", tc.pid, err, infoCalls)
				}
			}
		})
	}
}
