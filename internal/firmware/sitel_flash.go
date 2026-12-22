package firmware

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"sort"
	"strconv"
)

type sitelRequest interface {
	request(context.Context, byte, []byte) ([]byte, error)
}

func sitelAreaKind(target byte) (byte, error) {
	switch target {
	case 0, 1, 3, 6, 7, 12, 14, 21, 22:
		return 0, nil
	case 29:
		return 4, nil
	case 27, 28:
		return 3, nil
	case 4:
		return 2, nil
	case 5:
		return 1, nil
	default:
		return 0, errors.New("unknown Sitel target")
	}
}

// Probe every area and validate every image before permitting the first erase.
// All geometry comes from the bootloader, never from runtime MCU addresses.
func prepareSitelTransfer(ctx context.Context, peer sitelRequest, images []sitelPlannedImage, wanted string) (sitelDeviceInfo, []sitelPreparedImage, error) {
	body, err := peer.request(ctx, 0, nil)
	if err != nil {
		return sitelDeviceInfo{}, nil, fmt.Errorf("sitel bootloader info (op 0x00): %w", err)
	}
	info, err := decodeSitelInfo(body)
	if err != nil {
		return info, nil, fmt.Errorf("decode sitel bootloader info (op 0x00): %w", err)
	}
	if info.Mode == 1 {
		return info, nil, errors.New("sitel endpoint is still in application mode")
	}
	profile, ok := sitelProfileForPID(uint16(info.ID))
	if !ok || info.ID != uint32(JabraVendorID)<<16|uint32(profile.BootPID) {
		return info, nil, errors.New("unsupported Sitel bootloader image identity")
	}
	if err := profile.validateImages(images, wanted); err != nil {
		return info, nil, err
	}
	prepared, err := prepareSitelTargetsInArea(ctx, peer, images, info, 3, "1", profile.AreaOnlyImage)
	return info, prepared, err
}

// Callers validate their model, image set and mode before sharing the area,
// bounds and metadata checks. Each image has its own manifest version.
func prepareSitelTargets(ctx context.Context, peer sitelRequest, images []sitelPlannedImage, info sitelDeviceInfo, mode byte, address string) ([]sitelPreparedImage, error) {
	return prepareSitelTargetsInArea(ctx, peer, images, info, mode, address, false)
}

// prepareSitelTargetsInArea is prepareSitelTargets for a profile whose package
// carries a full-flash image. With areaOnly, HEX segments wholly outside the
// advertised area are left out; one that crosses the boundary is refused, and
// the identity and version checks read the data that is written.
func prepareSitelTargetsInArea(ctx context.Context, peer sitelRequest, images []sitelPlannedImage, info sitelDeviceInfo, mode byte, address string, areaOnly bool) ([]sitelPreparedImage, error) {
	return prepareSitelTargetsWithMode(ctx, peer, images, info, func(byte) byte { return mode }, address, areaOnly)
}

func prepareSitelTargetsWithMode(ctx context.Context, peer sitelRequest, images []sitelPlannedImage, info sitelDeviceInfo, modeForTarget func(byte) byte, address string, areaOnly bool) ([]sitelPreparedImage, error) {
	var prepared []sitelPreparedImage
	seen := map[byte]bool{}
	owners := map[uint32]byte{}
	for _, image := range images {
		// Manifest target IDs are decimal; 29 is secondary-controller target
		// 0x1d, not a GNP address and not hexadecimal target 0x29.
		n, err := strconv.ParseUint(image.File.SitelHidTargetID, 10, 8)
		if err != nil || seen[byte(n)] || image.File.GNPAddress != address {
			return nil, errors.New("invalid or duplicate Sitel target")
		}
		target := byte(n)
		seen[target] = true
		kind, err := sitelAreaKind(target)
		if err != nil {
			return nil, err
		}
		body, err := peer.request(ctx, 1, []byte{modeForTarget(target), kind})
		if err != nil {
			return nil, fmt.Errorf("sitel target %d (address %s, area %d, op 0x01): %w", target, address, kind, err)
		}
		area, err := decodeSitelArea(body)
		if err != nil {
			return nil, fmt.Errorf("sitel target %d (address %s, decode area %d, op 0x01): %w", target, address, kind, err)
		}
		segments := image.Segments
		if areaOnly {
			if segments, err = sitelSegmentsInArea(segments, area); err != nil {
				return nil, fmt.Errorf("target %d (address %s): %w", target, address, err)
			}
		}
		value, err := prepareSitelImage(target, segments, area, info, image.File.Version)
		if err != nil {
			return nil, fmt.Errorf("target %d (address %s): %w", target, address, err)
		}
		// Areas may nest: the Engage 75 base reports its whole application
		// region as area 0, containing the language, graphics and sound areas.
		// Erases are per sector (transferSitelImage), so the images themselves
		// must not share a sector.
		if err := claimSitelSectors(owners, value, info.SectorSize); err != nil {
			return nil, fmt.Errorf("target %d (address %s): %w", target, address, err)
		}
		prepared = append(prepared, value)
	}
	return prepared, nil
}

