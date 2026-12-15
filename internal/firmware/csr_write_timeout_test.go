package firmware

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// csrChunkFaultTransport simulates a direct-USB Protocol 7 CSR-OTA headset
// over 64-byte GNP HID reports, injecting per-chunk write errors on demand.
type csrChunkFaultTransport struct {
	address       byte
	preload       int
	chunkErrors   map[int][]error // chunkIndex -> ordered write errors to inject
	verifyStatus  byte            // status byte sent in OtaEventVerifyStatus (0x00 = OK)
	emitFinalProg bool            // emit trailing OtaEventPreloadProgress on final chunk
	totalChunks   int

	writes          [][]byte
	chunkAttempts   map[int][][]byte // chunkIndex -> exact frame sent on each attempt
	acceptedChunks  map[int][]byte   // chunkIndex -> accepted payload data
	replies         [][]byte
	sawWriteVersion bool
	sawCommit       bool
	eventSeq        byte
}

func newCSRChunkFaultTransport(address byte, preload, totalChunks int) *csrChunkFaultTransport {
	return &csrChunkFaultTransport{
		address:        address,
		preload:        preload,
		totalChunks:    totalChunks,
		chunkErrors:    map[int][]error{},
		chunkAttempts:  map[int][][]byte{},
		acceptedChunks: map[int][]byte{},
		eventSeq:       0xb0,
	}
}

func (f *csrChunkFaultTransport) Close() error { return nil }

func (f *csrChunkFaultTransport) nextEventSeq() byte {
	s := f.eventSeq
	f.eventSeq++
	return s
}

func (f *csrChunkFaultTransport) Write(report []byte) error {
	frame := append([]byte(nil), report...)
	f.writes = append(f.writes, frame)

	address, seq, flags, class, op := frame[1], frame[3], frame[4], frame[5], frame[6]
	if flags&0xc0 == GnpFlagQuery {
		data := []byte{2, 0x01, 0x82}
		switch {
		case class == 0x02 && op == 0x03:
			data = []byte{5, '1', '.', '4', '.', '8'}
		case class == 0x02 && op == 0x11:
			data = []byte{0x17, 0x25}
		case class == 0x12 && op == 0x00:
			data = []byte{0, 0, 0, 0}
		}
		reply := append([]byte{GnpReportID, 0x00, address, seq, GnpFlagResponse | byte(6+len(data)), class, op}, data...)
		f.replies = append(f.replies, padTo64(reply))
		return nil
	}

	if class == GnpClassCsrOta && op == OtaOpWriteBlock {
		idx := int(binary.LittleEndian.Uint16(frame[7:9]))
		n := int(binary.LittleEndian.Uint16(frame[9:11]))
		f.chunkAttempts[idx] = append(f.chunkAttempts[idx], frame)
		if errs := f.chunkErrors[idx]; len(errs) > 0 {
			err := errs[0]
			f.chunkErrors[idx] = errs[1:]
			return err
		}
		f.acceptedChunks[idx] = append([]byte(nil), frame[11:11+n]...)
		if idx%f.preload == 0 || (f.emitFinalProg && idx == f.totalChunks-1) {
			var payload [4]byte
			binary.LittleEndian.PutUint32(payload[:], uint32(idx))
			evt := append([]byte{GnpReportID, 0x00, f.address, f.nextEventSeq(), GnpFlagEvent, GnpEventTag, OtaEventPreloadProgress}, payload[:]...)
			f.replies = append(f.replies, padTo64(evt))
		}
		if idx == f.totalChunks-1 {
			evt := []byte{GnpReportID, 0x00, f.address, f.nextEventSeq(), 0x07, GnpEventTag, OtaEventVerifyStatus, f.verifyStatus}
			f.replies = append(f.replies, padTo64(evt))
		}
		return nil
	}

	ack := append([]byte{GnpReportID, 0x00, address, seq, GnpFlagAck, GnpAckOK}, frame[1:6]...)
	f.replies = append(f.replies, padTo64(ack))
	switch op {
	case OtaOpSendStart:
		evt := []byte{GnpReportID, 0x00, f.address, f.nextEventSeq(), GnpFlagEvent, GnpEventTag, OtaEventFlashEraseDone, 0, 0, 0, 0}
		f.replies = append(f.replies, padTo64(evt))
	case OtaOpWriteFwVersion:
		f.sawWriteVersion = true
	case OtaOpDfuFromSquif:
		f.sawCommit = true
	}
	return nil
}

