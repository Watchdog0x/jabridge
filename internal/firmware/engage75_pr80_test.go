package firmware

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// makeSitelFlashTestImage builds a valid Sitel firmware or resource image whose
// header metadata satisfies prepareSitelImage at addr.
func makeSitelFlashTestImage(target byte, version string, pid uint16, addr uint32, size int, resource bool) sitelPlannedImage {
	data := make([]byte, size)
	for i := range data {
		data[i] = byte(i*13 + int(target) + 1)
	}
	content := "firmware"
	if resource {
		switch target {
		case 5:
			content = "langpack"
		case 27, 28:
			content = "tunepack"
		default:
			content = "graphics"
		}
		clear(data[11:21])
		copy(data[11:21], version)
		binary.LittleEndian.PutUint32(data[30:], uint32(JabraVendorID)<<16|uint32(pid))
	} else {
		for j, offset := range []uint32{0x80, 0x90, 0xa0, 0xc0} {
			binary.LittleEndian.PutUint32(data[0x100+j*4:], addr+offset)
		}
		binary.LittleEndian.PutUint32(data[0x80:], uint32(JabraVendorID)<<16|uint32(pid))
		copy(data[0xc0:], append([]byte(version), 0))
	}
	return sitelPlannedImage{
		File: GnVFile{
			Name:             fmt.Sprintf("%d.hex", target),
			SitelHidTargetID: fmt.Sprintf("%d", target),
			GNPAddress:       "1",
			Version:          version,
			Content:          content,
		},
		Segments: []hexImageSegment{{Address: addr, Data: data}},
	}
}

type fakeFlashAreaPeer struct {
	areas  map[byte]sitelArea
	erases int
	writes int
	memory map[uint32]byte
}

func (p *fakeFlashAreaPeer) request(_ context.Context, op byte, payload []byte) ([]byte, error) {
	switch op {
	case 1:
		area, ok := p.areas[payload[1]]
		if !ok {
			return nil, errSitelRejected
		}
		body := make([]byte, 17)
		binary.LittleEndian.PutUint32(body[0:4], area.Address)
		binary.LittleEndian.PutUint32(body[4:8], area.Size)
		return body, nil
	case 2:
		p.erases++
		return []byte{0}, nil
	case 3:
		p.writes++
		addr := binary.LittleEndian.Uint32(payload[0:4])
		if p.memory == nil {
			p.memory = map[uint32]byte{}
		}
		for i, b := range payload[4:] {
			p.memory[addr+uint32(i)] = b
		}
		return []byte{0}, nil
	case 4:
		addr := binary.LittleEndian.Uint32(payload[0:4])
		size := binary.LittleEndian.Uint32(payload[4:8])
		buf := make([]byte, size)
		for i := range buf {
			if b, ok := p.memory[addr+uint32(i)]; ok {
				buf[i] = b
			} else {
				buf[i] = 0xff
			}
		}
		crc := sitelCRC(buf, false)
		return []byte{byte(crc), byte(crc >> 8)}, nil
	default:
		return nil, fmt.Errorf("unexpected op %d", op)
	}
}

func TestSitelFlashNestedAreasAndSectorOverlap(t *testing.T) {
	const pid uint16 = 0x1111
	info := sitelDeviceInfo{
		ID:              uint32(JabraVendorID)<<16 | uint32(pid),
		ImageInfoOffset: 0x100,
		SectorSize:      0x10000,
		WriteSize:       256,
		Mode:            0,
	}

	// Engage 75 model: area 0 spans 0x60000..0x600000 containing graphics (0x160000),
	// langpack (0x170000), and tunepack (0x380000). Disjoint sectors must succeed.
	nestedAreas := map[byte]sitelArea{
		0: {Address: 0x60000, Size: 0x5a0000},
		2: {Address: 0x160000, Size: 0x10000},
		1: {Address: 0x170000, Size: 0x10000},
		3: {Address: 0x380000, Size: 0x10000},
	}
	baseImg := makeSitelFlashTestImage(21, "5.20.1", pid, 0x60000, 0x1000, false)
	// Add a second segment of the SAME target in the SAME sector (0x60000..0x6ffff).
	baseImg.Segments = append(baseImg.Segments, hexImageSegment{Address: 0x62000, Data: []byte{1, 2, 3, 4}})
	// Add a segment ending right at the adjacent sector boundary 0x160000 (0x15ff00+0x100).
	baseImg.Segments = append(baseImg.Segments, hexImageSegment{Address: 0x15ff00, Data: bytes.Repeat([]byte{0xaa}, 0x100)})
	gfxImg := makeSitelFlashTestImage(4, "5.17.1", pid, 0x160000, 0x200, true)
	langImg := makeSitelFlashTestImage(5, "5.17.1", pid, 0x170000, 0x200, true)
	tuneImg := makeSitelFlashTestImage(27, "5.17.1", pid, 0x380000, 0x200, true)

	peer := &fakeFlashAreaPeer{areas: nestedAreas}
	prepared, err := prepareSitelTargets(context.Background(), peer, []sitelPlannedImage{baseImg, gfxImg, langImg, tuneImg}, info, 3, "1")
	if err != nil {
		t.Fatalf("nested areas with disjoint sectors failed: %v", err)
	}
	if len(prepared) != 4 {
		t.Fatalf("prepared count = %d, want 4", len(prepared))
	}
	for _, img := range prepared {
		if err := transferSitelImage(context.Background(), peer, img, info, nil); err != nil {
			t.Fatalf("transfer target %d failed: %v", img.Target, err)
		}
	}

	// Overlapping bytes in the same sector -> must be refused before any erase/write.
	overlapBase := makeSitelFlashTestImage(21, "5.20.1", pid, 0x60000, 0x1000, false)
	overlapBase.Segments = append(overlapBase.Segments, hexImageSegment{Address: 0x160000, Data: []byte{1, 2, 3, 4}})
	overlapPeer := &fakeFlashAreaPeer{areas: nestedAreas}
	if _, err := prepareSitelTargets(context.Background(), overlapPeer, []sitelPlannedImage{overlapBase, gfxImg}, info, 3, "1"); err == nil || !strings.Contains(err.Error(), "shares flash sector 0x160000 with target 21") {
		t.Fatalf("expected sector-overlap refusal, got: %v", err)
	}
	if overlapPeer.erases != 0 || overlapPeer.writes != 0 {
		t.Fatalf("refused overlap performed erase/write: erases=%d writes=%d", overlapPeer.erases, overlapPeer.writes)
	}

	// Disjoint byte ranges inside the SAME 0x1000 erase sector -> must be refused.
	smallInfo := info
	smallInfo.SectorSize = 0x1000
	disjointBase := makeSitelFlashTestImage(21, "5.20.1", pid, 0x60000, 0x1000, false)
	disjointBase.Segments = append(disjointBase.Segments, hexImageSegment{Address: 0x160f00, Data: bytes.Repeat([]byte{0xbb}, 0x10)})
	disjointPeer := &fakeFlashAreaPeer{areas: nestedAreas}
	if _, err := prepareSitelTargets(context.Background(), disjointPeer, []sitelPlannedImage{disjointBase, gfxImg}, smallInfo, 3, "1"); err == nil || !strings.Contains(err.Error(), "shares flash sector 0x160000") {
		t.Fatalf("expected same-sector disjoint-byte refusal, got: %v", err)
	}

	// Off-by-1 boundary crossing into 0x160000 (0x15ff00 + 0x101) -> must be refused.
	offByOneBase := makeSitelFlashTestImage(21, "5.20.1", pid, 0x60000, 0x1000, false)
	offByOneBase.Segments = append(offByOneBase.Segments, hexImageSegment{Address: 0x15ff00, Data: bytes.Repeat([]byte{0xcc}, 0x101)})
	offPeer := &fakeFlashAreaPeer{areas: nestedAreas}
	if _, err := prepareSitelTargets(context.Background(), offPeer, []sitelPlannedImage{offByOneBase, gfxImg}, smallInfo, 3, "1"); err == nil || !strings.Contains(err.Error(), "shares flash sector 0x160000") {
		t.Fatalf("expected off-by-1 sector-boundary refusal, got: %v", err)
	}
}

func TestClaimSitelSectorsEdgeCases(t *testing.T) {
	validArea := sitelArea{Address: 0x10000, Size: 0x10000}
	if err := claimSitelSectors(nil, sitelPreparedImage{Target: 1, Area: validArea}, 0x1000); err == nil {
		t.Fatal("owners == nil should be rejected")
	}
	if err := claimSitelSectors(map[uint32]byte{}, sitelPreparedImage{Target: 1, Area: validArea}, 0); err == nil {
		t.Fatal("sectorSize == 0 should be rejected")
	}
	if err := claimSitelSectors(map[uint32]byte{}, sitelPreparedImage{Target: 1, Area: validArea}, 3000); err == nil {
		t.Fatal("non-power-of-two sectorSize should be rejected")
	}
	if err := claimSitelSectors(map[uint32]byte{}, sitelPreparedImage{Target: 1, Area: sitelArea{Address: 0x10000, Size: 0}}, 0x1000); err == nil {
		t.Fatal("zero area size should be rejected")
	}
	if err := claimSitelSectors(map[uint32]byte{}, sitelPreparedImage{Target: 1, Area: sitelArea{Address: 0xfffff000, Size: 0x2000}}, 0x1000); err == nil {
		t.Fatal("overflowing area range should be rejected")
	}

	// Empty segment data: no underflow and no sector claimed.
	owners := map[uint32]byte{}
	if err := claimSitelSectors(owners, sitelPreparedImage{
		Target:   1,
		Area:     validArea,
		Segments: []hexImageSegment{{Address: 0x10000, Data: nil}},
	}, 0x1000); err != nil || len(owners) != 0 {
		t.Fatalf("empty segment failed: err=%v owners=%v", err, owners)
	}

	// Exact high-address 32-bit boundary 0xfffff000 + 0x1000 -> allowed.
	highOwners := map[uint32]byte{}
	if err := claimSitelSectors(highOwners, sitelPreparedImage{
		Target:   7,
		Area:     sitelArea{Address: 0xfffff000, Size: 0x1000},
		Segments: []hexImageSegment{{Address: 0xfffff000, Data: make([]byte, 0x1000)}},
	}, 0x1000); err != nil {
		t.Fatalf("exact 32-bit high boundary failed: %v", err)
	}
	if highOwners[0xfffff000] != 7 || len(highOwners) != 1 {
		t.Fatalf("unexpected high-boundary owners: %v", highOwners)
	}

	// 32-bit overflow 0xfffff000 + 0x1001 -> must reject (never wrap to 0x0).
	overflowOwners := map[uint32]byte{}
	if err := claimSitelSectors(overflowOwners, sitelPreparedImage{
		Target:   7,
		Area:     sitelArea{Address: 0xfffff000, Size: 0x1000},
		Segments: []hexImageSegment{{Address: 0xfffff000, Data: make([]byte, 0x1001)}},
	}, 0x1000); err == nil || len(overflowOwners) != 0 {
		t.Fatalf("32-bit overflow should fail cleanly: err=%v owners=%v", err, overflowOwners)
	}

	// Out-of-area sector -> rejected.
	outOwners := map[uint32]byte{}
	if err := claimSitelSectors(outOwners, sitelPreparedImage{
		Target:   2,
		Area:     sitelArea{Address: 0x10000, Size: 0x1000},
		Segments: []hexImageSegment{{Address: 0x11000, Data: []byte{1}}},
	}, 0x1000); err == nil || len(outOwners) != 0 {
		t.Fatalf("out-of-area sector should be rejected: err=%v owners=%v", err, outOwners)
	}

	// Atomic on error: owners must remain unchanged if a later segment conflicts.
	atomicOwners := map[uint32]byte{0x12000: 1}
	err := claimSitelSectors(atomicOwners, sitelPreparedImage{
		Target: 2,
		Area:   validArea,
		Segments: []hexImageSegment{
			{Address: 0x10000, Data: []byte{1, 2, 3}},
			{Address: 0x12000, Data: []byte{4, 5, 6}},
		},
	}, 0x1000)
	if err == nil {
		t.Fatal("expected sector conflict on second segment")
	}
	if _, leaked := atomicOwners[0x10000]; leaked || len(atomicOwners) != 1 {
		t.Fatalf("owners mutated before error: %v", atomicOwners)
	}
}

