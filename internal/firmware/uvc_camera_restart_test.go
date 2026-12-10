package firmware

import (
	"context"
	"errors"
	"testing"
)

type fakeRestartIO struct {
	writes   [][]byte
	handler  func(ctx context.Context, packet []byte) ([]byte, error)
	pending  []byte
	readErr  error
	writeErr error
}

func (f *fakeRestartIO) Write(ctx context.Context, report []byte) error {
	f.writes = append(f.writes, append([]byte(nil), report...))
	if f.writeErr != nil {
		return f.writeErr
	}
	if f.handler != nil {
		reply, err := f.handler(ctx, report)
		f.pending = reply
		f.readErr = err
	}
	return nil
}

func (f *fakeRestartIO) Read(ctx context.Context) ([]byte, error) {
	if f.readErr != nil {
		err := f.readErr
		f.readErr = nil
		return nil, err
	}
	if f.pending != nil {
		out := f.pending
		f.pending = nil
		return out, nil
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func (f *fakeRestartIO) Close() error { return nil }

func makeGNPConfigReply(src, seq, op byte) []byte {
	pkt := make([]byte, 64)
	copy(pkt, []byte{5, 0, src, seq, 0xc7, 13, op, 1})
	return pkt
}

func makeGNPWriteAck(packet []byte) []byte {
	pkt := make([]byte, 64)
	copy(pkt, []byte{5, 0, packet[1], packet[3], 0xca, 0xff})
	copy(pkt[6:11], packet[1:6])
	return pkt
}

func makeGNPNAK(src, seq byte) []byte {
	pkt := make([]byte, 64)
	copy(pkt, []byte{5, 0, src, seq, 0xc6, 0xfe, 0x01})
	return pkt
}

func TestRestartUVCCameraConfigModeReads(t *testing.T) {
	t.Run("address 8 reads 8 and 1 then writes restart", func(t *testing.T) {
		io := &fakeRestartIO{
			handler: func(_ context.Context, pkt []byte) ([]byte, error) {
				if pkt[4]&0xc0 == 0x40 {
					return makeGNPConfigReply(pkt[1], pkt[3], pkt[6]), nil
				}
				return makeGNPWriteAck(pkt), nil
			},
		}
		if err := restartUVCCamera(context.Background(), &sitelRuntime{io: io}, 8); err != nil {
			t.Fatalf("restartUVCCamera(8) failed: %v", err)
		}
		if len(io.writes) != 3 {
			t.Fatalf("writes = %d, want 3 (read 8, read 1, write 8)", len(io.writes))
		}
		if io.writes[0][1] != 8 || io.writes[0][6] != 0x11 || io.writes[1][1] != 1 || io.writes[1][6] != 0x11 || io.writes[2][1] != 8 || io.writes[2][6] != 0x12 {
			t.Fatalf("unexpected sequence: addrs=[%d,%d,%d] ops=[0x%x,0x%x,0x%x]",
				io.writes[0][1], io.writes[1][1], io.writes[2][1], io.writes[0][6], io.writes[1][6], io.writes[2][6])
		}
	})

	t.Run("address 1 deduplicates config read and writes restart", func(t *testing.T) {
		io := &fakeRestartIO{
			handler: func(_ context.Context, pkt []byte) ([]byte, error) {
				if pkt[4]&0xc0 == 0x40 {
					return makeGNPConfigReply(pkt[1], pkt[3], pkt[6]), nil
				}
				return makeGNPWriteAck(pkt), nil
			},
		}
		if err := restartUVCCamera(context.Background(), &sitelRuntime{io: io}, 1); err != nil {
			t.Fatalf("restartUVCCamera(1) failed: %v", err)
		}
		if len(io.writes) != 2 || io.writes[0][6] != 0x11 || io.writes[1][6] != 0x12 {
			t.Fatalf("unexpected writes for address 1: count=%d", len(io.writes))
		}
	})

	t.Run("refused config-mode reads still send restart", func(t *testing.T) {
		io := &fakeRestartIO{
			handler: func(_ context.Context, pkt []byte) ([]byte, error) {
				if pkt[4]&0xc0 == 0x40 {
					return makeGNPNAK(pkt[1], pkt[3]), nil
				}
				return makeGNPWriteAck(pkt), nil
			},
		}
		if err := restartUVCCamera(context.Background(), &sitelRuntime{io: io}, 8); err != nil {
			t.Fatalf("restartUVCCamera with NAKed config reads failed: %v", err)
		}
		if len(io.writes) != 3 || io.writes[2][6] != 0x12 {
			t.Fatalf("expected restart write after NAKed config reads, got %d writes", len(io.writes))
		}
	})

	t.Run("secondary address 1 timeout still sends restart", func(t *testing.T) {
		io := &fakeRestartIO{
			handler: func(_ context.Context, pkt []byte) ([]byte, error) {
				if pkt[4]&0xc0 == 0x40 && pkt[1] == 1 {
					return nil, context.DeadlineExceeded
				}
				if pkt[4]&0xc0 == 0x40 {
					return makeGNPConfigReply(pkt[1], pkt[3], pkt[6]), nil
				}
				return makeGNPWriteAck(pkt), nil
			},
		}
		if err := restartUVCCamera(context.Background(), &sitelRuntime{io: io}, 8); err != nil {
			t.Fatalf("restartUVCCamera with secondary timeout failed: %v", err)
		}
		if len(io.writes) != 3 || io.writes[2][6] != 0x12 {
			t.Fatalf("expected restart write after secondary address timeout, got %d writes", len(io.writes))
		}
	})

	t.Run("transport error stops before restart as not started", func(t *testing.T) {
		io := &fakeRestartIO{writeErr: errors.New("hidraw write failed")}
		err := restartUVCCamera(context.Background(), &sitelRuntime{io: io}, 8)
		if !errors.Is(err, errCameraCommandNotStarted) {
			t.Fatalf("err = %v, want errCameraCommandNotStarted", err)
		}
		if len(io.writes) != 1 {
			t.Fatalf("writes = %d, want 1 (stopped before restart)", len(io.writes))
		}
	})
}
