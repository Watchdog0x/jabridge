package firmware

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Bind every SPI operation to the same open base connection as the HEX peers.
// This wrapper also applies the firmware-write authorization to raw SPI writes.
type boundSitelSPI struct {
	words    sitelSPIWords
	validate func() error
}

func (s boundSitelSPI) read(ctx context.Context, address uint16, count int, verified bool) ([]uint16, error) {
	if s.validate != nil {
		if err := s.validate(); err != nil {
			return nil, err
		}
	}
	return s.words.read(ctx, address, count, verified)
}

func (s boundSitelSPI) write(ctx context.Context, address uint16, words []uint16, verified bool) error {
	if err := requireHardwareWrites(); err != nil {
		return err
	}
	if s.validate != nil {
		if err := s.validate(); err != nil {
			return err
		}
	}
	return s.words.write(ctx, address, words, verified)
}

func transferDECTPrepared(ctx context.Context, image sitelDECTPrepared, progress func(byte, int, int)) error {
	if err := transferSitelImage(ctx, image.Peer, image.Image, image.Info, func(done, total int) {
		if progress != nil {
			progress(image.Image.Target, done, total)
		}
	}); err != nil {
		return fmt.Errorf("transfer target %d (%s): %w", image.Image.Target, dectComponentLabel(image.Image.Target), err)
	}
	return nil
}

func transferEngage75Components(ctx context.Context, backend sitelDECTBackend, connection *sitelDECTConnection, archive *sitelDECTArchive, prepared []sitelDECTPrepared, state *firmwareRecoveryState, save func() error, progress func(byte, int, int)) error {
	return transferEngage75ComponentsWithCheck(ctx, backend, connection, archive, prepared, state, save, nil, progress)
}