func TestSitelSPIFiveByteAckAndValidation(t *testing.T) {
	newSPIWithHandler := func(t *testing.T, handler func([]byte) ([]byte, error)) (*sitelSPI, *sitelBootPeer) {
		t.Helper()
		peer := &sitelBootPeer{world: makeEngageWorld(false), onPacket: handler}
		layout := sitelHIDLayout{ReportID: 10, ReportBytes: 64, MaxMessage: 1024}
		link := &sitelLink{io: peer, in: layout, out: layout, timeout: 5 * time.Millisecond}
		if err := link.start(context.Background()); err != nil {
			t.Fatal(err)
		}
		spi, err := newSitelSPI(&sitelRequester{link: link, timeout: 25 * time.Millisecond}, 23, 0)
		if err != nil {
			t.Fatal(err)
		}
		return spi, peer
	}

	// 1. 5-byte real-hardware write ACKs (seq=0 and matching seq) succeed across
	// all slow (0x13/0x15) and fast (0x0c/0x0e) write opcodes, advancing shared sequence.
	for _, seqZero := range []bool{true, false} {
		var seenSeqs []byte
		var seenOps []byte
		spi, _ := newSPIWithHandler(t, func(packet []byte) ([]byte, error) {
			seenSeqs = append(seenSeqs, packet[2])
			seenOps = append(seenOps, packet[5])
			seq := packet[2]
			if seqZero {
				seq = 0
			}
			return []byte{0x00, 0x01, seq, 0xc5, 0xff}, nil
		})
		if err := spi.write(context.Background(), 0x100, []uint16{0x1234}, false); err != nil {
			t.Fatalf("slow unverified 5-byte ACK failed (seqZero=%v): %v", seqZero, err)
		}
		if err := spi.write(context.Background(), 0x100, []uint16{0x1234}, true); err != nil {
			t.Fatalf("slow verified 5-byte ACK failed (seqZero=%v): %v", seqZero, err)
		}
		fast := spi.fastAccess()
		if err := fast.write(context.Background(), 0x100, []uint16{0x1234}, false); err != nil {
			t.Fatalf("fast unverified 5-byte ACK failed (seqZero=%v): %v", seqZero, err)
		}
		if err := fast.write(context.Background(), 0x100, []uint16{0x1234}, true); err != nil {
			t.Fatalf("fast verified 5-byte ACK failed (seqZero=%v): %v", seqZero, err)
		}
		if !bytes.Equal(seenOps, []byte{0x13, 0x15, 0x0c, 0x0e}) {
			t.Fatalf("write ops = %x, want 13 15 0c 0e", seenOps)
		}
		if !bytes.Equal(seenSeqs, []byte{1, 2, 3, 4}) {
			t.Fatalf("shared FWU sequence = %v, want [1 2 3 4]", seenSeqs)
		}
	}

	// 10-byte echoed GNP write ACK succeeds.
	echoSPI, _ := newSPIWithHandler(t, func(packet []byte) ([]byte, error) {
		return []byte{0x00, 0x01, packet[2], 0xca, 0xff, 0x01, 0x00, packet[2], 0x80, 0x0f}, nil
	})
	if err := echoSPI.write(context.Background(), 0x100, []uint16{1}, false); err != nil {
		t.Fatalf("10-byte echoed write ACK failed: %v", err)
	}

	// 2. 5-byte SPI NAK [00 01 00 c5 fe] immediately rejects on both read and write.
	nakSPI, _ := newSPIWithHandler(t, func([]byte) ([]byte, error) {
		return []byte{0x00, 0x01, 0x00, 0xc5, 0xfe}, nil
	})
	if _, err := nakSPI.read(context.Background(), 0x100, 1, true); err == nil || !strings.Contains(err.Error(), "rejected") {
		t.Fatalf("5-byte NAK on SPI read should reject immediately, got: %v", err)
	}
	if err := nakSPI.write(context.Background(), 0x100, []uint16{1}, true); err == nil || !strings.Contains(err.Error(), "rejected") {
		t.Fatalf("5-byte NAK on SPI write should reject immediately, got: %v", err)
	}

	// 3. 5-byte truncated read reply [00 01 00 c5 0f] must not panic.
	truncReadSPI, _ := newSPIWithHandler(t, func([]byte) ([]byte, error) {
		return []byte{0x00, 0x01, 0x00, 0xc5, 0x0f}, nil
	})
	if _, err := truncReadSPI.read(context.Background(), 0x100, 1, true); err == nil {
		t.Fatal("5-byte truncated SPI read reply should not succeed")
	}

	// 4. Malformed write ACKs must NOT be accepted.
	malformed := map[string][]byte{
		"4-byte":              {0x00, 0x01, 0x00, 0xc4},
		"wrong-byte4":         {0x00, 0x01, 0x00, 0xc5, 0x00},
		"wrong-src":           {0x00, 0x02, 0x00, 0xc5, 0xff},
		"wrong-dst":           {0x01, 0x01, 0x00, 0xc5, 0xff},
		"wrong-seq":           {0x00, 0x01, 0x99, 0xc5, 0xff},
		"truncated-gnp-len6":  {0x00, 0x01, 0x00, 0xc6, 0xff},
		"oversized-gnp-len5":  {0x00, 0x01, 0x00, 0xc5, 0xff, 0x00},
		"oversized-zero-len7": {0x00, 0x01, 0x00, 0xc0, 0xff, 0x00, 0x99},
	}
	for name, reply := range malformed {
		t.Run(name, func(t *testing.T) {
			badSPI, _ := newSPIWithHandler(t, func([]byte) ([]byte, error) {
				return append([]byte(nil), reply...), nil
			})
			if err := badSPI.write(context.Background(), 0x100, []uint16{1}, false); err == nil {
				t.Fatalf("malformed write ACK %s (%x) was accepted", name, reply)
			}
		})
	}
}

type customBCCMDPeer struct {
	*sitelMailboxPeer
	mutateReply func(packet []uint16)
}

func (p *customBCCMDPeer) write(ctx context.Context, address uint16, words []uint16, verified bool) error {
	isExec := address == 0x320 && p.memory[0x300] == 4
	if err := p.sitelMailboxPeer.write(ctx, address, words, verified); err != nil {
		return err
	}
	if isExec && p.mutateReply != nil {
		count := p.memory[0x301]
		p.mutateReply(p.memory[0x400 : 0x400+count])
	}
	return nil
}

