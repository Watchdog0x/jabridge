package firmware

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/Watchdog0x/jabridge/internal/history"
)

const (
	csrLanguageTransferring = "csr17-language-transferring"
	csrLanguageCommitting   = "csr17-language-committing"
)

type csrLanguageConnection struct {
	csrExtendedConnection
	TunesVersion string
	Battery      func(context.Context) (int, bool, error)
}

type csrLanguageBackend interface {
	Open(context.Context) (csrLanguageConnection, error)
	Reconnect(context.Context, csrExtendedIdentity) (csrLanguageConnection, error)
}

type csrLanguageRecovery struct {
	SourceAttachment   string `json:"sourceAttachment"`
	SourceLanguage     uint16 `json:"sourceLanguage"`
	SourceTunesVersion string `json:"sourceTunesVersion"`
	TuneVersion        string `json:"tuneVersion"`
}

var errCSRLanguageNotApplied = errors.New("the update did not apply; the headset is unchanged")

func validCSRLanguageRecovery(state firmwareRecoveryState) error {
	info := state.CSRLanguage
	profile, ok := csr17LanguageProfileForPID(state.RuntimePID)
	if info == nil || state.Protocol != 17 || !ok || state.Language == 0 || state.USBPort == "" || (state.Phase != csrLanguageTransferring && state.Phase != csrLanguageCommitting) {
		return errors.New("voice language recovery record is incomplete")
	}
	if info.SourceAttachment == "" || len(info.SourceAttachment) > 256 || info.SourceLanguage == 0 {
		return errors.New("voice language source identity is incomplete")
	}
	identity, err := hex.DecodeString(state.TargetIdentitySHA256)
	if err != nil || len(identity) != 32 {
		return errors.New("voice language recovery identity is invalid")
	}
	if _, err := parseVersionTriplet(info.TuneVersion); err != nil {
		return errors.New("voice language target pack version is invalid")
	}
	if _, err := parseVersionTriplet(info.SourceTunesVersion); err != nil {
		return errors.New("voice language source pack version is invalid")
	}
	targets, err := parseTargetPIDs(state.TargetUSBPIDs)
	if err != nil || !profile.matchesTargets(targets) {
		return errors.New("voice language recovery archive targets another device")
	}
	return nil
}

func csrTuneVersionString(version [3]byte) string {
	return fmt.Sprintf("%d.%d.%d", version[0], version[1], version[2])
}

func validateCSRLanguageConnection(connection csrLanguageConnection) error {
	if err := validateExtendedConnection(connection.csrExtendedConnection); err != nil {
		return err
	}
	id := connection.Identity
	if !VoiceLanguageSupported(id.PID) || id.Variant == "" || !bytes.Contains(id.FirmwareProtocols, []byte{17}) {
		return errors.New("voice language update requires a supported Protocol 17 USB endpoint")
	}
	if _, err := parseVersionTriplet(connection.TunesVersion); err != nil {
		return errors.New("headset voice pack version could not be read")
	}
	return nil
}

func csrLanguageInstalled(connection csrLanguageConnection, plan csrLanguagePlan) bool {
	return connection.Identity.Version == plan.Firmware && connection.Identity.Language == plan.Language && connection.TunesVersion == csrTuneVersionString(plan.TuneVersion)
}