func (f *csrChunkFaultTransport) Read(time.Duration) ([]byte, error) {
	if len(f.replies) == 0 {
		return nil, errors.New("test transport read timeout")
	}
	r := f.replies[0]
	f.replies = f.replies[1:]
	return r, nil
}

func wrappedHidrawWriteErr(errno syscall.Errno) error {
	return fmt.Errorf("hidraw write: %w", &fs.PathError{
		Op:   "write",
		Path: "/dev/hidraw17",
		Err:  errno,
	})
}

func makeTestFooter256() []byte {
	footer := make([]byte, 256)
	for i := range footer {
		footer[i] = byte((i*37 + 0x25) & 0xff)
	}
	return footer
}

func TestCsrOtaPartition254Chunk4RetriesETIMEDOUTAndCommits(t *testing.T) {
	footer := makeTestFooter256()
	tr := newCSRChunkFaultTransport(GnpSrcHost, 10, 5)
	tr.emitFinalProg = true
	tr.chunkErrors[4] = []error{
		wrappedHidrawWriteErr(syscall.ETIMEDOUT),
		wrappedHidrawWriteErr(syscall.ETIMEDOUT),
	}

	var sleeps []time.Duration
	committed := false
	reattached := false

	opts := CsrOtaOptions{
		AckTimeout:    200 * time.Millisecond,
		EraseTimeout:  200 * time.Millisecond,
		VerifyTimeout: 200 * time.Millisecond,
		ReattachWait:  200 * time.Millisecond,
		Preload:       10,
	}
	u := NewCsrOtaUpdater(tr, opts, 64, GnpSrcHost, 0x2517)
	u.sleep = func(d time.Duration) { sleeps = append(sleeps, d) }
	u.recordCommit = func() error {
		committed = true
		return nil
	}
	u.verifyReattach = func() error {
		reattached = true
		return nil
	}

	part := OtaPartition{ID: 254, CRC32: csrImageCRC(footer), Data: footer}
	if err := u.FlashAll([]OtaPartition{part}, [3]byte{1, 6, 2}); err != nil {
		t.Fatalf("FlashAll failed after transient ETIMEDOUT on partition 254 chunk 4: %v", err)
	}

	// Verify exact retry sleep count and duration.
	if len(sleeps) != 2 {
		t.Fatalf("sleep count = %d, want 2 (%v)", len(sleeps), sleeps)
	}
	for i, d := range sleeps {
		if d != csrWriteTimeoutRetryDelay {
			t.Errorf("sleep[%d] = %s, want %s", i, d, csrWriteTimeoutRetryDelay)
		}
	}

	// Verify 5 chunks (52, 52, 52, 52, 48 bytes) and exact retry attempts on chunk 4.
	wantSizes := []int{52, 52, 52, 52, 48}
	var rebuilt []byte
	for idx, wantSize := range wantSizes {
		wantAttempts := 1
		if idx == 4 {
			wantAttempts = 3
		}
		attempts := tr.chunkAttempts[idx]
		if len(attempts) != wantAttempts {
			t.Fatalf("chunk %d attempts = %d, want %d", idx, len(attempts), wantAttempts)
		}
		for a := 1; a < len(attempts); a++ {
			if !bytes.Equal(attempts[a], attempts[0]) {
				t.Fatalf("chunk %d retry %d frame bytes differed from initial attempt", idx, a)
			}
		}
		got := tr.acceptedChunks[idx]
		if len(got) != wantSize {
			t.Fatalf("chunk %d payload len = %d, want %d", idx, len(got), wantSize)
		}
		rebuilt = append(rebuilt, got...)
	}
	if !bytes.Equal(rebuilt, footer) {
		t.Fatal("reconstructed partition 254 bytes do not match footer input")
	}

	// Verify chunk 4 header framing (innerLen=58=0x3a, idx=4, payloadLen=48=0x30, 5 zero pad bytes).
	c4 := tr.chunkAttempts[4][0]
	wantHdr := []byte{0x05, 0x08, 0x00, 0x00, 0x3a, 0x0f, 0x1a, 0x04, 0x00, 0x30, 0x00}
	if len(c4) != 64 || !bytes.Equal(c4[:11], wantHdr) {
		t.Fatalf("chunk 4 header = %x (len=%d), want %x (len=64)", c4[:min(11, len(c4))], len(c4), wantHdr)
	}
	if !bytes.Equal(c4[59:64], make([]byte, 5)) {
		t.Fatalf("chunk 4 trailing pad = %x, want 5 zero bytes", c4[59:64])
	}

	if !tr.sawWriteVersion || !committed || !tr.sawCommit || !reattached {
		t.Fatalf("post-chunk steps incomplete: writeVersion=%v recordCommit=%v commit=%v reattach=%v",
			tr.sawWriteVersion, committed, tr.sawCommit, reattached)
	}
}