func TestSitelBCCMDSetReqGetRespAndDeleteStatus(t *testing.T) {
	newMailbox := func(t *testing.T, mutate func([]uint16)) (*sitelBCCMD, *customBCCMDPeer) {
		t.Helper()
		peer := &customBCCMDPeer{sitelMailboxPeer: newSitelMailboxPeer(), mutateReply: mutate}
		b, err := discoverSitelBCCMD(context.Background(), peer, 24)
		if err != nil {
			t.Fatal(err)
		}
		b.sleep = func(context.Context, time.Duration) error { return nil }
		return b, peer
	}

	// 1. writePSKey (SETREQ, kind=2) accepts BOTH GETRESP (1) and 3.
	for _, replyKind := range []uint16{1, 3} {
		b, peer := newMailbox(t, func(pkt []uint16) { pkt[0] = replyKind })
		if err := b.writePSKey(context.Background(), 0x123, []uint16{0x55aa}); err != nil {
			t.Fatalf("writePSKey rejected reply kind %d: %v", replyKind, err)
		}
		if !slices.Equal(peer.keys[0x123], []uint16{0x55aa}) {
			t.Fatalf("writePSKey did not persist words for reply kind %d", replyKind)
		}
	}
	// writePSKey rejects invalid reply kinds 0, 2, 4, 5 and ANY non-zero status (including 8 and 3).
	for _, badKind := range []uint16{0, 2, 4, 5} {
		b, _ := newMailbox(t, func(pkt []uint16) { pkt[0] = badKind })
		if err := b.writePSKey(context.Background(), 0x123, []uint16{1}); err == nil {
			t.Fatalf("writePSKey accepted invalid reply kind %d", badKind)
		}
	}
	for _, badStatus := range []uint16{3, 8} {
		b, _ := newMailbox(t, func(pkt []uint16) { pkt[0] = 1; pkt[4] = badStatus })
		if err := b.writePSKey(context.Background(), 0x123, []uint16{1}); err == nil {
			t.Fatalf("writePSKey accepted non-zero status %d", badStatus)
		}
	}

	// 2. psKeySize & readPSKey (GETREQ, kind=0) accept ONLY GETRESP (1) and reject kind=3 or status=8.
	bGetBadKind, _ := newMailbox(t, func(pkt []uint16) { pkt[0] = 3 })
	if _, err := bGetBadKind.psKeySize(context.Background(), 0x123); err == nil {
		t.Fatal("psKeySize accepted reply kind 3")
	}
	if _, err := bGetBadKind.readPSKey(context.Background(), 0x123, 2); err == nil {
		t.Fatal("readPSKey accepted reply kind 3")
	}
	bGetStatus8, _ := newMailbox(t, func(pkt []uint16) { pkt[0] = 1; pkt[4] = 8 })
	if _, err := bGetStatus8.psKeySize(context.Background(), 0x123); err == nil {
		t.Fatal("psKeySize accepted status 8")
	}
	if _, err := bGetStatus8.readPSKey(context.Background(), 0x123, 2); err == nil {
		t.Fatal("readPSKey accepted status 8")
	}

	// 3. deletePSKey accepts GETRESP (1) with status 0 and status 8 when data[0]==key,
	// and leaves b.poisoned == false so subsequent ops succeed.
	for _, status := range []uint16{0, 8} {
		b, peer := newMailbox(t, func(pkt []uint16) {
			if pkt[3] == 0x500c {
				pkt[0] = 1
				pkt[4] = status
			}
		})
		if err := b.deletePSKey(context.Background(), 0x028b); err != nil {
			t.Fatalf("deletePSKey(status=%d) failed: %v", status, err)
		}
		if b.poisoned {
			t.Fatalf("deletePSKey(status=%d) left mailbox poisoned", status)
		}
		peer.mutateReply = nil
		if _, err := b.psKeySize(context.Background(), 0x123); err != nil {
			t.Fatalf("follow-up psKeySize after deletePSKey(status=%d) failed: %v", status, err)
		}
	}

	// deletePSKey rejects status 8 when data[0] != key.
	bWrongKey, _ := newMailbox(t, func(pkt []uint16) {
		pkt[0] = 1
		pkt[4] = 8
		pkt[5] = 0x9999
	})
	if err := bWrongKey.deletePSKey(context.Background(), 0x028b); err == nil {
		t.Fatal("deletePSKey accepted status 8 with mismatched key")
	}

	// deletePSKey MUST reject non-8 non-zero statuses (1, 3, 4, 5, 9) even when data[0] == key.
	for _, status := range []uint16{1, 3, 4, 5, 9} {
		b, _ := newMailbox(t, func(pkt []uint16) {
			pkt[0] = 1
			pkt[4] = status
		})
		if err := b.deletePSKey(context.Background(), 0x028b); err == nil {
			t.Fatalf("deletePSKey falsely accepted non-8 status %d", status)
		}
	}

	// deletePSKey still rejects wrong varid, seq != 0, wrong length, or kind == 2.
	for name, mutate := range map[string]func([]uint16){
		"wrong-varid": func(pkt []uint16) { pkt[0] = 1; pkt[3] = 0x500d },
		"wrong-seq":   func(pkt []uint16) { pkt[0] = 1; pkt[2] = 1 },
		"wrong-len":   func(pkt []uint16) { pkt[0] = 1; pkt[1] = 10 },
		"wrong-kind":  func(pkt []uint16) { pkt[0] = 2 },
	} {
		t.Run(name, func(t *testing.T) {
			b, _ := newMailbox(t, mutate)
			if err := b.deletePSKey(context.Background(), 0x028b); err == nil {
				t.Fatalf("deletePSKey accepted %s", name)
			}
		})
	}
}

func makeSitelStartFrame(layout sitelHIDLayout, fragSeq byte, total uint16, msgSeq byte, payload []byte) []byte {
	frame := make([]byte, layout.ReportBytes)
	frame[0] = layout.ReportID
	frame[1] = 0x30 | (fragSeq & 15)
	binary.LittleEndian.PutUint16(frame[2:4], total)
	frame[4] = msgSeq
	copy(frame[5:], payload)
	return frame
}

func makeSitelContFrame(layout sitelHIDLayout, fragSeq byte, payload []byte) []byte {
	frame := make([]byte, layout.ReportBytes)
	frame[0] = layout.ReportID
	frame[1] = 0x40 | (fragSeq & 15)
	copy(frame[2:], payload)
	return frame
}

func makeSitelAckFrame(layout sitelHIDLayout, fragSeq, ackSeq byte) []byte {
	frame := make([]byte, layout.ReportBytes)
	frame[0] = layout.ReportID
	frame[1] = 0x50 | (fragSeq & 15)
	frame[2] = ackSeq
	return frame
}

func TestSitelHIDAndLinkVendorDECTDropAndTruncatedCoexistence(t *testing.T) {
	layout := sitelHIDLayout{ReportID: 5, ReportBytes: 64, MaxMessage: 2048}

	// 1. vendorDECT=true + 0x400 truncated headset reply (op 1 GetAreaInfo AND non-op 1)
	// followed by a new 0x30 message MUST still deliver Truncated with exact trim, ACK it,
	// and deliver the new message.
	areaData := make([]byte, 17+2+5)
	binary.LittleEndian.PutUint32(areaData[0:4], 0x30000)
	binary.LittleEndian.PutUint32(areaData[4:8], 0x10000)
	areaData[15] = 2
	areaData[16] = 5
	copy(areaData[17+2:], []byte("5.20\x00"))
	gnpOp1 := append([]byte{0x00, 0x0a, 0x00, 0xc0 | byte(6+len(areaData)), 15, 1}, areaData...)
	gnpOther := []byte{0x00, 0x0a, 0x00, 0xc9, 15, 0, 0xaa, 0xbb, 0xcc}
	gnpBase := []byte{0x00, 0x01, 0x03, 0xc6, 15, 0}

	var acks []byte
	io := &scriptedSitelIO{
		reads: [][]byte{
			makeSitelStartFrame(layout, 0, 0x0400, 0, gnpOp1),
			makeSitelStartFrame(layout, 1, 0x0400, 1, gnpOther),
			makeSitelStartFrame(layout, 2, uint16(len(gnpBase)), 2, gnpBase),
		},
		onWrite: func(raw []byte) {
			if raw[1]>>4 == 5 {
				acks = append(acks, raw[2])
			}
		},
	}
	link := &sitelLink{
		io:         io,
		in:         layout,
		out:        layout,
		rx:         sitelHIDAssembler{layout: layout, vendorDECT: true},
		ready:      true,
		timeout:    time.Second,
		vendorDECT: true,
	}
	got1, err := link.receive(context.Background())
	if err != nil || !bytes.Equal(got1, gnpOp1) {
		t.Fatalf("vendorDECT truncated op=1 failed: got=%x want=%x err=%v", got1, gnpOp1, err)
	}
	got2, err := link.receive(context.Background())
	if err != nil || !bytes.Equal(got2, gnpOther) {
		t.Fatalf("vendorDECT truncated non-op1 failed: got=%x want=%x err=%v", got2, gnpOther, err)
	}
	got3, err := link.receive(context.Background())
	if err != nil || !bytes.Equal(got3, gnpBase) {
		t.Fatalf("vendorDECT trailing message failed: got=%x want=%x err=%v", got3, gnpBase, err)
	}
	if !bytes.Equal(acks, []byte{0, 1, 2}) || link.rxMessage != 3 {
		t.Fatalf("acks=%v rxMessage=%d, want [0 1 2] and 3", acks, link.rxMessage)
	}

	// 2. vendorDECT=true drops unfinished non-truncated message on new 0x30 with:
	// (a) same msgSeq=S, (b) S+1 single-frame, (c) S+1 multi-frame, (d) 255->0 wrap, (e) chained drops.
	partial := []byte{0x00, 0x01, 0x01, 0xc6, 15, 0} // non-headset, total=100 (unfinished)
	finalSingle := []byte{0x00, 0x01, 0x02, 0xc7, 15, 0, 0x99}
	finalMulti := bytes.Repeat([]byte{0x42}, 70)

	cases := []struct {
		name     string
		startSeq byte
		frames   [][]byte
		want     []byte
		wantNext byte
	}{
		{
			name:     "same-seq-single",
			startSeq: 4,
			frames: [][]byte{
				makeSitelStartFrame(layout, 0, 100, 4, partial),
				makeSitelStartFrame(layout, 1, uint16(len(finalSingle)), 4, finalSingle),
			},
			want:     finalSingle,
			wantNext: 5,
		},
		{
			name:     "next-seq-single",
			startSeq: 4,
			frames: [][]byte{
				makeSitelStartFrame(layout, 0, 100, 4, partial),
				makeSitelStartFrame(layout, 1, uint16(len(finalSingle)), 5, finalSingle),
			},
			want:     finalSingle,
			wantNext: 6,
		},
		{
			name:     "next-seq-multi",
			startSeq: 4,
			frames: [][]byte{
				makeSitelStartFrame(layout, 0, 100, 4, partial),
				makeSitelStartFrame(layout, 1, uint16(len(finalMulti)), 5, finalMulti[:59]),
				makeSitelContFrame(layout, 2, finalMulti[59:]),
			},
			want:     finalMulti,
			wantNext: 6,
		},
		{
			name:     "wrap-255-to-0",
			startSeq: 255,
			frames: [][]byte{
				makeSitelStartFrame(layout, 0, 100, 255, partial),
				makeSitelStartFrame(layout, 1, uint16(len(finalSingle)), 0, finalSingle),
			},
			want:     finalSingle,
			wantNext: 1,
		},
		{
			name:     "chained-drops",
			startSeq: 10,
			frames: [][]byte{
				makeSitelStartFrame(layout, 0, 100, 10, partial),
				makeSitelStartFrame(layout, 1, 100, 11, partial),
				makeSitelStartFrame(layout, 2, uint16(len(finalSingle)), 12, finalSingle),
			},
			want:     finalSingle,
			wantNext: 13,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := &sitelLink{
				io:         &scriptedSitelIO{reads: tc.frames},
				in:         layout,
				out:        layout,
				rx:         sitelHIDAssembler{layout: layout, vendorDECT: true},
				rxMessage:  tc.startSeq,
				ready:      true,
				timeout:    time.Second,
				vendorDECT: true,
			}
			got, err := l.receive(context.Background())
			if err != nil {
				t.Fatalf("receive failed: %v", err)
			}
			if !bytes.Equal(got, tc.want) || l.rxMessage != tc.wantNext {
				t.Fatalf("got len=%d rxMessage=%d, want len=%d rxMessage=%d", len(got), l.rxMessage, len(tc.want), tc.wantNext)
			}
		})
	}

	// Bogus sequence jump S -> S+2 MUST still fail closed even under vendorDECT.
	jumpLink := &sitelLink{
		io: &scriptedSitelIO{reads: [][]byte{
			makeSitelStartFrame(layout, 0, 100, 4, partial),
			makeSitelStartFrame(layout, 1, uint16(len(finalSingle)), 6, finalSingle),
		}},
		in:         layout,
		out:        layout,
		rx:         sitelHIDAssembler{layout: layout, vendorDECT: true},
		rxMessage:  4,
		ready:      true,
		timeout:    time.Second,
		vendorDECT: true,
	}
	if _, err := jumpLink.receive(context.Background()); err == nil || !strings.Contains(err.Error(), "sequence mismatch") {
		t.Fatalf("bogus S+2 jump should fail closed, got: %v", err)
	}

	// vendorDECT=false MUST still reject interrupted non-truncated message.
	strictLink := &sitelLink{
		io: &scriptedSitelIO{reads: [][]byte{
			makeSitelStartFrame(layout, 0, 100, 0, partial),
			makeSitelStartFrame(layout, 1, uint16(len(finalSingle)), 0, finalSingle),
		}},
		in:         layout,
		out:        layout,
		rx:         sitelHIDAssembler{layout: layout, vendorDECT: false},
		ready:      true,
		timeout:    time.Second,
		vendorDECT: false,
	}
	if _, err := strictLink.receive(context.Background()); err == nil || !strings.Contains(err.Error(), "interrupted an incomplete message") {
		t.Fatalf("vendorDECT=false should reject interrupted message, got: %v", err)
	}
}