// claimSitelSectors records the erase sectors an image writes and refuses a
// sector another target already owns.
func claimSitelSectors(owners map[uint32]byte, image sitelPreparedImage, sectorSize uint32) error {
	if owners == nil {
		return errors.New("missing Sitel sector ownership table")
	}
	if sectorSize == 0 || sectorSize&(sectorSize-1) != 0 {
		return errors.New("invalid Sitel sector size")
	}
	areaStart := uint64(image.Area.Address)
	areaEnd := areaStart + uint64(image.Area.Size)
	if image.Area.Size == 0 || areaEnd > 1<<32 {
		return errors.New("invalid Sitel area range")
	}
	claimed := map[uint32]bool{}
	for _, segment := range image.Segments {
		if len(segment.Data) == 0 {
			continue
		}
		segStart := uint64(segment.Address)
		segEnd := segStart + uint64(len(segment.Data))
		if segEnd > 1<<32 {
			return errors.New("sitel image extends past the 32-bit address space")
		}
		first := segStart / uint64(sectorSize)
		last := (segEnd - 1) / uint64(sectorSize)
		for index := first; index <= last; index++ {
			sectorAddr := index * uint64(sectorSize)
			if sectorAddr < areaStart || sectorAddr+uint64(sectorSize) > areaEnd {
				return errors.New("sitel erase would extend outside the target area")
			}
			sector := uint32(sectorAddr)
			if claimed[sector] {
				continue
			}
			if owner, ok := owners[sector]; ok {
				return fmt.Errorf("shares flash sector 0x%x with target %d", sector, owner)
			}
			claimed[sector] = true
		}
	}
	for sector := range claimed {
		owners[sector] = image.Target
	}
	return nil
}

// sitelSegmentsInArea keeps the segments inside the area, leaves out those
// wholly outside it and refuses one that crosses its boundary.
func sitelSegmentsInArea(segments []hexImageSegment, area sitelArea) ([]hexImageSegment, error) {
	if area.Size == 0 || uint64(area.Address)+uint64(area.Size) > 1<<32 {
		return nil, errors.New("invalid Sitel area range")
	}
	start, end := uint64(area.Address), uint64(area.Address)+uint64(area.Size)
	var kept []hexImageSegment
	for _, segment := range segments {
		if len(segment.Data) == 0 {
			continue
		}
		low, high := uint64(segment.Address), uint64(segment.Address)+uint64(len(segment.Data))
		if high > 1<<32 {
			return nil, errors.New("invalid Sitel segment range")
		}
		switch {
		case low >= start && high <= end:
			kept = append(kept, segment)
		case high <= start || low >= end:
		default:
			return nil, errors.New("image segment crosses the advertised Sitel area boundary")
		}
	}
	if len(kept) == 0 {
		return nil, errors.New("image has no data inside the advertised Sitel area")
	}
	return kept, nil
}

func sitelCRCMatches(ctx context.Context, peer sitelRequest, segment hexImageSegment) (bool, error) {
	if len(segment.Data) == 0 || uint64(segment.Address)+uint64(len(segment.Data)) > 1<<32 {
		return false, errors.New("invalid Sitel CRC range")
	}
	legacy, corrected := true, true
	check := func(start, end int) (bool, error) {
		payload := make([]byte, 8)
		binary.LittleEndian.PutUint32(payload, segment.Address+uint32(start))
		binary.LittleEndian.PutUint32(payload[4:], uint32(end-start))
		body, err := peer.request(ctx, 4, payload)
		if err != nil {
			return false, fmt.Errorf("sitel CRC check at 0x%x+%d (op 0x04): %w", segment.Address+uint32(start), end-start, err)
		}
		if len(body) != 2 {
			return false, fmt.Errorf("invalid Sitel CRC reply at 0x%x+%d (op 0x04)", segment.Address+uint32(start), end-start)
		}
		got := binary.LittleEndian.Uint16(body)
		legacy = legacy && got == sitelCRC(segment.Data[start:end], true)
		corrected = corrected && got == sitelCRC(segment.Data[start:end], false)
		return legacy || corrected, nil
	}
	if match, err := check(0, len(segment.Data)); err != nil || !match {
		return match, err
	}
	// A real image sector has the same CRC16 as erased flash. One checksum
	// can therefore skip a block that was never written. Check four disjoint
	// subranges too, requiring one consistent CRC variant for every reply.
	// These remain device CRC checks, not a claim of cryptographic readback.
	for part := 0; part < 4; part++ {
		start, end := part*len(segment.Data)/4, (part+1)*len(segment.Data)/4
		if start == end || end-start == len(segment.Data) {
			continue
		}
		if match, err := check(start, end); err != nil || !match {
			return match, err
		}
	}
	return true, nil
}

