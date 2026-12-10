package firmware

import (
	"strings"
	"testing"
)

func TestBulkCameraMaxArchiveAndMemoryHeadroom(t *testing.T) {
	if maxCameraArchive != int64(1<<32-1) {
		t.Fatalf("maxCameraArchive = %d, want %d", maxCameraArchive, int64(1<<32-1))
	}
	// Real PanaCast 40 VBS 5.14.0.21 size (2,166,185,101 bytes) fits within maxCameraArchive.
	const realVBS514Size = int64(2166185101)
	if realVBS514Size > maxCameraArchive {
		t.Fatalf("realVBS514Size %d exceeds maxCameraArchive %d", realVBS514Size, maxCameraArchive)
	}

	orig := snapshotAvailableMemory
	t.Cleanup(func() { snapshotAvailableMemory = orig })

	snapshotAvailableMemory = func() (int64, bool) { return 4 << 30, true }
	if err := ensureSnapshotMemoryHeadroom(realVBS514Size); err != nil {
		t.Fatalf("ensureSnapshotMemoryHeadroom(2.16 GiB on 4 GiB avail) = %v", err)
	}

	snapshotAvailableMemory = func() (int64, bool) { return 2 << 30, true }
	if err := ensureSnapshotMemoryHeadroom(realVBS514Size); err == nil || !strings.Contains(err.Error(), "not enough available memory") {
		t.Fatalf("ensureSnapshotMemoryHeadroom(2.16 GiB on 2 GiB avail) = %v, want memory error", err)
	}

	// Ordinary headset archives under maxNativeArchive bypass the camera memory check.
	snapshotAvailableMemory = func() (int64, bool) { return 1 << 20, true }
	if err := ensureSnapshotMemoryHeadroom(maxNativeArchive); err != nil {
		t.Fatalf("ensureSnapshotMemoryHeadroom(maxNativeArchive) = %v", err)
	}
}