func TestCsrOtaNonFinalChunkRetriesETIMEDOUT(t *testing.T) {
	footer := makeTestFooter256()
	tr := newCSRChunkFaultTransport(GnpSrcHost, 10, 5)
	tr.chunkErrors[0] = []error{wrappedHidrawWriteErr(syscall.ETIMEDOUT)}
	tr.chunkErrors[2] = []error{wrappedHidrawWriteErr(syscall.ETIMEDOUT)}

	var sleeps []time.Duration
	u := NewCsrOtaUpdater(tr, CsrOtaOptions{
		AckTimeout:    200 * time.Millisecond,
		EraseTimeout:  200 * time.Millisecond,
		VerifyTimeout: 200 * time.Millisecond,
		Preload:       10,
	}, 64, GnpSrcHost, 0x2517)
	u.sleep = func(d time.Duration) { sleeps = append(sleeps, d) }

	if err := u.flashPartition(OtaPartition{ID: 5, CRC32: csrImageCRC(footer), Data: footer}, [3]byte{1, 6, 2}); err != nil {
		t.Fatalf("flashPartition failed on non-final ETIMEDOUT retry: %v", err)
	}
	if len(sleeps) != 2 {
		t.Fatalf("sleep count = %d, want 2", len(sleeps))
	}
	if len(tr.chunkAttempts[0]) != 2 || len(tr.chunkAttempts[2]) != 2 {
		t.Fatalf("attempts chunk0=%d chunk2=%d, want 2 each", len(tr.chunkAttempts[0]), len(tr.chunkAttempts[2]))
	}
	if !tr.sawWriteVersion {
		t.Fatal("writeSoftwareVersion was not sent")
	}
}

func TestCsrOtaChunkWriteExhaustsETIMEDOUTRetries(t *testing.T) {
	footer := makeTestFooter256()
	tr := newCSRChunkFaultTransport(GnpSrcHost, 10, 5)
	tr.chunkErrors[4] = []error{
		wrappedHidrawWriteErr(syscall.ETIMEDOUT),
		wrappedHidrawWriteErr(syscall.ETIMEDOUT),
		wrappedHidrawWriteErr(syscall.ETIMEDOUT),
		wrappedHidrawWriteErr(syscall.ETIMEDOUT),
	}

	var sleeps []time.Duration
	committed := false
	reattached := false

	u := NewCsrOtaUpdater(tr, CsrOtaOptions{
		AckTimeout:    200 * time.Millisecond,
		EraseTimeout:  200 * time.Millisecond,
		VerifyTimeout: 200 * time.Millisecond,
		ReattachWait:  200 * time.Millisecond,
		Preload:       10,
	}, 64, GnpSrcHost, 0x2517)
	u.sleep = func(d time.Duration) { sleeps = append(sleeps, d) }
	u.recordCommit = func() error { committed = true; return nil }
	u.verifyReattach = func() error { reattached = true; return nil }

	err := u.FlashAll([]OtaPartition{{ID: 254, CRC32: csrImageCRC(footer), Data: footer}}, [3]byte{1, 6, 2})
	if err == nil {
		t.Fatal("FlashAll unexpectedly succeeded after exhausting ETIMEDOUT retries")
	}
	if !strings.Contains(err.Error(), "partition 254 chunk 4") {
		t.Fatalf("error = %q, want partition 254 chunk 4 context", err.Error())
	}
	if !errors.Is(err, syscall.ETIMEDOUT) || !errors.Is(err, unix.ETIMEDOUT) {
		t.Fatalf("error = %v, want wrapped ETIMEDOUT", err)
	}
	if got := len(tr.chunkAttempts[4]); got != csrWriteTimeoutMaxRetries+1 {
		t.Fatalf("chunk 4 attempts = %d, want %d", got, csrWriteTimeoutMaxRetries+1)
	}
	if len(sleeps) != csrWriteTimeoutMaxRetries {
		t.Fatalf("sleep count = %d, want %d (no sleep after final attempt)", len(sleeps), csrWriteTimeoutMaxRetries)
	}
	if tr.sawWriteVersion || committed || tr.sawCommit || reattached {
		t.Fatalf("unexpected post-failure steps: writeVersion=%v recordCommit=%v commit=%v reattach=%v",
			tr.sawWriteVersion, committed, tr.sawCommit, reattached)
	}
}

