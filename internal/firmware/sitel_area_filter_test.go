package firmware

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"testing"
)

type recordingSitelPeer struct {
	info        sitelDeviceInfo
	areas       map[byte]sitelArea
	memory      map[uint32]byte
	erasedAddrs []uint32
	writeRanges [][2]uint32
	crcRanges   [][2]uint32
}

func (p *recordingSitelPeer) request(_ context.Context, op byte, payload []byte) ([]byte, error) {
	switch op {
	case 0:
		body := make([]byte, 19)
		binary.LittleEndian.PutUint32(body[0:], p.info.ID)
		binary.LittleEndian.PutUint32(body[4:], p.info.ImageInfoOffset)
		binary.LittleEndian.PutUint32(body[8:], p.info.SectorSize)
		binary.LittleEndian.PutUint32(body[12:], p.info.WriteSize)
		body[16] = p.info.Mode
		body[17] = 1
		return body, nil
	case 1:
		if len(payload) != 2 {
			return nil, errors.New("bad area query")
		}
		area, ok := p.areas[payload[1]]
		if !ok {
			return nil, fmt.Errorf("unexpected area kind %d", payload[1])
		}
		body := make([]byte, 17+5)
		binary.LittleEndian.PutUint32(body[0:], area.Address)
		binary.LittleEndian.PutUint32(body[4:], area.Size)
		body[16] = 5
		copy(body[17:], "1.6.0")
		return body, nil
	case 2:
		if len(payload) != 4 {
			return nil, errors.New("bad erase payload")
		}
		addr := binary.LittleEndian.Uint32(payload)
		if addr%p.info.SectorSize != 0 {
			return nil, fmt.Errorf("unaligned erase at 0x%x", addr)
		}
		p.erasedAddrs = append(p.erasedAddrs, addr)
		for i := uint32(0); i < p.info.SectorSize; i++ {
			if _, ok := p.memory[addr+i]; !ok {
				return nil, fmt.Errorf("erase outside fixture flash at 0x%x", addr+i)
			}
			p.memory[addr+i] = 0xff
		}
		return []byte{0}, nil
	case 3:
		if len(payload) <= 4 {
			return nil, errors.New("bad write payload")
		}
		addr := binary.LittleEndian.Uint32(payload)
		data := payload[4:]
		p.writeRanges = append(p.writeRanges, [2]uint32{addr, uint32(len(data))})
		for i, b := range data {
			if _, ok := p.memory[addr+uint32(i)]; !ok {
				return nil, fmt.Errorf("write outside fixture flash at 0x%x", addr+uint32(i))
			}
			p.memory[addr+uint32(i)] = b
		}
		return []byte{0}, nil
	case 4:
		if len(payload) != 8 {
			return nil, errors.New("bad CRC payload")
		}
		addr := binary.LittleEndian.Uint32(payload)
		count := binary.LittleEndian.Uint32(payload[4:])
		p.crcRanges = append(p.crcRanges, [2]uint32{addr, count})
		data := make([]byte, count)
		for i := uint32(0); i < count; i++ {
			b, ok := p.memory[addr+i]
			if !ok {
				return nil, fmt.Errorf("CRC outside fixture flash at 0x%x", addr+i)
			}
			data[i] = b
		}
		reply := make([]byte, 2)
		binary.LittleEndian.PutUint16(reply, independentSitelCRC(data))
		return reply, nil
	default:
		return nil, fmt.Errorf("unexpected op 0x%02x", op)
	}
}

func makeSitelAppImageBytes(base, headerOffset, deviceID uint32, version string, size int, seed byte) []byte {
	data := make([]byte, size)
	for i := range data {
		data[i] = byte(i*13) ^ seed
	}
	for i, off := range []uint32{0x40, 0x50, 0x60, 0x80} {
		binary.LittleEndian.PutUint32(data[headerOffset+uint32(i)*4:], base+off)
	}
	binary.LittleEndian.PutUint32(data[0x40:], deviceID)
	copy(data[0x80:], append([]byte(version), 0))
	return data
}