func TestSitelLinkVendorDECTAckHandlingAndFiveByteNAK(t *testing.T) {
	layout := sitelHIDLayout{ReportID: 5, ReportBytes: 64, MaxMessage: 1024}

	// 1. vendorDECT=true with a constant-0 ACK peer succeeds across multiple send() calls.
	constZeroLink := &sitelLink{
		io: &scriptedSitelIO{reads: [][]byte{
			makeSitelAckFrame(layout, 0, 0),
			makeSitelAckFrame(layout, 1, 0),
			makeSitelAckFrame(layout, 2, 0),
			makeSitelAckFrame(layout, 3, 0),
		}},
		in:         layout,
		out:        layout,
		rx:         sitelHIDAssembler{layout: layout, vendorDECT: true},
		ready:      true,
		timeout:    20 * time.Millisecond,
		vendorDECT: true,
	}
	for i := range 4 {
		if err := constZeroLink.send(context.Background(), []byte{1, 0, byte(i + 1), 0x46, 15, 0}); err != nil {
			t.Fatalf("constant-0 ACK send #%d failed: %v", i, err)
		}
	}
	if constZeroLink.txSeqMatched {
		t.Fatal("constant-0 ACK peer should never set txSeqMatched")
	}

	// 2. vendorDECT=true with sequence-echoing peer: after proving 0->0 and 1->1,
	// a stale duplicate ACK(1) sitting in input does NOT falsely ACK txMessage=2!
	echoIO := &scriptedSitelIO{reads: [][]byte{
		makeSitelAckFrame(layout, 0, 0), // proves 0->0
		makeSitelAckFrame(layout, 1, 1), // proves 1->1 (txSeqMatched=true)
		makeSitelAckFrame(layout, 2, 1), // STALE duplicate ACK(1) with new fragSeq=2!
		makeSitelAckFrame(layout, 3, 2), // real ACK(2)
	}}
	echoLink := &sitelLink{
		io:         echoIO,
		in:         layout,
		out:        layout,
		rx:         sitelHIDAssembler{layout: layout, vendorDECT: true},
		ready:      true,
		timeout:    25 * time.Millisecond,
		vendorDECT: true,
	}
	for i := range 3 {
		if err := echoLink.send(context.Background(), []byte{1, 0, byte(i + 1), 0x46, 15, 0}); err != nil {
			t.Fatalf("echoing peer send #%d failed: %v", i, err)
		}
	}
	if !echoLink.txSeqMatched {
		t.Fatal("echoing peer did not set txSeqMatched after 0->0 and 1->1")
	}
	if len(echoIO.reads) != 0 {
		t.Fatalf("stale ACK(1) falsely completed send(2) leaving %d unread frames", len(echoIO.reads))
	}

	// 3. vendorDECT=false rejects mismatched ACK (times out).
	strictLink := &sitelLink{
		io: &scriptedSitelIO{reads: [][]byte{
			makeSitelAckFrame(layout, 0, 0), // send 0 ok
			makeSitelAckFrame(layout, 1, 0), // wrong ACK for send 1
		}},
		in:         layout,
		out:        layout,
		rx:         sitelHIDAssembler{layout: layout, vendorDECT: false},
		ready:      true,
		timeout:    5 * time.Millisecond,
		vendorDECT: false,
	}
	if err := strictLink.send(context.Background(), []byte{1, 0, 1, 0x46, 15, 0}); err != nil {
		t.Fatalf("strict send 0 failed: %v", err)
	}
	if err := strictLink.send(context.Background(), []byte{1, 0, 2, 0x46, 15, 0}); err == nil {
		t.Fatal("vendorDECT=false accepted mismatched ACK")
	}

	// 4. sitelRequester.request receiving a 5-byte FWU NAK [00 addr seq c5 fe]
	// immediately returns errSitelRejected instead of waiting for timeout.
	nakPayload := []byte{0x00, 0x0a, 0x01, 0xc5, 0xfe}
	nakLink := &sitelLink{
		io: &scriptedSitelIO{reads: [][]byte{
			makeSitelAckFrame(layout, 0, 0),
			makeSitelStartFrame(layout, 1, uint16(len(nakPayload)), 0, nakPayload),
		}},
		in:      layout,
		out:     layout,
		rx:      sitelHIDAssembler{layout: layout},
		ready:   true,
		timeout: 50 * time.Millisecond,
	}
	req := &sitelRequester{link: nakLink, address: 10, timeout: 5 * time.Second}
	started := time.Now()
	_, err := req.request(context.Background(), 0, nil)
	if !errors.Is(err, errSitelRejected) {
		t.Fatalf("5-byte FWU NAK returned %v, want errSitelRejected", err)
	}
	if time.Since(started) > time.Second {
		t.Fatalf("5-byte FWU NAK waited for timeout (%v)", time.Since(started))
	}
}

type slowBootEngage75Backend struct {
	*engage75World
	sleeps        []time.Duration
	sleepHook     func(context.Context, time.Duration) error
	slowBootPolls int
	firstPSRBoot  int
}

func (b *slowBootEngage75Backend) sleep(ctx context.Context, d time.Duration) error {
	b.sleeps = append(b.sleeps, d)
	if b.sleepHook != nil {
		return b.sleepHook(ctx, d)
	}
	return ctx.Err()
}

func (b *slowBootEngage75Backend) boot(ctx context.Context, device USBDevice) (*sitelDECTConnection, error) {
	conn, err := b.engage75World.boot(ctx, device)
	if err != nil {
		return nil, err
	}
	wire := conn.Root.link.io.(*sitelBootPeer)
	wire.onPacket = func(packet []byte) ([]byte, error) {
		if len(packet) > 5 && packet[4] == 15 && packet[5] >= 0x0b && packet[5] <= 0x15 {
			return simulateSitelSPIPacket(packet, b)
		}
		// Delegate non-SPI frames through the base world's original handler.
		return b.baseBootHandle(ctx, packet)
	}
	return conn, nil
}

func (b *slowBootEngage75Backend) baseBootHandle(_ context.Context, packet []byte) ([]byte, error) {
	plain := &sitelBootPeer{world: b.base, endpoints: map[byte]*sitelTestDevice{1: b.base, 10: b.head, 3: b.mmi}}
	return plain.handle(packet)
}

func (b *slowBootEngage75Backend) read(ctx context.Context, address uint16, count int, verified bool) ([]uint16, error) {
	if b.application && b.radio.boots >= 2 && address == 0x80 && b.slowBootPolls > 0 {
		b.slowBootPolls--
		return make([]uint16, count), nil
	}
	return b.engage75World.read(ctx, address, count, verified)
}

func (b *slowBootEngage75Backend) write(ctx context.Context, address uint16, words []uint16, verified bool) error {
	if b.application && address == 0x320 && b.mailbox.memory[0x300] == 4 && b.mailbox.memory[0x400] == 2 && b.firstPSRBoot == 0 {
		b.firstPSRBoot = b.radio.boots
	}
	return b.engage75World.write(ctx, address, words, verified)
}

func TestEngage75TransferRadioRestartReadinessAndCancellation(t *testing.T) {
	commandLineRiskAccepted.Store(true)
	t.Cleanup(func() { commandLineRiskAccepted.Store(false) })

	// 1. Target 24 runs xap.reset + xap.resume (boots 1->2) + 2s sleep + post-restart
	// discoverSitelBCCMD (tolerating 2 slow-boot 0x80==0 polls) BEFORE first PSR write.
	w := newEngage75World(syntheticEngage75Archive(), 0x35)
	b := &slowBootEngage75Backend{engage75World: w, slowBootPolls: 2}
	conn, err := b.boot(context.Background(), w.base.device())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	prepared, err := prepareSitelDECTTransfer(context.Background(), b, conn, w.archive)
	if err != nil {
		t.Fatal(err)
	}
	state := dectTestState(w.sitelDECTWorld)
	state.Protocol = 4
	state.SitelDECT = &sitelDECTRecovery{HeadsetImagePID: engage75Profile.HeadsetImagePID, LanguageRegion: 7}
	if err := transferEngage75Components(context.Background(), b, conn, w.archive, prepared, &state, func() error { return nil }, nil); err != nil {
		t.Fatalf("transferEngage75Components with slow radio boot failed: %v", err)
	}
	if b.radio.boots != 2 || b.firstPSRBoot != 2 {
		t.Fatalf("radio boots=%d firstPSRBoot=%d, want 2 and 2", b.radio.boots, b.firstPSRBoot)
	}
	if !slices.Contains(b.sleeps, 2*time.Second) {
		t.Fatalf("expected 2s radio restart wait, got sleeps=%v", b.sleeps)
	}
	if b.slowBootPolls != 0 || !state.SitelDECT.SettingsVerified {
		t.Fatalf("slow-boot readiness poll or settings verification incomplete: polls=%d verified=%v", b.slowBootPolls, state.SitelDECT.SettingsVerified)
	}

	// 2. Context cancellation during xap.reset, xap.resume, and the 2s sleep aborts
	// immediately with context.Canceled, sends 0 PSR writes, and keeps SettingsVerified=false.
	for _, cancelAt := range []string{"reset", "resume", "sleep"} {
		t.Run("cancel-"+cancelAt, func(t *testing.T) {
			wCancel := newEngage75World(syntheticEngage75Archive(), 0x35)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			bCancel := &slowBootEngage75Backend{engage75World: wCancel}
			if cancelAt == "sleep" {
				bCancel.sleepHook = func(_ context.Context, d time.Duration) error {
					if d == 2*time.Second {
						cancel()
						return context.Canceled
					}
					return nil
				}
			}
			connCancel, err := bCancel.engage75World.boot(context.Background(), wCancel.base.device())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = connCancel.Close() }()
			wire := connCancel.Root.link.io.(*sitelBootPeer)
			orig := wire.onPacket
			wire.onPacket = func(packet []byte) ([]byte, error) {
				if len(packet) > 5 && packet[4] == 15 && packet[5] >= 0x0b && packet[5] <= 0x15 {
					addr := binary.LittleEndian.Uint16(packet[6:8])
					// During target 24 (wCancel.radio.boots == 1):
					// xap.reset writes 0xf82f; xap.resume reads 0xffe9.
					if wCancel.radio.boots == 1 {
						if cancelAt == "reset" && packet[3] == 0x80 && addr == 0xf82f {
							cancel()
							return nil, context.Canceled
						}
						if cancelAt == "resume" && packet[3] == 0x40 && addr == 0xffe9 {
							cancel()
							return nil, context.Canceled
						}
					}
				}
				return orig(packet)
			}
			prepCancel, err := prepareSitelDECTTransfer(context.Background(), bCancel, connCancel, wCancel.archive)
			if err != nil {
				t.Fatal(err)
			}
			st := dectTestState(wCancel.sitelDECTWorld)
			st.Protocol = 4
			st.SitelDECT = &sitelDECTRecovery{HeadsetImagePID: engage75Profile.HeadsetImagePID, LanguageRegion: 7}
			err = transferEngage75Components(ctx, bCancel, connCancel, wCancel.archive, prepCancel, &st, func() error { return nil }, nil)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("cancel-%s returned %v, want context.Canceled", cancelAt, err)
			}
			if wCancel.settingsWrites != 0 || st.SitelDECT.SettingsVerified {
				t.Fatalf("cancel-%s leaked PSR writes=%d verified=%v", cancelAt, wCancel.settingsWrites, st.SitelDECT.SettingsVerified)
			}
		})
	}
}