// Committing recovery is strictly read-only, including after a process dies
// before the commit acknowledgement. The caller saves every checkpoint durably
// and retains its archive/identity record on every error.
func runCSRLanguageUpdate(ctx context.Context, backend csrLanguageBackend, plan csrLanguagePlan, phase string, originalAttachment string, expectedIdentity string, checkpoint func(string, csrLanguageConnection) error, progress func(uint32, uint32), recovery ...*csrLanguageRecovery) (resultErr error) {
	if backend == nil || checkpoint == nil || len(plan.Image) == 0 || plan.Language == 0 || plan.Preload < 1 || plan.Preload > 10 || (phase != "" && phase != csrLanguageTransferring && phase != csrLanguageCommitting) {
		return errors.New("incomplete voice language update plan")
	}
	if phase != "" && (expectedIdentity == "" || originalAttachment == "") {
		return firmwareHistoryError("recovery-required", errors.New("voice language recovery identity is incomplete"))
	}
	if _, err := parseVersionTriplet(plan.Firmware); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var productID uint16
	csrEvent := func(action string) history.Event {
		event := history.Event{Component: "firmware", Action: action, USBProduct: productID}
		if productID != 0 {
			event.Connection = "usb"
		}
		return event
	}
	historyStage := "csr-prepare"
	finish := history.Begin(csrEvent(historyStage))
	nextStage := func(action string) {
		if historyStage == action {
			return
		}
		finish(nil)
		historyStage = action
		finish = history.Begin(csrEvent(historyStage))
	}
	defer func() {
		if value := recover(); value != nil {
			finish(history.ErrPanic)
			panic(value)
		}
		finish(resultErr)
	}()
	connection, err := backend.Open(ctx)
	if err != nil {
		if connection.Close != nil {
			_ = connection.Close()
		}
		return err
	}
	defer func() {
		if connection.Close != nil {
			_ = connection.Close()
		}
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateCSRLanguageConnection(connection); err != nil {
		return err
	}
	productID = connection.Identity.PID
	before := connection.Identity
	if before.Version != plan.Firmware {
		return firmwareHistoryError("version-mismatch", errors.New("install the matching headset firmware before changing its voice language"))
	}
	if expectedIdentity != "" && extendedRecoveryIdentity(before) != expectedIdentity {
		return firmwareHistoryError("identity-changed", errors.New("unfinished voice language update belongs to another headset"))
	}
	if phase == csrLanguageCommitting {
		if originalAttachment == "" || before.Attachment == originalAttachment {
			return firmwareHistoryError("recovery-required", errors.New("voice language commit is unconfirmed; reconnect USB and run the same language update to check again; no update was repeated"))
		}
		if csrLanguageInstalled(connection, plan) {
			return nil
		}
		if len(recovery) == 1 && recovery[0] != nil && recovery[0].SourceLanguage == before.Language && recovery[0].SourceTunesVersion != "" && recovery[0].SourceTunesVersion == connection.TunesVersion {
			return errCSRLanguageNotApplied
		}
		return firmwareHistoryError("version-mismatch", errors.New("voice language state matches neither the source nor target; recovery remains read-only"))
	}
	if phase == "" && csrLanguageInstalled(connection, plan) {
		return nil
	}
	if connection.Battery == nil {
		return errors.New("headset battery verification is unavailable")
	}
	level, charging, err := connection.Battery(ctx)
	if err != nil {
		return fmt.Errorf("headset battery check: %w", err)
	}
	if level < 0 || level > 100 {
		return errors.New("headset returned an invalid battery level")
	}
	// Vendor USB precondition: a charging headset must have at least 10%.
	// The separate wireless updater's 30% policy is not used for USB.
	if charging && level < 10 {
		return errors.New("charge the headset to at least 10% before changing its voice language")
	}
	if err := checkpoint(csrLanguageTransferring, connection); err != nil {
		return err
	}
	nextStage("csr-transfer")
	session := &csrStageTransfer{io: connection.IO, onVerify: func() { nextStage("csr-verify") }}
	stage := csrExtendedStage{Partition: plan.Partition, Image: plan.Image, Version: plan.TuneVersion, Address: connection.Address, ReportSize: connection.ReportSize, ChunkBytes: extendedCSRChunkBytes, Preload: plan.Preload, Timeout: 30 * time.Second, SplitLanguage: true, Language: plan.Language}
	if err := session.transfer(ctx, stage, progress); err != nil {
		if history.Classify(err) == "verify-failed" {
			nextStage("csr-verify")
		}
		return fmt.Errorf("voice pack transfer: %w", err)
	}
	nextStage("csr-commit")
	if err := checkpoint(csrLanguageCommitting, connection); err != nil {
		return err
	}
	session.events = nil
	session.sent, session.total = 0, 1
	if err := session.command(ctx, OtaOpDfuFromSquif, nil); err != nil {
		return fmt.Errorf("voice language commit is unconfirmed; no command was repeated: %w", err)
	}
	// Once commit is acknowledged, finish the bounded restart sequence even
	// when the user cancels. Reconnect remains cancellable and read-only.
	restart, finishRestart := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer finishRestart()
	serial, err := session.query(restart, 2, 1)
	if err != nil {
		return fmt.Errorf("verify headset before restart: %w", err)
	}
	serialText, err := decodeExtendedIdentityString(serial)
	if err != nil || serialText != before.Serial {
		return firmwareHistoryError("identity-changed", errors.New("headset identity changed before restart; recovery record kept"))
	}
	// Match Jabra's SendGNPRebootCommand: read 0x0d/0x11 first, and still send
	// 0x0d/0x12 if the permission read is an explicit NAK or valid 1-byte non-1
	// value after commit, while rejecting malformed successful payloads.
	permission, err := session.query(restart, 0x0d, 0x11)
	if err != nil {
		if !errors.Is(err, errCSRQueryRejected) {
			return fmt.Errorf("headset restart permission query failed: %w", errors.Join(errors.New("restart unconfirmed"), err))
		}
	} else if len(permission) != 1 {
		return fmt.Errorf("malformed headset restart permission reply (%d bytes): restart unconfirmed", len(permission))
	}
	if err := session.commandClass(restart, 0x0d, 0x12, nil); err != nil {
		return fmt.Errorf("headset restart is unconfirmed: %w", err)
	}
	if err := connection.Close(); err != nil {
		connection.Close = nil
		return err
	}
	connection.Close = nil
	nextStage("csr-reattach")
	verify, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	connection, err = backend.Reconnect(verify, before)
	if err != nil {
		return fmt.Errorf("voice language update is unconfirmed; recovery record kept: %w", err)
	}
	if err := verify.Err(); err != nil {
		return err
	}
	if err := validateCSRLanguageConnection(connection); err != nil {
		return err
	}
	after := connection.Identity
	if after.Attachment == before.Attachment || after.Port != before.Port || after.PID != before.PID || after.Serial != before.Serial || after.Variant != before.Variant {
		return firmwareHistoryError("identity-changed", errors.New("headset identity or USB generation changed unexpectedly; recovery record kept"))
	}
	if !csrLanguageInstalled(connection, plan) {
		return firmwareHistoryError("version-mismatch", errors.New("headset voice language or pack version did not match; recovery record kept"))
	}
	return nil
}