func TestSitelAreaOnlyImageScopedStrictlyToDeskstand(t *testing.T) {
	var areaOnlyNames []string
	for _, profile := range sitelProfiles {
		if profile.AreaOnlyImage {
			areaOnlyNames = append(areaOnlyNames, profile.Name)
			if profile.BootPID != 0xc0de {
				t.Fatalf("unexpected AreaOnlyImage boot PID 0x%04x for %s", profile.BootPID, profile.Name)
			}
		}
	}
	if len(areaOnlyNames) != 1 || areaOnlyNames[0] != "Jabra Evolve2 Deskstand" {
		t.Fatalf("AreaOnlyImage profiles = %v, want only [Jabra Evolve2 Deskstand]", areaOnlyNames)
	}
}

func TestSitelDeskstandAreaOnlyFiltersTransferEraseAndCRC(t *testing.T) {
	const (
		deskstandBootID = uint32(JabraVendorID)<<16 | 0xc0de
		areaStart       = uint32(0x08007000)
		areaSize        = uint32(0x0000c700)
		areaEnd         = areaStart + areaSize // 0x08013700
		sectorSize      = uint32(256)
		headerOffset    = uint32(0x100)
	)

	bootSeg1 := hexImageSegment{
		Address: 0x08000000,
		Data:    makeSitelAppImageBytes(0x08000000, headerOffset, 0xdeadbeef, "0.0.1", 512, 0x11),
	}
	// Exact touch at areaStart from below: [0x08006f00, 0x08007000).
	bootTouchSeg := hexImageSegment{
		Address: areaStart - 256,
		Data:    bytes.Repeat([]byte{0x22}, 256),
	}
	// In-area application segments: [0x08007000, 0x08007300) split across two segments.
	appFull := makeSitelAppImageBytes(areaStart, headerOffset, deskstandBootID, "1.10.0", 768, 0x33)
	appSeg1 := hexImageSegment{Address: areaStart, Data: append([]byte(nil), appFull[:512]...)}
	appSeg2 := hexImageSegment{Address: areaStart + 512, Data: append([]byte(nil), appFull[512:]...)}
	// Trailing segments at/after areaEnd: exact touch at areaEnd plus end-of-flash words.
	trailTouchSeg := hexImageSegment{Address: areaEnd, Data: []byte{0x44, 0x45, 0x46, 0x47}}
	trailWord1 := hexImageSegment{Address: 0x0801ff80, Data: []byte{0xaa, 0xbb, 0xcc, 0xdd}}
	trailWord2 := hexImageSegment{Address: 0x0801fffc, Data: []byte{0x01, 0x02, 0x03, 0x04}}

	// Populate only the advertised area in fixture flash; any erase, write, or
	// CRC outside [areaStart, areaEnd) immediately fails the peer request.
	memory := make(map[uint32]byte, areaSize)
	for offset := uint32(0); offset < areaSize; offset++ {
		memory[areaStart+offset] = 0xee
	}
	peer := &recordingSitelPeer{
		info: sitelDeviceInfo{
			ID:              deskstandBootID,
			ImageInfoOffset: headerOffset,
			SectorSize:      sectorSize,
			WriteSize:       128,
			Mode:            0,
		},
		areas:  map[byte]sitelArea{0: {Address: areaStart, Size: areaSize}},
		memory: memory,
	}

	images := []sitelPlannedImage{{
		File: GnVFile{
			Name:             "deskstand.hex",
			Version:          "1.10.0",
			SitelHidTargetID: "03",
			GNPAddress:       "1",
			UpdateOrder:      0,
		},
		Segments: []hexImageSegment{
			bootSeg1,
			bootTouchSeg,
			appSeg1,
			appSeg2,
			trailTouchSeg,
			trailWord1,
			trailWord2,
		},
	}}

	info, prepared, err := prepareSitelTransfer(context.Background(), peer, images, "1.10.0")
	if err != nil {
		t.Fatalf("prepareSitelTransfer failed for deskstand full-flash image: %v", err)
	}
	if len(prepared) != 1 {
		t.Fatalf("prepared count = %d, want 1", len(prepared))
	}
	if len(prepared[0].Segments) != 2 {
		t.Fatalf("kept segment count = %d, want 2 (%+v)", len(prepared[0].Segments), prepared[0].Segments)
	}
	if prepared[0].Segments[0].Address != appSeg1.Address || prepared[0].Segments[1].Address != appSeg2.Address {
		t.Fatalf("kept segment addresses = [0x%x, 0x%x], want [0x%x, 0x%x]",
			prepared[0].Segments[0].Address, prepared[0].Segments[1].Address, appSeg1.Address, appSeg2.Address)
	}

	if err := transferSitelImage(context.Background(), peer, prepared[0], info, nil); err != nil {
		t.Fatalf("transferSitelImage failed: %v", err)
	}
	if err := verifySitelImage(context.Background(), peer, prepared[0], info.SectorSize); err != nil {
		t.Fatalf("verifySitelImage failed: %v", err)
	}

	wantErases := []uint32{areaStart, areaStart + 256, areaStart + 512}
	if len(peer.erasedAddrs) != len(wantErases) {
		t.Fatalf("erased sectors = %x, want %x", peer.erasedAddrs, wantErases)
	}
	for i, want := range wantErases {
		if peer.erasedAddrs[i] != want {
			t.Fatalf("erase[%d] = 0x%x, want 0x%x", i, peer.erasedAddrs[i], want)
		}
	}

	keptEnd := areaStart + uint32(len(appFull))
	if len(peer.writeRanges) == 0 || len(peer.crcRanges) == 0 {
		t.Fatalf("expected non-empty write (%d) and CRC (%d) operations", len(peer.writeRanges), len(peer.crcRanges))
	}
	for _, r := range peer.writeRanges {
		if r[0] < areaStart || uint64(r[0])+uint64(r[1]) > uint64(keptEnd) {
			t.Fatalf("write [0x%x, 0x%x) escaped kept application range [0x%x, 0x%x)", r[0], r[0]+r[1], areaStart, keptEnd)
		}
	}
	for _, r := range peer.crcRanges {
		if r[0] < areaStart || uint64(r[0])+uint64(r[1]) > uint64(keptEnd) {
			t.Fatalf("CRC [0x%x, 0x%x) escaped kept application range [0x%x, 0x%x)", r[0], r[0]+r[1], areaStart, keptEnd)
		}
	}
	for i, want := range appFull {
		if got := peer.memory[areaStart+uint32(i)]; got != want {
			t.Fatalf("flash[0x%x] = 0x%02x, want 0x%02x", areaStart+uint32(i), got, want)
		}
	}
	// Unused tail inside the advertised area must also remain untouched.
	for addr := keptEnd; addr < areaEnd; addr++ {
		if got := peer.memory[addr]; got != 0xee {
			t.Fatalf("untouched tail flash[0x%x] = 0x%02x, want 0xee", addr, got)
		}
	}
}