type vendorPreflightIO struct {
	queries [][3]byte // {address, class, op}
	handler func(ctx context.Context, addr, class, op byte) ([]byte, bool, error)
	queue   [][]byte
}

func (p *vendorPreflightIO) Write(ctx context.Context, packet []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	addr, seq, class, op := packet[1], packet[3], packet[5], packet[6]
	p.queries = append(p.queries, [3]byte{addr, class, op})
	data, nak, err := p.handler(ctx, addr, class, op)
	if err != nil {
		return err
	}
	if nak {
		p.queue = append(p.queue, []byte{5, 0, addr, seq, 0xc6, 0xfe, class})
		return nil
	}
	reply := append([]byte{5, 0, addr, seq, 0xc0 | byte(6+len(data)), class, op}, data...)
	p.queue = append(p.queue, reply)
	return nil
}

func (p *vendorPreflightIO) Read(ctx context.Context) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(p.queue) == 0 {
		return nil, context.DeadlineExceeded
	}
	next := p.queue[0]
	p.queue = p.queue[1:]
	return next, nil
}

func TestEngage75VendorPreflightAndAfterRestart(t *testing.T) {
	// 1. Base status busy bit set -> refuses clearly as busy (no "identity query").
	busyIO := &vendorPreflightIO{handler: func(_ context.Context, _, class, _ byte) ([]byte, bool, error) {
		if class == engage75StatusClass {
			return []byte{0x04, 0x00}, false, nil
		}
		return []byte{0}, false, nil
	}}
	err := (&sitelRuntime{io: busyIO}).engage75VendorPreflight(context.Background())
	if err == nil || !strings.Contains(err.Error(), "busy") || strings.Contains(err.Error(), "identity query") {
		t.Fatalf("busy preflight error = %v", err)
	}
	var idErr *dectIdentityError
	if errors.As(err, &idErr) {
		t.Fatalf("preflight error should not masquerade as dectIdentityError: %v", err)
	}

	// 2. Camera busy at addr 1 and addr 2.
	for _, busyAddr := range []byte{1, 2} {
		camIO := &vendorPreflightIO{handler: func(_ context.Context, addr, class, _ byte) ([]byte, bool, error) {
			switch class {
			case engage75StatusClass:
				return []byte{0x00, 0x00}, false, nil
			case engage75CameraClass:
				if addr == busyAddr {
					return []byte{1}, false, nil
				}
				return []byte{0}, false, nil
			default:
				return []byte{1}, false, nil
			}
		}}
		if err := (&sitelRuntime{io: camIO}).engage75VendorPreflight(context.Background()); err == nil || !strings.Contains(err.Error(), "busy") {
			t.Fatalf("camera busy at addr %d error = %v", busyAddr, err)
		}
	}

	// 3. Camera NAK at addr 1 breaks immediately (does not query addr 2) and continues to dock check.
	camNakIO := &vendorPreflightIO{handler: func(_ context.Context, addr, class, _ byte) ([]byte, bool, error) {
		switch class {
		case engage75StatusClass:
			return []byte{0x00, 0x00}, false, nil
		case engage75CameraClass:
			if addr == 2 {
				t.Fatal("camera addr 2 should not be queried after addr 1 NAK")
			}
			return nil, true, nil
		case engage75DockedClass:
			return []byte{1}, false, nil
		}
		return nil, false, errors.New("unexpected query")
	}}
	if err := (&sitelRuntime{io: camNakIO}).engage75VendorPreflight(context.Background()); err != nil {
		t.Fatalf("camera NAK + docked preflight failed: %v", err)
	}

	// 4. Dock status: byte 0, empty, NAK, and byte 1.
	for _, tc := range []struct {
		name    string
		data    []byte
		nak     bool
		wantErr string
		wantRej bool
	}{
		{"undocked-zero", []byte{0}, false, "dock", false},
		{"undocked-empty", nil, false, "dock", false},
		{"dock-nak", nil, true, "headset dock state", true},
		{"docked-ok", []byte{1}, false, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dockIO := &vendorPreflightIO{handler: func(_ context.Context, _, class, _ byte) ([]byte, bool, error) {
				switch class {
				case engage75StatusClass:
					return []byte{0, 0}, false, nil
				case engage75CameraClass:
					return []byte{0}, false, nil
				case engage75DockedClass:
					return tc.data, tc.nak, nil
				}
				return nil, false, nil
			}}
			err := (&sitelRuntime{io: dockIO}).engage75VendorPreflight(context.Background())
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("expected nil, got %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("got err=%v, want substring %q", err, tc.wantErr)
			}
			if tc.wantRej && !errors.Is(err, errSitelRejected) {
				t.Fatalf("expected errSitelRejected wrap, got %v", err)
			}
		})
	}

	// 5. Cancelled context after status check short-circuits without camera/dock queries.
	ctx, cancel := context.WithCancel(context.Background())
	cancelIO := &vendorPreflightIO{handler: func(_ context.Context, _, class, _ byte) ([]byte, bool, error) {
		if class == engage75StatusClass {
			cancel()
			return nil, false, context.Canceled
		}
		return []byte{0}, false, nil
	}}
	if err := (&sitelRuntime{io: cancelIO}).engage75VendorPreflight(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if len(cancelIO.queries) != 1 {
		t.Fatalf("cancelled preflight kept querying: %v", cancelIO.queries)
	}

	// 6. afterRestart drops vendor flag on nativeSitelDECTBackend.
	post := afterRestart(nativeSitelDECTBackend{vendor: true})
	native, ok := post.(nativeSitelDECTBackend)
	if !ok || native.vendor {
		t.Fatalf("afterRestart did not clear vendor flag: %+v", post)
	}
}

type fakeEntryBackend struct {
	sitelDECTBackend
	attached       bool
	waitFn         func(ctx context.Context, prev USBDevice, pid uint16) (USBDevice, error)
	enterFn        func(ctx context.Context, device USBDevice, address byte) error
	enteredDevices []USBDevice
}

func (f *fakeEntryBackend) stillAttached(USBDevice) bool { return f.attached }
func (f *fakeEntryBackend) wait(ctx context.Context, prev USBDevice, pid uint16) (USBDevice, error) {
	return f.waitFn(ctx, prev, pid)
}
func (f *fakeEntryBackend) enter(ctx context.Context, device USBDevice, address byte) error {
	f.enteredDevices = append(f.enteredDevices, device)
	if f.enterFn != nil {
		return f.enterFn(ctx, device, address)
	}
	return nil
}

