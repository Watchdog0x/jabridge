package firmware

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"
)

func TestValidateNativeCSRPartitionCRCs(t *testing.T) {
	p0Data := []byte("partition-zero-payload")
	p1Data := []byte("partition-one-payload")
	footerData := []byte("footer-254-payload")
	c0 := csrImageCRC(p0Data)
	c1 := csrImageCRC(p1Data)
	cf := csrImageCRC(footerData)
	swap16 := func(v uint32) uint32 { return v<<16 | v>>16 }

	if c0 == swap16(c0) || c1 == swap16(c1) {
		t.Fatal("test fixture unexpectedly hit a palindromic CRC")
	}

	// Normal order passes.
	if err := validateNativeCSRPartitionCRCs([]OtaPartition{
		{ID: 0, Data: p0Data, CRC32: c0},
		{ID: 1, Data: p1Data, CRC32: c1},
		{ID: 254, Data: footerData, CRC32: cf},
	}); err != nil {
		t.Fatalf("normal CRCs failed: %v", err)
	}

	// Speak2 40/55 half-swapped CRCs with unmatched footer 254 passes.
	if err := validateNativeCSRPartitionCRCs([]OtaPartition{
		{ID: 0, Data: p0Data, CRC32: swap16(c0)},
		{ID: 1, Data: p1Data, CRC32: swap16(c1)},
		{ID: 254, Data: footerData, CRC32: 0xdeadbeef},
	}); err != nil {
		t.Fatalf("Speak2 swapped CRCs + odd footer failed: %v", err)
	}

	// Normal order with corrupt footer 254 MUST fail.
	if err := validateNativeCSRPartitionCRCs([]OtaPartition{
		{ID: 0, Data: p0Data, CRC32: c0},
		{ID: 254, Data: footerData, CRC32: 0xdeadbeef},
	}); err == nil {
		t.Fatal("normal archive with corrupt footer 254 was accepted")
	}

	// Normal order with palindromic partition CRC (high16 == low16) and corrupt
	// footer 254 MUST fail (must classify as normal, not swapped).
	var palData []byte
	for i := uint32(0); i < 1<<20; i++ {
		buf := make([]byte, 4)
		binary.LittleEndian.PutUint32(buf, i)
		c := csrImageCRC(buf)
		if c == swap16(c) {
			palData = buf
			break
		}
	}
	if palData == nil {
		t.Fatal("could not find palindromic CRC fixture")
	}
	if err := validateNativeCSRPartitionCRCs([]OtaPartition{
		{ID: 0, Data: palData, CRC32: csrImageCRC(palData)},
		{ID: 254, Data: footerData, CRC32: 0xdeadbeef},
	}); err == nil {
		t.Fatal("palindromic normal CRC allowed corrupt footer 254")
	}

	// Mixed normal and half-swapped non-footer partitions MUST fail.
	if err := validateNativeCSRPartitionCRCs([]OtaPartition{
		{ID: 0, Data: p0Data, CRC32: c0},
		{ID: 1, Data: p1Data, CRC32: swap16(c1)},
		{ID: 254, Data: footerData, CRC32: cf},
	}); err == nil {
		t.Fatal("mixed normal and half-swapped partition CRCs were accepted")
	}

	// Single corrupt non-footer partition MUST fail.
	if err := validateNativeCSRPartitionCRCs([]OtaPartition{
		{ID: 0, Data: p0Data, CRC32: c0 ^ 1},
		{ID: 254, Data: footerData, CRC32: cf},
	}); err == nil {
		t.Fatal("corrupt partition 0 CRC was accepted")
	}
}

func TestCsrOtaFlashPartitionSendsComputedImageCRC(t *testing.T) {
	data := bytes.Repeat([]byte{0x42, 0x99}, 20)
	computed := csrImageCRC(data)
	swapped := computed<<16 | computed>>16
	if computed == swapped {
		t.Fatal("fixture CRC is palindromic")
	}
	ft := &fakeTransport{
		replies: [][]byte{
			padTo64([]byte{0x00, 0x08, 0x0b, 0xca, 0xff, 0x08, 0x00, 0x0b, 0x87, 0x0f}),
			padTo64([]byte{0x00, 0x08, 0x0c, 0xca, 0xff, 0x08, 0x00, 0x0c, 0x86, 0x0f}),
			padTo64([]byte{0x00, 0x08, 0x20, 0x0a, 0x0f, 0x18, 0x00, 0x00, 0x00, 0x00}),
			padTo64([]byte{0x00, 0x08, 0x0d, 0xca, 0xff, 0x08, 0x00, 0x0d, 0x8e, 0x0f}),
			padTo64([]byte{0x00, 0x08, 0x21, 0x0a, 0x0f, 0x1b, 0x00, 0x00, 0x00, 0x00}),
			padTo64([]byte{0x00, 0x08, 0x22, 0x07, 0x0f, 0x1c, 0x00}),
			padTo64([]byte{0x00, 0x08, 0x0e, 0xca, 0xff, 0x08, 0x00, 0x0e, 0x89, 0x0f}),
		},
	}
	u := NewCsrOtaUpdater(ft, CsrOtaOptions{
		AckTimeout:    200 * time.Millisecond,
		EraseTimeout:  200 * time.Millisecond,
		VerifyTimeout: 200 * time.Millisecond,
		Preload:       6,
	}, 64, 8, 0)
	if err := u.flashPartition(OtaPartition{ID: 0, Data: data, CRC32: swapped}, [3]byte{2, 0, 0}); err != nil {
		t.Fatalf("flashPartition failed: %v", err)
	}
	wantPayload, err := otaCRCHeader(computed, 1, 6, false)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, w := range ft.writes {
		if len(w) >= 15 && w[5] == 0x0f && w[6] == OtaOpWriteCrc {
			found = true
			if !bytes.Equal(w[7:15], wantPayload) {
				t.Fatalf("writeCrc payload = %x, want %x (computed CRC with preload 6)", w[7:15], wantPayload)
			}
		}
	}
	if !found {
		t.Fatal("writeCrc command not found")
	}
}