func TestCsrOtaChunkWriteDoesNotRetryNonTimeoutErrors(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{name: "ENODEV", err: wrappedHidrawWriteErr(syscall.ENODEV)},
		{name: "EIO", err: wrappedHidrawWriteErr(syscall.EIO)},
		{name: "EPIPE", err: wrappedHidrawWriteErr(syscall.EPIPE)},
		{name: "short-write", err: errors.New("hidraw short write: 32/64 bytes")},
	}

	footer := makeTestFooter256()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tr := newCSRChunkFaultTransport(GnpSrcHost, 10, 5)
			tr.chunkErrors[4] = []error{tc.err}

			var sleeps []time.Duration
			u := NewCsrOtaUpdater(tr, CsrOtaOptions{
				AckTimeout:    200 * time.Millisecond,
				EraseTimeout:  200 * time.Millisecond,
				VerifyTimeout: 200 * time.Millisecond,
				Preload:       10,
			}, 64, GnpSrcHost, 0x2517)
			u.sleep = func(d time.Duration) { sleeps = append(sleeps, d) }

			err := u.flashPartition(OtaPartition{ID: 254, CRC32: csrImageCRC(footer), Data: footer}, [3]byte{1, 6, 2})
			if err == nil {
				t.Fatalf("expected error %v, got nil", tc.err)
			}
			if !errors.Is(err, tc.err) {
				t.Fatalf("error = %v, want wrapped %v", err, tc.err)
			}
			if !strings.Contains(err.Error(), "partition 254 chunk 4") {
				t.Fatalf("error = %q, want partition 254 chunk 4", err.Error())
			}
			if got := len(tr.chunkAttempts[4]); got != 1 {
				t.Fatalf("chunk 4 attempts = %d, want 1 (must not retry %s)", got, tc.name)
			}
			if len(sleeps) != 0 {
				t.Fatalf("sleep count = %d, want 0", len(sleeps))
			}
			if tr.sawWriteVersion || tr.sawCommit {
				t.Fatalf("unexpected writeVersion=%v or commit=%v", tr.sawWriteVersion, tr.sawCommit)
			}
		})
	}
}

func TestCsrOtaChunk4RetryStillFailsOnNonZeroVerifyStatus(t *testing.T) {
	footer := makeTestFooter256()
	tr := newCSRChunkFaultTransport(GnpSrcHost, 10, 5)
	tr.emitFinalProg = true
	tr.verifyStatus = 0x01
	tr.chunkErrors[4] = []error{
		wrappedHidrawWriteErr(syscall.ETIMEDOUT),
		wrappedHidrawWriteErr(syscall.ETIMEDOUT),
	}

	var sleeps []time.Duration
	committed := false
	reattached := false

	u := NewCsrOtaUpdater(tr, CsrOtaOptions{
		AckTimeout:    200 * time.Millisecond,
		EraseTimeout:  200 * time.Millisecond,
		VerifyTimeout: 200 * time.Millisecond,
		ReattachWait:  200 * time.Millisecond,
		Preload:       10,
	}, 64, GnpSrcHost, 0x2517)
	u.sleep = func(d time.Duration) { sleeps = append(sleeps, d) }
	u.recordCommit = func() error { committed = true; return nil }
	u.verifyReattach = func() error { reattached = true; return nil }

	err := u.FlashAll([]OtaPartition{{ID: 254, CRC32: csrImageCRC(footer), Data: footer}}, [3]byte{1, 6, 2})
	if err == nil {
		t.Fatal("FlashAll unexpectedly succeeded with verifyStatus=0x01")
	}
	if !strings.Contains(err.Error(), "verifyStatus failed") {
		t.Fatalf("error = %q, want verifyStatus failed", err.Error())
	}
	if len(sleeps) != 2 {
		t.Fatalf("sleep count = %d, want 2", len(sleeps))
	}
	if tr.sawWriteVersion || committed || tr.sawCommit || reattached {
		t.Fatalf("verify failure must stop before version/commit: writeVersion=%v recordCommit=%v commit=%v reattach=%v",
			tr.sawWriteVersion, committed, tr.sawCommit, reattached)
	}
}