func TestEnterEngage75BootloaderAndVendorEnterPacket(t *testing.T) {
	oldTick, oldProbe := engage75EntryTick, engage75EntryProbe
	engage75EntryTick = 5 * time.Millisecond
	engage75EntryProbe = 5 * time.Millisecond
	t.Cleanup(func() {
		engage75EntryTick = oldTick
		engage75EntryProbe = oldProbe
	})

	runtimeDev := USBDevice{VendorID: JabraVendorID, ProductID: 0x1110, SysPath: "/sys/usb/1-2", attachment: &usbAttachment{fingerprint: "fp-1"}}
	bootDev := USBDevice{VendorID: JabraVendorID, ProductID: 0x1111, SysPath: "/sys/usb/1-2", attachment: &usbAttachment{fingerprint: "fp-boot"}}

	// 1. Base stays in application mode (stillAttached==true) on tick 1 -> re-sends enter ->
	// succeeds on tick 2 when bootPID arrives!
	bootWaits := 0
	bStill := &fakeEntryBackend{
		attached: true,
		waitFn: func(_ context.Context, _ USBDevice, pid uint16) (USBDevice, error) {
			if pid == 0x1111 {
				bootWaits++
				if bootWaits == 1 {
					return USBDevice{}, context.DeadlineExceeded
				}
				return bootDev, nil
			}
			return USBDevice{}, context.DeadlineExceeded
		},
	}
	got, err := enterEngage75Bootloader(context.Background(), bStill, runtimeDev, 1, 0x1111)
	if err != nil || got.ProductID != 0x1111 || len(bStill.enteredDevices) != 1 {
		t.Fatalf("still-attached retry failed: got=%+v err=%v enters=%d", got, err, len(bStill.enteredDevices))
	}

	// 2. Base re-enumerates back to runtime PID (new fp-2) -> updates device, re-sends enter on fp-2,
	// and subsequent boot wait receives fp-2 as previous!
	runtimeDev2 := USBDevice{VendorID: JabraVendorID, ProductID: 0x1110, SysPath: "/sys/usb/1-2", attachment: &usbAttachment{fingerprint: "fp-2"}}
	var bootWaitPrevs []string
	bReenum := &fakeEntryBackend{
		attached: false,
		waitFn: func(_ context.Context, prev USBDevice, pid uint16) (USBDevice, error) {
			if pid == 0x1111 {
				bootWaitPrevs = append(bootWaitPrevs, prev.attachment.fingerprint)
				if len(bootWaitPrevs) == 1 {
					return USBDevice{}, context.DeadlineExceeded
				}
				return bootDev, nil
			}
			return runtimeDev2, nil
		},
	}
	got, err = enterEngage75Bootloader(context.Background(), bReenum, runtimeDev, 1, 0x1111)
	if err != nil || got.ProductID != 0x1111 {
		t.Fatalf("re-enumerated runtime retry failed: got=%+v err=%v", got, err)
	}
	if len(bReenum.enteredDevices) != 1 || bReenum.enteredDevices[0].attachment.fingerprint != "fp-2" {
		t.Fatalf("enter did not use new runtime attachment: %+v", bReenum.enteredDevices)
	}
	if !slices.Equal(bootWaitPrevs, []string{"fp-1", "fp-2"}) {
		t.Fatalf("boot wait previous attachments = %v, want [fp-1 fp-2]", bootWaitPrevs)
	}

	// 3. Re-sending enter hits sitelDisconnect (base detached right at resend) -> continues and succeeds!
	discWaits := 0
	bDisc := &fakeEntryBackend{
		attached: true,
		waitFn: func(_ context.Context, _ USBDevice, pid uint16) (USBDevice, error) {
			if pid == 0x1111 {
				discWaits++
				if discWaits == 1 {
					return USBDevice{}, context.DeadlineExceeded
				}
				return bootDev, nil
			}
			return USBDevice{}, context.DeadlineExceeded
		},
		enterFn: func(context.Context, USBDevice, byte) error { return syscall.ENODEV },
	}
	if _, err := enterEngage75Bootloader(context.Background(), bDisc, runtimeDev, 1, 0x1111); err != nil {
		t.Fatalf("disconnect race during re-entry should continue to next boot wait: %v", err)
	}

	// 4. Exhausts all 3 attempts -> returns error naming bootPID and attempt count.
	bFail := &fakeEntryBackend{
		attached: true,
		waitFn: func(context.Context, USBDevice, uint16) (USBDevice, error) {
			return USBDevice{}, context.DeadlineExceeded
		},
	}
	if _, err := enterEngage75Bootloader(context.Background(), bFail, runtimeDev, 1, 0x1111); err == nil || !strings.Contains(err.Error(), "0x1111") || !strings.Contains(err.Error(), "3 tries") {
		t.Fatalf("exhausted attempts error = %v", err)
	}
	if len(bFail.enteredDevices) != 2 {
		t.Fatalf("expected 2 re-sends across 3 attempts, got %d", len(bFail.enteredDevices))
	}

	// 5. Honors parent context cancellation immediately.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := enterEngage75Bootloader(ctx, bFail, runtimeDev, 1, 0x1111); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled context returned %v, want context.Canceled", err)
	}

	// 6. `dectEnterBody`: vendor:true sends []byte{0} for Engage 75, Engage 65,
	// and Engage 45 SE runtime PIDs by default, and nil for legacy Pro models,
	// boot PIDs, and vendor:false.
	for _, pid := range append(slices.Clone(engage75Profile.RuntimePIDs), 0x1123, 0x1126) {
		if body := dectEnterBody(true, pid); !bytes.Equal(body, []byte{0}) {
			t.Fatalf("dectEnterBody(true, 0x%04x) = %x, want [00]", pid, body)
		}
		if body := dectEnterBody(false, pid); body != nil {
			t.Fatalf("dectEnterBody(false, 0x%04x) = %x, want nil", pid, body)
		}
	}
	for _, pid := range []uint16{0x1040, 0x1021, 0x1016, 0x1111, 0x1119, 0x1125} {
		if body := dectEnterBody(true, pid); body != nil {
			t.Fatalf("dectEnterBody(true, 0x%04x) = %x, want nil", pid, body)
		}
	}
}

type scriptedSitelPeer struct {
	fn func(ctx context.Context, op byte, data []byte) ([]byte, error)
}

func (s scriptedSitelPeer) request(ctx context.Context, op byte, data []byte) ([]byte, error) {
	return s.fn(ctx, op, data)
}

func makeRawSitelInfo17(pid uint16, sectorSize, writeSize uint32, mode byte) []byte {
	raw := make([]byte, 17)
	binary.LittleEndian.PutUint32(raw[0:4], uint32(JabraVendorID)<<16|uint32(pid))
	binary.LittleEndian.PutUint32(raw[4:8], 0x100)
	binary.LittleEndian.PutUint32(raw[8:12], sectorSize)
	binary.LittleEndian.PutUint32(raw[12:16], writeSize)
	raw[16] = mode
	return raw
}

func TestEngage75VendorLoaderOrderAndHeadsetSwitch(t *testing.T) {
	oldReq, oldBudget, oldSettle := engage75FWURequestTimeout, engage75HeadsetSwitchBudget, engage75HeadsetSwitchSettle
	engage75FWURequestTimeout = 20 * time.Millisecond
	engage75HeadsetSwitchBudget = 200 * time.Millisecond
	engage75HeadsetSwitchSettle = time.Millisecond
	t.Cleanup(func() {
		engage75FWURequestTimeout = oldReq
		engage75HeadsetSwitchBudget = oldBudget
		engage75HeadsetSwitchSettle = oldSettle
	})

	// 1. Vendor preparation queries {1, 3, 10} before any op 0x01 area request,
	// NEVER sends op 0x05 to display (addr 3) even if display reports Mode == 1,
	// and rejects base (addr 1) in Mode == 1.
	w := newEngage75World(syntheticEngage75Archive(), 0x35)
	w.mmi.applicationMode = true // display reports Mode == 1!
	conn, err := w.boot(context.Background(), w.base.device())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	wire := conn.Root.link.io.(*sitelBootPeer)
	orig := wire.onPacket
	var trace [][2]byte // {address, op}
	wire.onPacket = func(packet []byte) ([]byte, error) {
		trace = append(trace, [2]byte{packet[0], packet[5]})
		return orig(packet)
	}
	if _, err := prepareSitelDECTTransferPolicy(context.Background(), w, conn, w.archive, false); err != nil {
		t.Fatalf("vendor prepare with display Mode==1 failed: %v", err)
	}
	firstArea := -1
	var vendorOrder []byte
	for i, step := range trace {
		if step[0] == 3 && step[1] == 5 {
			t.Fatal("vendor path sent op 0x05 mode switch to display (address 3)")
		}
		if step[1] == 1 && firstArea == -1 {
			firstArea = i
		}
	}
	if firstArea < 3 {
		t.Fatalf("op 0x01 arrived before vendor discovery completed: trace=%v", trace)
	}
	// The last 3 op 0x00 calls before first op 0x01 must be {1, 3, 10} in vendor order
	// (after collectEngage75ImageInfo's own {1, 10, 3} read-only barrier).
	for _, step := range trace[:firstArea] {
		if step[1] == 0 {
			vendorOrder = append(vendorOrder, step[0])
		}
	}
	if len(vendorOrder) < 3 || !bytes.Equal(vendorOrder[len(vendorOrder)-3:], []byte{1, 3, 10}) {
		t.Fatalf("vendor discovery order before first op 0x01 = %v, want suffix [1 3 10]", vendorOrder)
	}

	// Base in Mode == 1 must be rejected by engage75VendorEndpointInfo.
	basePeer := scriptedSitelPeer{fn: func(_ context.Context, op byte, _ []byte) ([]byte, error) {
		if op == 0 {
			return makeRawSitelInfo17(0x1111, 4096, 256, 1), nil
		}
		return nil, errors.New("unexpected op")
	}}
	if _, err := engage75VendorEndpointInfo(context.Background(), w, basePeer, 1, uint32(JabraVendorID)<<16|0x1111); err == nil || !strings.Contains(err.Error(), "application mode") {
		t.Fatalf("base Mode==1 should fail, got %v", err)
	}

	// 2. Regression test (#143 Finding #3): 17-byte zero-version GetInfo with
	// SectorSize == 4096 keeps 4096 on headset (10) and display (3), while base (1)
	// still overrides 4096 -> 65536!
	for _, tc := range []struct {
		addr       byte
		pid        uint16
		wantSector uint32
	}{
		{1, 0x1111, 65536},
		{3, 0x1117, 4096},
		{10, 0x1116, 4096},
	} {
		peer := scriptedSitelPeer{fn: func(_ context.Context, op byte, _ []byte) ([]byte, error) {
			if op == 0 {
				return makeRawSitelInfo17(tc.pid, 4096, 256, 0), nil
			}
			return nil, errors.New("unexpected op")
		}}
		gotInfo, err := engage75VendorEndpointInfo(context.Background(), w, peer, tc.addr, uint32(JabraVendorID)<<16|uint32(tc.pid))
		if err != nil {
			t.Fatalf("addr %d GetInfo failed: %v", tc.addr, err)
		}
		if gotInfo.SectorSize != tc.wantSector {
			t.Fatalf("addr %d SectorSize = %d, want %d", tc.addr, gotInfo.SectorSize, tc.wantSector)
		}
	}

	// 3. switchEngage75Headset:
	// - tolerates DeadlineExceeded on op 0x05 and op 0x00,
	// - re-sends op 0x05 if poll still returns Mode == 1,
	// - sleeps engage75HeadsetSwitchSettle on op 0x05 success,
	// - preserves 4096 sector size on 17-byte zero-version reply after switch!
	var ops []byte
	var slept []time.Duration
	step := 0
	headPeer := scriptedSitelPeer{fn: func(_ context.Context, op byte, data []byte) ([]byte, error) {
		ops = append(ops, op)
		step++
		switch step {
		case 1: // first op 0x05 times out -> still polls
			if op != 5 || !bytes.Equal(data, []byte{3}) {
				t.Fatalf("step 1 got op=%d data=%x", op, data)
			}
			return nil, context.DeadlineExceeded
		case 2: // first op 0x00 poll times out -> retries poll
			return nil, context.DeadlineExceeded
		case 3: // poll still returns Mode==1 -> re-sends op 0x05
			return makeRawSitelInfo17(0x1116, 4096, 256, 1), nil
		case 4: // second op 0x05 succeeds -> sleeps engage75HeadsetSwitchSettle
			if op != 5 || !bytes.Equal(data, []byte{3}) {
				t.Fatalf("step 4 got op=%d data=%x", op, data)
			}
			return []byte{0}, nil
		case 5: // poll returns Mode==0 with 4096-byte sectors
			return makeRawSitelInfo17(0x1116, 4096, 256, 0), nil
		default:
			return nil, errors.New("unexpected extra request")
		}
	}}
	sleepRecorder := &slowBootEngage75Backend{
		engage75World: w,
		sleepHook: func(_ context.Context, d time.Duration) error {
			slept = append(slept, d)
			return nil
		},
	}
	initial := sitelDeviceInfo{ID: uint32(JabraVendorID)<<16 | 0x1116, SectorSize: 4096, WriteSize: 256, Mode: 1}
	switched, err := switchEngage75Headset(context.Background(), sleepRecorder, headPeer, initial, initial.ID)
	if err != nil {
		t.Fatalf("switchEngage75Headset failed: %v", err)
	}
	if switched.Mode != 0 || switched.SectorSize != 4096 {
		t.Fatalf("switched info = %+v, want Mode=0 SectorSize=4096", switched)
	}
	if !bytes.Equal(ops, []byte{5, 0, 0, 5, 0}) {
		t.Fatalf("switch ops = %v, want [5 0 0 5 0]", ops)
	}
	if len(slept) != 1 || slept[0] != engage75HeadsetSwitchSettle {
		t.Fatalf("slept = %v, want [%v]", slept, engage75HeadsetSwitchSettle)
	}

	// errSitelRejected during poll fails immediately as headset not connected.
	rejPeer := scriptedSitelPeer{fn: func(_ context.Context, op byte, _ []byte) ([]byte, error) {
		if op == 5 {
			return []byte{0}, nil
		}
		return nil, &sitelFWURejected{opcode: 0}
	}}
	if _, err := switchEngage75Headset(context.Background(), w, rejPeer, initial, initial.ID); !errors.Is(err, errSitelRejected) || !strings.Contains(err.Error(), "headset not connected") {
		t.Fatalf("rejected poll error = %v", err)
	}

	// Wrong info.ID after switch fails with image ID mismatch.
	wrongIDPeer := scriptedSitelPeer{fn: func(_ context.Context, op byte, _ []byte) ([]byte, error) {
		if op == 5 {
			return []byte{0}, nil
		}
		return makeRawSitelInfo17(0x1117, 4096, 256, 0), nil
	}}
	if _, err := switchEngage75Headset(context.Background(), w, wrongIDPeer, initial, initial.ID); err == nil || !strings.Contains(err.Error(), "image ID mismatch") {
		t.Fatalf("wrong ID poll error = %v", err)
	}
}