func TestSitelDeskstandIdentityAndVersionReadOnlyKeptSegments(t *testing.T) {
	const (
		deskstandBootID = uint32(JabraVendorID)<<16 | 0xc0de
		areaStart       = uint32(0x08007000)
		areaSize        = uint32(0x0000c700)
		sectorSize      = uint32(256)
		headerOffset    = uint32(0x100)
	)
	peer := &recordingSitelPeer{
		info: sitelDeviceInfo{
			ID:              deskstandBootID,
			ImageInfoOffset: headerOffset,
			SectorSize:      sectorSize,
			WriteSize:       128,
		},
		areas:  map[byte]sitelArea{0: {Address: areaStart, Size: areaSize}},
		memory: map[uint32]byte{},
	}
	// Out-of-area bootloader has the expected ID & version, while the kept
	// in-area segment has a mismatched version — prepare must still refuse it.
	bootValid := hexImageSegment{
		Address: 0x08000000,
		Data:    makeSitelAppImageBytes(0x08000000, headerOffset, deskstandBootID, "1.10.0", 512, 0x10),
	}
	appWrongVersion := hexImageSegment{
		Address: areaStart,
		Data:    makeSitelAppImageBytes(areaStart, headerOffset, deskstandBootID, "1.9.9", 512, 0x20),
	}
	images := []sitelPlannedImage{{
		File:     GnVFile{Name: "deskstand.hex", Version: "1.10.0", SitelHidTargetID: "03", GNPAddress: "1"},
		Segments: []hexImageSegment{bootValid, appWrongVersion},
	}}
	if _, _, err := prepareSitelTransfer(context.Background(), peer, images, "1.10.0"); err == nil || !strings.Contains(err.Error(), "does not match release") {
		t.Fatalf("expected version mismatch on kept segment, got %v", err)
	}

	// Same check for wrong device ID in kept segment.
	appWrongID := hexImageSegment{
		Address: areaStart,
		Data:    makeSitelAppImageBytes(areaStart, headerOffset, deskstandBootID+1, "1.10.0", 512, 0x30),
	}
	images[0].Segments = []hexImageSegment{bootValid, appWrongID}
	if _, _, err := prepareSitelTransfer(context.Background(), peer, images, "1.10.0"); err == nil || !strings.Contains(err.Error(), "device ID mismatch") {
		t.Fatalf("expected device ID mismatch on kept segment, got %v", err)
	}
}