func sitelStatus(body []byte, err error) error {
	if err != nil {
		return err
	}
	if len(body) != 1 || body[0] != 0 {
		return fmt.Errorf("sitel flash request failed: status %x", body)
	}
	return nil
}

func sitelSectorPieces(image sitelPreparedImage, sectorSize uint32) (map[uint32][]hexImageSegment, []uint32, error) {
	if sectorSize == 0 || sectorSize&(sectorSize-1) != 0 {
		return nil, nil, errors.New("invalid Sitel sector size")
	}
	sectors := map[uint32][]hexImageSegment{}
	for _, segment := range image.Segments {
		for offset := 0; offset < len(segment.Data); {
			address := uint64(segment.Address) + uint64(offset)
			sector := address / uint64(sectorSize) * uint64(sectorSize)
			if sector < uint64(image.Area.Address) || sector+uint64(sectorSize) > uint64(image.Area.Address)+uint64(image.Area.Size) {
				return nil, nil, errors.New("sitel erase would extend outside the target area")
			}
			count := min(len(segment.Data)-offset, int(sector+uint64(sectorSize)-address))
			piece := hexImageSegment{Address: uint32(address), Data: segment.Data[offset : offset+count]}
			prior := sectors[uint32(sector)]
			if len(prior) > 0 && uint64(prior[len(prior)-1].Address)+uint64(len(prior[len(prior)-1].Data)) == address {
				prior[len(prior)-1].Data = append(prior[len(prior)-1].Data, piece.Data...)
			} else {
				piece.Data = append([]byte(nil), piece.Data...)
				prior = append(prior, piece)
			}
			sectors[uint32(sector)] = prior
			offset += count
		}
	}
	var addresses []uint32
	for address := range sectors {
		addresses = append(addresses, address)
	}
	sort.Slice(addresses, func(i, j int) bool { return addresses[i] < addresses[j] })
	return sectors, addresses, nil
}

// Re-running after interruption reads CRCs again, skips complete sectors and
// restores all supplied bytes of a changed sector after erasing it once.
func transferSitelImage(ctx context.Context, peer sitelRequest, image sitelPreparedImage, info sitelDeviceInfo, progress func(int, int)) error {
	if info.WriteSize == 0 || info.WriteSize > 1014 {
		return errors.New("invalid Sitel write size")
	}
	sectors, addresses, err := sitelSectorPieces(image, info.SectorSize)
	if err != nil {
		return err
	}
	for index, address := range addresses {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("transfer target %d before sector 0x%x: %w", image.Target, address, err)
		}
		pieces := sectors[address]
		changed := false
		for _, piece := range pieces {
			match, err := sitelCRCMatches(ctx, peer, piece)
			if err != nil {
				return fmt.Errorf("transfer target %d pre-erase CRC (sector 0x%x): %w", image.Target, address, err)
			}
			changed = changed || !match
		}
		if changed {
			payload := make([]byte, 4)
			binary.LittleEndian.PutUint32(payload, address)
			if err := sitelStatus(peer.request(ctx, 2, payload)); err != nil {
				return fmt.Errorf("transfer target %d erase sector %x (op 0x02): %w", image.Target, address, err)
			}
			for _, piece := range pieces {
				for offset := 0; offset < len(piece.Data); {
					count := min(int(info.WriteSize), len(piece.Data)-offset)
					payload := make([]byte, 4+count)
					binary.LittleEndian.PutUint32(payload, piece.Address+uint32(offset))
					copy(payload[4:], piece.Data[offset:offset+count])
					if err := sitelStatus(peer.request(ctx, 3, payload)); err != nil {
						return fmt.Errorf("transfer target %d write %x (op 0x03): %w", image.Target, piece.Address+uint32(offset), err)
					}
					offset += count
				}
				match, err := sitelCRCMatches(ctx, peer, piece)
				if err != nil {
					return fmt.Errorf("transfer target %d post-write CRC (0x%x): %w", image.Target, piece.Address, err)
				}
				if !match {
					return firmwareHistoryError("verify-failed", fmt.Errorf("sitel verification failed for target %d at %x", image.Target, piece.Address))
				}
			}
		}
		if progress != nil {
			progress(index+1, len(addresses))
		}
	}
	return nil
}

func verifySitelImage(ctx context.Context, peer sitelRequest, image sitelPreparedImage, sectorSize uint32) error {
	sectors, addresses, err := sitelSectorPieces(image, sectorSize)
	if err != nil {
		return err
	}
	for _, address := range addresses {
		for _, piece := range sectors[address] {
			match, err := sitelCRCMatches(ctx, peer, piece)
			if err != nil {
				return fmt.Errorf("final verify target %d CRC (0x%x): %w", image.Target, piece.Address, err)
			}
			if !match {
				return firmwareHistoryError("verify-failed", fmt.Errorf("final Sitel image verification failed for target %d at %x", image.Target, piece.Address))
			}
		}
	}
	return nil
}