type postRestartOverrideBackend struct {
	*engage75World
	postRuntimeCalls int
	postRuntimeFn    func(call int, ctx context.Context, device USBDevice, archive *sitelDECTArchive) (sitelDECTIdentity, error)
	postWaitSerial   *string
	sleeps           int
}

func (b *postRestartOverrideBackend) runtime(ctx context.Context, device USBDevice, archive *sitelDECTArchive) (sitelDECTIdentity, error) {
	if len(b.boots) > 0 && b.postRuntimeFn != nil {
		b.postRuntimeCalls++
		return b.postRuntimeFn(b.postRuntimeCalls, ctx, device, archive)
	}
	return b.engage75World.runtime(ctx, device, archive)
}

func (b *postRestartOverrideBackend) wait(ctx context.Context, prev USBDevice, pid uint16) (USBDevice, error) {
	dev, err := b.engage75World.wait(ctx, prev, pid)
	if err != nil {
		return dev, err
	}
	if len(b.boots) > 0 && b.postWaitSerial != nil {
		dev.Serial = *b.postWaitSerial
	}
	return dev, nil
}

func (b *postRestartOverrideBackend) sleep(ctx context.Context, _ time.Duration) error {
	b.sleeps++
	return ctx.Err()
}

func TestEngage75InstallGuardsRecoveryAndPostRestart(t *testing.T) {
	commandLineRiskAccepted.Store(true)
	t.Cleanup(func() { commandLineRiskAccepted.Store(false) })
	oldDelay := engage75PostRestartRadioDelay
	engage75PostRestartRadioDelay = time.Millisecond
	t.Cleanup(func() { engage75PostRestartRadioDelay = oldDelay })

	// 1. Downgrades are refused (base, headset, or radio newer than archive) with
	// zero hardware entry and unmutated state, while upgrades to versions below
	// 5.7.1 (e.g. 4.0.0 -> 5.7.0) are allowed because Jabra only enforces version
	// floors on downgrades (PR #82 f8561cc).
	for _, component := range []string{"base", "headset", "radio"} {
		t.Run("downgrade-"+component, func(t *testing.T) {
			wDown := newEngage75World(syntheticEngage75Archive(), 0x35)
			switch component {
			case "base":
				wDown.base.version = "5.21.0"
			case "headset":
				wDown.head.version = "5.21.0"
			case "radio":
				wDown.radioVersion = "5.21.0"
			}
			downState := dectTestState(wDown.sitelDECTWorld)
			err := wDown.run(context.Background(), &downState)
			if err == nil || !strings.Contains(err.Error(), "refusing a downgrade") {
				t.Fatalf("downgrade-%s error = %v, want refusing a downgrade", component, err)
			}
			if downState.Protocol != 0 || wDown.entries != 0 || wDown.base.erases+wDown.head.erases+wDown.mmi.erases != 0 {
				t.Fatalf("downgrade-%s mutated state=%+v or touched hardware", component, downState)
			}
		})
	}
	t.Run("upgrade-below-5.7.1-allowed", func(t *testing.T) {
		archive := syntheticEngage75Archive()
		archive.Manifest.Version = "5.7.0"
		for i := range archive.Manifest.Files {
			if archive.Manifest.Files[i].Content == "firmware" || archive.Manifest.Files[i].SitelHidTargetID == "23" || archive.Manifest.Files[i].SitelHidTargetID == "24" {
				archive.Manifest.Files[i].Version = "5.7.0"
			}
		}
		for i := range archive.Images {
			if archive.Images[i].File.Content == "firmware" {
				archive.Images[i].File.Version = "5.7.0"
				// Update the embedded firmware version C-string at offset 0xc0.
				data := archive.Images[i].Segments[0].Data
				copy(data[0xc0:0xc0+10], append([]byte("5.7.0"), 0, 0, 0, 0, 0))
			}
		}
		wLow := newEngage75World(archive, 0x35)
		wLow.radioVersion = "4.0.0"
		lowState := dectTestState(wLow.sitelDECTWorld)
		if err := wLow.run(context.Background(), &lowState); err != nil {
			t.Fatalf("upgrade 4.0.0 -> 5.7.0 should succeed without a 5.7.1 floor: %v", err)
		}
		if wLow.base.version != "5.7.0" || wLow.head.version != "5.7.0" || wLow.mmi.version != "5.7.0" {
			t.Fatalf("5.7.0 upgrade versions base=%s head=%s mmi=%s", wLow.base.version, wLow.head.version, wLow.mmi.version)
		}
	})

	// 2. Fresh install when ALL components already match archive -> stops with
	// "nothing to update", 0 entries/erases, and state stays unmutated.
	wUpToDate := newEngage75World(syntheticEngage75Archive(), 0x35)
	wUpToDate.base.version = wUpToDate.base.wanted
	wUpToDate.head.version = wUpToDate.head.wanted
	wUpToDate.mmi.version = wUpToDate.mmi.wanted
	wUpToDate.radioVersion = wUpToDate.archive.Manifest.Version
	upToDateState := dectTestState(wUpToDate.sitelDECTWorld)
	err := wUpToDate.run(context.Background(), &upToDateState)
	if err == nil || !strings.Contains(err.Error(), "already runs 5.20.1 on every component; nothing to update") {
		t.Fatalf("up-to-date fresh install error = %v, want exact nothing-to-update message", err)
	}
	if upToDateState.Protocol != 0 || wUpToDate.entries != 0 || wUpToDate.base.erases+wUpToDate.head.erases+wUpToDate.mmi.erases != 0 {
		t.Fatalf("up-to-date refusal mutated state=%+v or touched hardware", upToDateState)
	}

	// 3. CRITICAL RECOVERY (#143 Finding #1): Fresh install (state.Protocol == 0) where
	// base ALREADY runs 5.20.1, BUT headset is still older (4.0.0) -> MUST NOT be blocked
	// by "nothing to update"; proceeds and updates remaining components!
	wPartial := newEngage75World(syntheticEngage75Archive(), 0x35)
	wPartial.base.version = wPartial.base.wanted // base already at 5.20.1!
	wPartial.head.version = "4.0.0"              // headset still older!
	wPartial.mmi.version = wPartial.mmi.wanted
	wPartial.radioVersion = wPartial.archive.Manifest.Version
	partialState := dectTestState(wPartial.sitelDECTWorld)
	if err := wPartial.run(context.Background(), &partialState); err != nil {
		t.Fatalf("fresh install with already-updated base and older headset was wrongly blocked: %v", err)
	}
	if wPartial.head.version != wPartial.head.wanted || wPartial.entries != 1 {
		t.Fatalf("partial-flash recovery did not update headset: head=%s entries=%d", wPartial.head.version, wPartial.entries)
	}

	// 4. Active recovery in update mode 0x1111 with missing USB serial (device.Serial == "")
	// resumes cleanly, while wrong non-empty serial in 0x1111 or empty serial in runtime fails.
	wRec := newEngage75World(syntheticEngage75Archive(), 0x35)
	recState := dectTestState(wRec.sitelDECTWorld)
	wRec.settingsFailure = true
	if err := wRec.run(context.Background(), &recState); err == nil {
		t.Fatal("expected injected interruption")
	}
	// Base is now in update mode 0x1111 and reports empty USB serial (real Engage 75 behavior).
	bootNoSerial := wRec.base.device()
	bootNoSerial.ProductID = engage75Profile.BootPID
	bootNoSerial.Serial = ""
	if err := runSitelDECTInstall(context.Background(), wRec, bootNoSerial, wRec.archive, &recState, func() error {
		copyState := recState
		if recState.SitelDECT != nil {
			copyDECT := *recState.SitelDECT
			copyState.SitelDECT = &copyDECT
		}
		wRec.saved = &copyState
		return nil
	}, nil); err != nil {
		t.Fatalf("update-mode recovery with empty USB serial failed: %v", err)
	}

	// Non empty wrong serial in update mode `0x1111` MUST STILL FAIL.
	bootWrongSerial := bootNoSerial
	bootWrongSerial.Serial = "wrong-serial"
	if err := runSitelDECTInstall(context.Background(), wRec, bootWrongSerial, wRec.archive, &recState, func() error { return nil }, nil); err == nil || !strings.Contains(err.Error(), "USB serial changed") {
		t.Fatalf("wrong non empty serial in update mode should fail, got %v", err)
	}

	// Empty USB serial with mismatched GNP base serial during incomplete runtime
	// recovery (`flashing`) MUST STILL FAIL with zero new erases.
	incompleteState := recState
	incompleteDECT := *recState.SitelDECT
	incompleteDECT.SettingsVerified = false
	incompleteState.SitelDECT = &incompleteDECT
	incompleteState.Phase = "flashing"
	runtimeNoSerial := wRec.base.device()
	runtimeNoSerial.ProductID = 0x1110
	runtimeNoSerial.Serial = ""
	erasesBefore := wRec.base.erases + wRec.head.erases + wRec.mmi.erases
	if err := runSitelDECTInstall(context.Background(), wRec, runtimeNoSerial, wRec.archive, &incompleteState, func() error { return nil }, nil); err == nil || !strings.Contains(err.Error(), "USB serial changed") {
		t.Fatalf("empty serial in incomplete runtime recovery should fail, got %v", err)
	}
	if wRec.base.erases+wRec.head.erases+wRec.mmi.erases != erasesBefore {
		t.Fatalf("incomplete runtime recovery with empty serial reached erase")
	}

	// 5. Post restart serial verification (#143 Finding #4 and issue #68):
	// verified `booting-runtime` completion accepts a changed non empty USB
	// serial across a firmware upgrade when every remaining anchor matches,
	// while a wrong target version or an empty USB and base serial MUST fail
	// closed.
	t.Run("post-restart-changed-usb-serial-verified-succeeds", func(t *testing.T) {
		wPost := newEngage75World(syntheticEngage75Archive(), 0x35)
		st := dectTestState(wPost.sitelDECTWorld)
		wPost.settingsFailure = true
		if err := wPost.run(context.Background(), &st); err == nil {
			t.Fatal("expected injected interruption")
		}
		if st.USBSerialSHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte("fixture-usb"))) {
			t.Fatalf("unexpected saved USBSerialSHA256: %q", st.USBSerialSHA256)
		}
		upgradedSerial := "upgraded-base-serial"
		backend := &postRestartOverrideBackend{engage75World: wPost, postWaitSerial: &upgradedSerial}
		bootDev := wPost.base.device()
		bootDev.ProductID = engage75Profile.BootPID
		bootDev.Serial = ""
		if err := runSitelDECTInstall(context.Background(), backend, bootDev, wPost.archive, &st, func() error {
			copyState := st
			if st.SitelDECT != nil {
				copyDECT := *st.SitelDECT
				copyState.SitelDECT = &copyDECT
			}
			wPost.saved = &copyState
			return nil
		}, nil); err != nil {
			t.Fatalf("changed non empty post restart USB serial on verified completion failed: %v", err)
		}
	})

	t.Run("post-restart-changed-usb-serial-wrong-version-fails", func(t *testing.T) {
		wPost := newEngage75World(syntheticEngage75Archive(), 0x35)
		st := dectTestState(wPost.sitelDECTWorld)
		wPost.settingsFailure = true
		if err := wPost.run(context.Background(), &st); err == nil {
			t.Fatal("expected injected interruption")
		}
		wPost.versionFault = 3
		upgradedSerial := "upgraded-base-serial"
		backend := &postRestartOverrideBackend{engage75World: wPost, postWaitSerial: &upgradedSerial}
		bootDev := wPost.base.device()
		bootDev.ProductID = engage75Profile.BootPID
		bootDev.Serial = ""
		err := runSitelDECTInstall(context.Background(), backend, bootDev, wPost.archive, &st, func() error {
			copyState := st
			if st.SitelDECT != nil {
				copyDECT := *st.SitelDECT
				copyState.SitelDECT = &copyDECT
			}
			wPost.saved = &copyState
			return nil
		}, nil)
		if err == nil || !strings.Contains(err.Error(), "DECT USB serial changed during recovery") {
			t.Fatalf("changed USB serial with wrong post restart version should fail closed, got %v", err)
		}
	})

	t.Run("post-restart-empty-usb-and-base-serial-fails", func(t *testing.T) {
		wPost := newEngage75World(syntheticEngage75Archive(), 0x35)
		st := dectTestState(wPost.sitelDECTWorld)
		wPost.settingsFailure = true
		if err := wPost.run(context.Background(), &st); err == nil {
			t.Fatal("expected injected interruption")
		}
		emptySerial := ""
		backend := &postRestartOverrideBackend{
			engage75World:  wPost,
			postWaitSerial: &emptySerial,
			postRuntimeFn: func(_ int, ctx context.Context, device USBDevice, archive *sitelDECTArchive) (sitelDECTIdentity, error) {
				id, err := wPost.runtime(ctx, device, archive)
				if err == nil {
					id.Base.Serial = ""
				}
				return id, err
			},
		}
		bootDev := wPost.base.device()
		bootDev.ProductID = engage75Profile.BootPID
		bootDev.Serial = ""
		err := runSitelDECTInstall(context.Background(), backend, bootDev, wPost.archive, &st, func() error {
			copyState := st
			if st.SitelDECT != nil {
				copyDECT := *st.SitelDECT
				copyState.SitelDECT = &copyDECT
			}
			wPost.saved = &copyState
			return nil
		}, nil)
		if err == nil || !strings.Contains(err.Error(), "DECT USB serial changed during recovery") {
			t.Fatalf("empty post restart USB and base serial should fail closed, got %v", err)
		}
	})

	t.Run("post-restart-empty-usb-serial-matching-gnp", func(t *testing.T) {
		wPost := newEngage75World(syntheticEngage75Archive(), 0x35)
		st := dectTestState(wPost.sitelDECTWorld)
		wPost.settingsFailure = true
		if err := wPost.run(context.Background(), &st); err == nil {
			t.Fatal("expected injected interruption")
		}
		emptySerial := ""
		baseGNPSerialQueries := 0
		backend := &postRestartOverrideBackend{
			engage75World:  wPost,
			postWaitSerial: &emptySerial,
			postRuntimeFn: func(_ int, ctx context.Context, device USBDevice, archive *sitelDECTArchive) (sitelDECTIdentity, error) {
				peer := &baseSerialOverrideIO{
					inner:      &engage75ManagementPeer{world: wPost},
					baseSerial: "fixture-usb",
					onQuery:    func() { baseGNPSerialQueries++ },
				}
				return (&sitelRuntime{io: peer}).identifyDECT(ctx, device, archive)
			},
		}
		bootDev := wPost.base.device()
		bootDev.ProductID = engage75Profile.BootPID
		bootDev.Serial = ""
		if err := runSitelDECTInstall(context.Background(), backend, bootDev, wPost.archive, &st, func() error {
			copyState := st
			if st.SitelDECT != nil {
				copyDECT := *st.SitelDECT
				copyState.SitelDECT = &copyDECT
			}
			wPost.saved = &copyState
			return nil
		}, nil); err != nil {
			t.Fatalf("empty post restart USB serial with matching GNP base identity failed: %v", err)
		}
		if baseGNPSerialQueries != 1 {
			t.Fatalf("post restart base GNP query 0x01 count = %d, want 1", baseGNPSerialQueries)
		}
	})

	// 6. Post-restart retries (#143 Finding #6):
	// (a) transient runtime error retries and succeeds;
	// (b) transient empty RadioVersion (err==nil) retries with sleep and succeeds;
	// (c) ErrDECTInspectionChanged stops on attempt 1 without wasting retries.
	t.Run("post-restart-transient-error", func(t *testing.T) {
		wRetry := newEngage75World(syntheticEngage75Archive(), 0x35)
		st := dectTestState(wRetry.sitelDECTWorld)
		backend := &postRestartOverrideBackend{
			engage75World: wRetry,
			postRuntimeFn: func(call int, ctx context.Context, device USBDevice, archive *sitelDECTArchive) (sitelDECTIdentity, error) {
				if call < 3 {
					return sitelDECTIdentity{}, context.DeadlineExceeded
				}
				return wRetry.runtime(ctx, device, archive)
			},
		}
		if err := runSitelDECTInstall(context.Background(), backend, wRetry.base.device(), wRetry.archive, &st, func() error {
			copyState := st
			if st.SitelDECT != nil {
				copyDECT := *st.SitelDECT
				copyState.SitelDECT = &copyDECT
			}
			wRetry.saved = &copyState
			return nil
		}, nil); err != nil {
			t.Fatalf("post-restart transient error retry failed: %v", err)
		}
		if backend.postRuntimeCalls != 3 {
			t.Fatalf("postRuntimeCalls = %d, want 3", backend.postRuntimeCalls)
		}
	})

	t.Run("post-restart-slow-radio", func(t *testing.T) {
		wSlow := newEngage75World(syntheticEngage75Archive(), 0x35)
		st := dectTestState(wSlow.sitelDECTWorld)
		backend := &postRestartOverrideBackend{
			engage75World: wSlow,
			postRuntimeFn: func(call int, ctx context.Context, device USBDevice, archive *sitelDECTArchive) (sitelDECTIdentity, error) {
				id, err := wSlow.runtime(ctx, device, archive)
				if err == nil && call < 3 {
					id.RadioVersion = ""
				}
				return id, err
			},
		}
		if err := runSitelDECTInstall(context.Background(), backend, wSlow.base.device(), wSlow.archive, &st, func() error {
			copyState := st
			if st.SitelDECT != nil {
				copyDECT := *st.SitelDECT
				copyState.SitelDECT = &copyDECT
			}
			wSlow.saved = &copyState
			return nil
		}, nil); err != nil {
			t.Fatalf("post-restart slow radio retry failed: %v", err)
		}
		if backend.postRuntimeCalls != 3 || backend.sleeps < 2 {
			t.Fatalf("postRuntimeCalls=%d sleeps=%d, want 3 and >=2", backend.postRuntimeCalls, backend.sleeps)
		}
	})

	t.Run("post-restart-unplug-no-retry", func(t *testing.T) {
		wUnplug := newEngage75World(syntheticEngage75Archive(), 0x35)
		st := dectTestState(wUnplug.sitelDECTWorld)
		backend := &postRestartOverrideBackend{
			engage75World: wUnplug,
			postRuntimeFn: func(_ int, _ context.Context, _ USBDevice, _ *sitelDECTArchive) (sitelDECTIdentity, error) {
				return sitelDECTIdentity{}, ErrDECTInspectionChanged
			},
		}
		err := runSitelDECTInstall(context.Background(), backend, wUnplug.base.device(), wUnplug.archive, &st, func() error {
			copyState := st
			if st.SitelDECT != nil {
				copyDECT := *st.SitelDECT
				copyState.SitelDECT = &copyDECT
			}
			wUnplug.saved = &copyState
			return nil
		}, nil)
		if !errors.Is(err, ErrDECTInspectionChanged) {
			t.Fatalf("unplug error = %v, want ErrDECTInspectionChanged", err)
		}
		if backend.postRuntimeCalls != 1 {
			t.Fatalf("ErrDECTInspectionChanged retried %d times, want 1", backend.postRuntimeCalls)
		}
	})
}