func TestSitelDeskstandRefusesBoundaryCrossingAndEmptyFilteredImages(t *testing.T) {
	const (
		deskstandBootID = uint32(JabraVendorID)<<16 | 0xc0de
		areaStart       = uint32(0x08007000)
		areaSize        = uint32(0x0000c700)
		areaEnd         = areaStart + areaSize
		sectorSize      = uint32(256)
		headerOffset    = uint32(0x100)
	)
	validApp := hexImageSegment{
		Address: areaStart,
		Data:    makeSitelAppImageBytes(areaStart, headerOffset, deskstandBootID, "1.10.0", 512, 0x42),
	}

	cases := []struct {
		name     string
		segments []hexImageSegment
		wantErr  string
	}{
		{
			name: "straddles area start",
			segments: []hexImageSegment{
				{Address: areaStart - 16, Data: make([]byte, 32)},
				{Address: areaStart + 16, Data: validApp.Data[16:]},
			},
			wantErr: "crosses the advertised Sitel area boundary",
		},
		{
			name: "straddles area start by one byte",
			segments: []hexImageSegment{
				{Address: areaStart - 1, Data: []byte{0x01, 0x02}},
				{Address: areaStart + 1, Data: validApp.Data[1:]},
			},
			wantErr: "crosses the advertised Sitel area boundary",
		},
		{
			name: "straddles area end",
			segments: []hexImageSegment{
				validApp,
				{Address: areaEnd - 16, Data: make([]byte, 32)},
			},
			wantErr: "crosses the advertised Sitel area boundary",
		},
		{
			name: "straddles area end by one byte",
			segments: []hexImageSegment{
				validApp,
				{Address: areaEnd - 1, Data: []byte{0x01, 0x02}},
			},
			wantErr: "crosses the advertised Sitel area boundary",
		},
		{
			name: "encloses entire area",
			segments: []hexImageSegment{
				{Address: areaStart - 16, Data: make([]byte, int(areaSize)+32)},
			},
			wantErr: "crosses the advertised Sitel area boundary",
		},
		{
			name: "all segments wholly before area",
			segments: []hexImageSegment{
				{Address: 0x08000000, Data: make([]byte, 256)},
				{Address: areaStart - 16, Data: make([]byte, 16)},
			},
			wantErr: "no data inside the advertised Sitel area",
		},
		{
			name: "all segments wholly at or after area end",
			segments: []hexImageSegment{
				{Address: areaEnd, Data: make([]byte, 16)},
				{Address: 0x0801ff80, Data: make([]byte, 4)},
			},
			wantErr: "no data inside the advertised Sitel area",
		},
		{
			name: "both before and after area with nothing inside",
			segments: []hexImageSegment{
				{Address: 0x08000000, Data: make([]byte, 256)},
				{Address: 0x0801fffc, Data: make([]byte, 4)},
			},
			wantErr: "no data inside the advertised Sitel area",
		},
		{
			name: "only zero-length segments inside area",
			segments: []hexImageSegment{
				{Address: 0x08000000, Data: make([]byte, 256)},
				{Address: areaStart, Data: nil},
				{Address: areaEnd, Data: []byte{}},
			},
			wantErr: "no data inside the advertised Sitel area",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			peer := &recordingSitelPeer{
				info: sitelDeviceInfo{
					ID:              deskstandBootID,
					ImageInfoOffset: headerOffset,
					SectorSize:      sectorSize,
					WriteSize:       128,
				},
				areas:  map[byte]sitelArea{0: {Address: areaStart, Size: areaSize}},
				memory: map[uint32]byte{},
			}
			images := []sitelPlannedImage{{
				File:     GnVFile{Name: "deskstand.hex", Version: "1.10.0", SitelHidTargetID: "03", GNPAddress: "1"},
				Segments: tc.segments,
			}}
			if _, _, err := prepareSitelTransfer(context.Background(), peer, images, "1.10.0"); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("prepareSitelTransfer error = %v, want substring %q", err, tc.wantErr)
			}
			if len(peer.erasedAddrs) != 0 || len(peer.writeRanges) != 0 {
				t.Fatalf("unexpected flash mutations on refused image: erases=%d writes=%d", len(peer.erasedAddrs), len(peer.writeRanges))
			}
		})
	}
}