func transferEngage75ComponentsWithCheck(ctx context.Context, backend sitelDECTBackend, connection *sitelDECTConnection, archive *sitelDECTArchive, prepared []sitelDECTPrepared, state *firmwareRecoveryState, save func() error, stageCheck func(context.Context) error, progress func(byte, int, int)) error {
	radioRevision, settingsVerified, err := engage75RadioFields(state)
	if err != nil {
		return err
	}
	if stageCheck != nil {
		if err := stageCheck(ctx); err != nil {
			return err
		}
	}
	spi, err := newSitelSPI(connection.Root, 23, 0)
	if err != nil {
		return fmt.Errorf("open Engage 75 radio SPI (target 23): %w", err)
	}
	slow := boundSitelSPI{words: spi, validate: connection.Validate}
	fast := boundSitelSPI{words: spi.fastAccess(), validate: connection.Validate}
	// Identify the real processor before the first component erase. Recovery
	// does not depend on the old radio application or its mailbox surviving.
	chip, revision, err := identifySitelInternalChip(ctx, slow)
	if err != nil {
		return fmt.Errorf("identify Engage 75 radio chip (target 23): %w", err)
	}
	if *radioRevision != 0 && *radioRevision != revision {
		return firmwareHistoryError("identity-changed", errors.New("engage 75 radio changed during recovery"))
	}
	*radioRevision = revision
	*settingsVerified = false
	if err := save(); err != nil {
		return fmt.Errorf("save Engage 75 radio revision checkpoint (target 23): %w", err)
	}
	byTarget := make(map[byte]sitelDECTPrepared, len(prepared))
	for _, image := range prepared {
		byTarget[image.Image.Target] = image
	}
	for _, target := range engage75TargetOrder {
		if stageCheck != nil {
			if err := stageCheck(ctx); err != nil {
				return err
			}
		}
		stageProgress := func(done, total int) {
			if progress != nil {
				progress(target, done, total)
			}
		}
		switch target {
		case 23:
			flash, err := prepareSitelInternalFlash(ctx, slow, fast, backend.sleep)
			if err != nil {
				return fmt.Errorf("prepare Engage 75 radio flash (target 23, chip %s): %w", chip, err)
			}
			if flash.chip != chip || flash.revision != revision {
				return firmwareHistoryError("identity-changed", errors.New("engage 75 radio identity changed before flashing"))
			}
			if err := flash.transfer(ctx, archive.Engage75.Radio[chip], func(uint16) error { return save() }, stageProgress); err != nil {
				return fmt.Errorf("transfer Engage 75 radio flash (target 23, chip %s): %w", chip, err)
			}
			if err := flash.bootApplication(ctx); err != nil {
				return fmt.Errorf("boot Engage 75 radio application (target 23, chip %s): %w", chip, err)
			}
		case 24:
			mailbox, err := discoverSitelBCCMD(ctx, slow, 24)
			if err != nil {
				return fmt.Errorf("discover Engage 75 radio settings mailbox (target 24, chip %s): %w", chip, err)
			}
			if mailbox.chip != chip || mailbox.revision != revision {
				return firmwareHistoryError("identity-changed", errors.New("engage 75 settings mailbox belongs to a different chip"))
			}
			// Jabra's updater restarts the radio once more after finding the
			// settings mailbox and waits 2 s before the first settings write;
			// confirm the symbol table is ready again before writing settings.
			xap, err := newSitelXAP(mailbox, nil)
			if err != nil {
				return fmt.Errorf("open Engage 75 radio processor before settings (target 24, chip %s): %w", chip, err)
			}
			if err := xap.reset(ctx); err != nil {
				return fmt.Errorf("restart Engage 75 radio before settings (target 24, chip %s): %w", chip, err)
			}
			if err := xap.resume(ctx); err != nil {
				return fmt.Errorf("resume Engage 75 radio before settings (target 24, chip %s): %w", chip, err)
			}
			if err := backend.sleep(ctx, 2*time.Second); err != nil {
				return fmt.Errorf("wait for Engage 75 radio before settings (target 24, chip %s): %w", chip, err)
			}
			reopened, err := discoverSitelBCCMD(ctx, slow, 24)
			if err != nil {
				return fmt.Errorf("reopen Engage 75 radio settings mailbox (target 24, chip %s): %w", chip, err)
			}
			if reopened.chip != chip || reopened.revision != revision || reopened.icb != mailbox.icb || reopened.kick != mailbox.kick {
				return firmwareHistoryError("identity-changed", errors.New("engage 75 settings mailbox changed after radio restart"))
			}
			reopened.sleep = backend.sleep
			if err := applySitelPSR(ctx, reopened, chip, archive.Engage75.Settings[chip], func(int) error { return save() }, stageProgress); err != nil {
				return fmt.Errorf("apply Engage 75 radio settings (target 24, chip %s): %w", chip, err)
			}
			*settingsVerified = true
			if err := save(); err != nil {
				*settingsVerified = false
				return fmt.Errorf("save Engage 75 radio settings checkpoint (target 24, chip %s): %w", chip, err)
			}
		default:
			image, ok := byTarget[target]
			if !ok {
				return fmt.Errorf("missing prepared Engage 75 target %d", target)
			}
			if err := transferDECTPrepared(ctx, image, progress); err != nil {
				return err
			}
		}
	}
	return nil
}

// Share only radio progress fields, never legacy identity authority. The V2
// path does not manufacture a legacy sitelDECTRecovery to reuse the transfer.
func engage75RadioFields(state *firmwareRecoveryState) (*uint16, *bool, error) {
	if state != nil && state.SitelDECT != nil && state.SitelDECTV2 == nil {
		return &state.SitelDECT.RadioRevision, &state.SitelDECT.SettingsVerified, nil
	}
	if state != nil && state.SitelDECTV2 != nil && state.SitelDECT == nil {
		return &state.SitelDECTV2.RadioRevision, &state.SitelDECTV2.SettingsVerified, nil
	}
	return nil, nil, errors.New("missing or conflicting Engage 75 radio checkpoint")
}
