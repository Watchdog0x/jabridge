package firmware

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"
)

func padTo64(b []byte) []byte {
	out := make([]byte, 64)
	copy(out, b)
	return out
}

func TestCsrOtaPreloadCountBounds(t *testing.T) {
	cases := []struct {
		in   int
		want int
	}{
		{0, OtaPreloadCount},
		{-1, OtaPreloadCount},
		{1, 1},
		{6, 6},
		{10, 10},
		{11, OtaPreloadCount},
		{99, OtaPreloadCount},
	}
	for _, tc := range cases {
		u := NewCsrOtaUpdater(&fakeTransport{}, CsrOtaOptions{Preload: tc.in}, 64, 8, 0)
		if got := u.preloadCount(); got != tc.want {
			t.Fatalf("Preload=%d -> preloadCount() = %d, want %d", tc.in, got, tc.want)
		}
	}
}

func TestCsrOtaFlashPartitionHonorsPackagePreload(t *testing.T) {
	// 13 chunks on a 64-byte report (53 bytes per chunk): preload=6 pauses on
	// chunk indices 0, 6, and 12 (3 preloadProgress events, not 2 as with 10).
	data := bytes.Repeat([]byte{0x5a}, 13*53)
	crc := csrImageCRC(data)
	ft := &fakeTransport{
		replies: [][]byte{
			padTo64([]byte{0x00, 0x08, 0x0b, 0xca, 0xff, 0x08, 0x00, 0x0b, 0x87, 0x0f}), // ACK selectPartition
			padTo64([]byte{0x00, 0x08, 0x0c, 0xca, 0xff, 0x08, 0x00, 0x0c, 0x86, 0x0f}), // ACK sendOtaStart
			padTo64([]byte{0x00, 0x08, 0x20, 0x0a, 0x0f, 0x18, 0x00, 0x00, 0x00, 0x00}), // flashEraseDone
			padTo64([]byte{0x00, 0x08, 0x0d, 0xca, 0xff, 0x08, 0x00, 0x0d, 0x8e, 0x0f}), // ACK writeCrc
			padTo64([]byte{0x00, 0x08, 0x21, 0x0a, 0x0f, 0x1b, 0x00, 0x00, 0x00, 0x00}), // preloadProgress @ chunk 0
			padTo64([]byte{0x00, 0x08, 0x22, 0x0a, 0x0f, 0x1b, 0x06, 0x00, 0x00, 0x00}), // preloadProgress @ chunk 6
			padTo64([]byte{0x00, 0x08, 0x23, 0x0a, 0x0f, 0x1b, 0x0c, 0x00, 0x00, 0x00}), // preloadProgress @ chunk 12
			padTo64([]byte{0x00, 0x08, 0x24, 0x07, 0x0f, 0x1c, 0x00}),                   // verifyStatus OK
			padTo64([]byte{0x00, 0x08, 0x0e, 0xca, 0xff, 0x08, 0x00, 0x0e, 0x89, 0x0f}), // ACK writeSoftwareVersion
		},
	}
	u := NewCsrOtaUpdater(ft, CsrOtaOptions{
		AckTimeout:    200 * time.Millisecond,
		EraseTimeout:  200 * time.Millisecond,
		VerifyTimeout: 200 * time.Millisecond,
		Preload:       6,
	}, 64, 8, 0)
	if err := u.flashPartition(OtaPartition{ID: 0, Data: data, CRC32: crc}, [3]byte{1, 13, 1}); err != nil {
		t.Fatalf("flashPartition(Preload=6) failed: %v", err)
	}
	// Find writeCrc command (class 0x0f, op 0x19) and verify preload=6 in bytes 13..15.
	foundCRC := false
	for _, w := range ft.writes {
		if len(w) >= 15 && w[5] == 0x0f && w[6] == OtaOpWriteCrc {
			foundCRC = true
			if gotPreload := binary.LittleEndian.Uint16(w[13:15]); gotPreload != 6 {
				t.Fatalf("writeCrc preload = %d, want 6", gotPreload)
			}
		}
	}
	if !foundCRC {
		t.Fatal("writeCrc packet not found in captured writes")
	}
	if len(ft.replies) != 0 {
		t.Fatalf("%d scripted replies left unread; preload cadence did not consume all 3 preloadProgress events", len(ft.replies))
	}
}