func TestSitelSegmentsInAreaArithmeticAndEdgeCases(t *testing.T) {
	t.Run("zero-size area refused even with empty segment at address", func(t *testing.T) {
		_, err := sitelSegmentsInArea([]hexImageSegment{{Address: 0x08007000}}, sitelArea{Address: 0x08007000, Size: 0})
		if err == nil || !strings.Contains(err.Error(), "invalid Sitel area range") {
			t.Fatalf("zero-size area error = %v, want invalid Sitel area range", err)
		}
	})

	t.Run("area overflowing uint32 refused", func(t *testing.T) {
		_, err := sitelSegmentsInArea([]hexImageSegment{{Address: 0xfffff000, Data: []byte{1}}}, sitelArea{Address: 0xfffff000, Size: 0x2000})
		if err == nil || !strings.Contains(err.Error(), "invalid Sitel area range") {
			t.Fatalf("overflowing area error = %v, want invalid Sitel area range", err)
		}
	})

	t.Run("segment overflowing uint32 refused even outside area", func(t *testing.T) {
		_, err := sitelSegmentsInArea([]hexImageSegment{
			{Address: 0x08007000, Data: []byte{1, 2, 3, 4}},
			{Address: 0xfffffff0, Data: make([]byte, 32)},
		}, sitelArea{Address: 0x08007000, Size: 0x1000})
		if err == nil || !strings.Contains(err.Error(), "invalid Sitel segment range") {
			t.Fatalf("overflowing segment error = %v, want invalid Sitel segment range", err)
		}
	})

	t.Run("zero-length segments skipped without producing empty kept entries", func(t *testing.T) {
		kept, err := sitelSegmentsInArea([]hexImageSegment{
			{Address: 0x08007000, Data: nil},
			{Address: 0x08007100, Data: []byte{0xde, 0xad}},
			{Address: 0x08008000, Data: []byte{}},
		}, sitelArea{Address: 0x08007000, Size: 0x1000})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(kept) != 1 || kept[0].Address != 0x08007100 || !bytes.Equal(kept[0].Data, []byte{0xde, 0xad}) {
			t.Fatalf("kept = %+v, want only 0x08007100", kept)
		}
	})

	t.Run("top of uint32 address space without overflow", func(t *testing.T) {
		topArea := sitelArea{Address: 0xffff0000, Size: 0x10000} // end == 1<<32
		kept, err := sitelSegmentsInArea([]hexImageSegment{
			{Address: 0x00000000, Data: []byte{1, 2}},
			{Address: 0xfffeff00, Data: make([]byte, 0x100)}, // high == start
			{Address: 0xffff0000, Data: make([]byte, 0x10000)},
		}, topArea)
		if err != nil {
			t.Fatalf("top-of-space filter failed: %v", err)
		}
		if len(kept) != 1 || kept[0].Address != 0xffff0000 || len(kept[0].Data) != 0x10000 {
			t.Fatalf("unexpected kept segments at top of uint32 space: %+v", kept)
		}

		// Crossing lower boundary of top-of-space area must still fail.
		if _, err := sitelSegmentsInArea([]hexImageSegment{
			{Address: 0xfffefff0, Data: make([]byte, 32)},
		}, topArea); err == nil || !strings.Contains(err.Error(), "crosses the advertised Sitel area boundary") {
			t.Fatalf("expected boundary error near top of uint32 space, got %v", err)
		}
	})

	t.Run("empty input slice refused", func(t *testing.T) {
		if _, err := sitelSegmentsInArea(nil, sitelArea{Address: 0x08007000, Size: 0x1000}); err == nil || !strings.Contains(err.Error(), "no data inside the advertised Sitel area") {
			t.Fatalf("empty segments error = %v, want no data inside area", err)
		}
	})
}

func TestSitelNonAreaOnlyProfilesStillRefuseWhollyOutsideSegments(t *testing.T) {
	const (
		link950BootID = uint32(JabraVendorID)<<16 | 0x4041
		areaStart     = uint32(0x08007000)
		areaSize      = uint32(0x00004000)
		areaEnd       = areaStart + areaSize
		sectorSize    = uint32(256)
		headerOffset  = uint32(0x100)
	)
	validApp := hexImageSegment{
		Address: areaStart,
		Data:    makeSitelAppImageBytes(areaStart, headerOffset, link950BootID, "1.10.0", 512, 0x77),
	}

	cases := []struct {
		name  string
		extra hexImageSegment
	}{
		{
			name:  "wholly before area start",
			extra: hexImageSegment{Address: 0x08000000, Data: make([]byte, 256)},
		},
		{
			name:  "wholly at or after area end",
			extra: hexImageSegment{Address: areaEnd, Data: []byte{1, 2, 3, 4}},
		},
	}

	for _, tc := range cases {
		t.Run("prepareSitelTransfer/"+tc.name, func(t *testing.T) {
			peer := &recordingSitelPeer{
				info: sitelDeviceInfo{
					ID:              link950BootID,
					ImageInfoOffset: headerOffset,
					SectorSize:      sectorSize,
					WriteSize:       128,
				},
				areas:  map[byte]sitelArea{0: {Address: areaStart, Size: areaSize}},
				memory: map[uint32]byte{},
			}
			segs := []hexImageSegment{validApp, tc.extra}
			if tc.extra.Address < validApp.Address {
				segs = []hexImageSegment{tc.extra, validApp}
			}
			images := []sitelPlannedImage{{
				File:     GnVFile{Name: "link950.hex", Version: "1.10.0", SitelHidTargetID: "03", GNPAddress: "1"},
				Segments: segs,
			}}
			if _, _, err := prepareSitelTransfer(context.Background(), peer, images, "1.10.0"); err == nil || !strings.Contains(err.Error(), "image extends outside the advertised Sitel area") {
				t.Fatalf("non-AreaOnlyImage profile accepted outside segment: err=%v", err)
			}
		})

		t.Run("prepareSitelTargets/"+tc.name, func(t *testing.T) {
			peer := &recordingSitelPeer{
				info: sitelDeviceInfo{
					ID:              link950BootID,
					ImageInfoOffset: headerOffset,
					SectorSize:      sectorSize,
					WriteSize:       128,
				},
				areas:  map[byte]sitelArea{0: {Address: areaStart, Size: areaSize}},
				memory: map[uint32]byte{},
			}
			segs := []hexImageSegment{validApp, tc.extra}
			if tc.extra.Address < validApp.Address {
				segs = []hexImageSegment{tc.extra, validApp}
			}
			images := []sitelPlannedImage{{
				File:     GnVFile{Name: "dect.hex", Version: "1.10.0", SitelHidTargetID: "03", GNPAddress: "10"},
				Segments: segs,
			}}
			if _, err := prepareSitelTargets(context.Background(), peer, images, peer.info, 3, "10"); err == nil || !strings.Contains(err.Error(), "image extends outside the advertised Sitel area") {
				t.Fatalf("prepareSitelTargets accepted outside segment: err=%v", err)
			}
		})
	}
}
