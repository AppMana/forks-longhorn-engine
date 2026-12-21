package replica

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/longhorn/sparse-tools/sparse"
	sparserest "github.com/longhorn/sparse-tools/sparse/rest"

	"github.com/longhorn/longhorn-engine/pkg/backingfile"
	"github.com/longhorn/longhorn-engine/pkg/qcow"
	"github.com/longhorn/longhorn-engine/pkg/types"
)

func runBackingFileLifecycleAndRebuildParity(t *testing.T, format string) {
	t.Helper()
	const (
		sectorSize  = 4096
		backingSize = 48 * sectorSize // 192 KiB (3 x 64 KiB NTFS sparse units)
		volumeSize  = 64 * sectorSize // 256 KiB (4 x 64 KiB NTFS sparse units; larger than backing file!)
	)

	root := t.TempDir()
	rawBackingPath := filepath.Join(root, "backing.raw")

	// Build a sparse backing image (leave [64 KiB..128 KiB) zeroed/sparse and write distinct non-zero 4 KiB sectors in [0..64 KiB) and [128 KiB..192 KiB)).
	expectedBacking := make([]byte, volumeSize)
	bfCreate, err := sparse.NewBufferedFileIoProcessor(rawBackingPath, os.O_RDWR, 0666, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := bfCreate.Truncate(backingSize); err != nil {
		t.Fatal(err)
	}
	for s := 0; s < 48; s++ {
		if s >= 16 && s < 32 {
			// Leave middle 64 KiB cluster sparse/hole on disk!
			continue
		}
		blk := bytes.Repeat([]byte{byte(0x20 + s)}, sectorSize)
		copy(expectedBacking[s*sectorSize:(s+1)*sectorSize], blk)
		if _, err := bfCreate.WriteAt(blk, int64(s*sectorSize)); err != nil {
			t.Fatal(err)
		}
	}
	if err := bfCreate.Close(); err != nil {
		t.Fatal(err)
	}

	backingPath := rawBackingPath
	if format == "qcow2" {
		backingPath = filepath.Join(root, "backing.qcow2")
		if err := qcow.ConvertRawToQcow2(rawBackingPath, backingPath); err != nil {
			t.Fatalf("ConvertRawToQcow2 failed: %v", err)
		}
	}

	bf1, err := backingfile.OpenBackingFile(backingPath)
	if err != nil {
		t.Fatalf("OpenBackingFile(%s) failed: %v", format, err)
	}
	defer func() { _ = bf1.Disk.Close() }()

	repDir1 := filepath.Join(root, "rep1")
	if err := os.MkdirAll(repDir1, 0755); err != nil {
		t.Fatal(err)
	}

	r1, err := New(context.Background(), volumeSize, sectorSize, repDir1, bf1, false, false, 250, 0, false, false, types.ReplicaStateInitial, volumeSize, "")
	if err != nil {
		t.Fatalf("New replica with %s backing file failed: %v", format, err)
	}
	defer func() {
		if r1 != nil {
			_ = r1.Close()
		}
	}()

	// 1. Sub-4 KiB partial write inside the first 64 KiB cluster (sector 1, offset 4096+128, length 512)
	// plus a partial write in sector 50 (past BackingFile.Size(), inside [192 KiB..256 KiB)).
	expectedSnap1 := append([]byte(nil), expectedBacking...)
	patch1 := bytes.Repeat([]byte{0xee}, 512)
	if _, err := r1.WriteAt(patch1, sectorSize+128); err != nil {
		t.Fatalf("partial WriteAt in sector 1 failed: %v", err)
	}
	copy(expectedSnap1[sectorSize+128:sectorSize+128+512], patch1)

	patchPastBacking := bytes.Repeat([]byte{0xdd}, 1024)
	if _, err := r1.WriteAt(patchPastBacking, 50*sectorSize+256); err != nil {
		t.Fatalf("partial WriteAt past BackingFile.Size() failed: %v", err)
	}
	copy(expectedSnap1[50*sectorSize+256:50*sectorSize+256+1024], patchPastBacking)

	// Verify neighbouring 4 KiB sectors 0 and 2..15 in the same 64 KiB NTFS sparse unit still read from BackingFile!
	got := make([]byte, volumeSize)
	if _, err := r1.ReadAt(got, 0); err != nil {
		t.Fatalf("ReadAt after partial 4 KiB write failed: %v", err)
	}
	if !bytes.Equal(got, expectedSnap1) {
		for s := 0; s < 64; s++ {
			if !bytes.Equal(got[s*sectorSize:(s+1)*sectorSize], expectedSnap1[s*sectorSize:(s+1)*sectorSize]) {
				t.Fatalf("sector %d mismatch after partial write (NTFS 64 KiB zero-fill masked BackingFile!)", s)
			}
		}
	}

	// Verify ListDisks / GetSnapshotCount / GetSnapshotSizeUsage never poison r1.Info().Error on sparse plain BackingFile!
	_ = r1.ListDisks()
	if r1.Info().Error != "" {
		t.Fatalf("ListDisks poisoned replica Error on sparse %s BackingFile: %s", format, r1.Info().Error)
	}
	if used, _ := r1.GetSnapshotCount(); used != 0 {
		t.Fatalf("GetSnapshotCount counted BackingFile as snapshot: got %d, want 0", used)
	}
	if sz := r1.GetSnapshotSizeUsage(); sz != 0 {
		t.Fatalf("GetSnapshotSizeUsage counted BackingFile size %d before any snapshots existed", sz)
	}

	// 2. Snapshot snap-001, then write sector 2 + TRIM/Unmap sector 3 (which has backing data!), then snapshot snap-002.
	now := getNow()
	if err := r1.Snapshot("001", true, now, nil); err != nil {
		t.Fatal(err)
	}

	expectedSnap2 := append([]byte(nil), expectedSnap1...)
	sec2 := bytes.Repeat([]byte{0x99}, sectorSize)
	if _, err := r1.WriteAt(sec2, 2*sectorSize); err != nil {
		t.Fatal(err)
	}
	copy(expectedSnap2[2*sectorSize:3*sectorSize], sec2)

	if err := r1.Snapshot("002", true, now, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := r1.ReadAt(got, 0); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, expectedSnap2) {
		t.Fatalf("snap-002 content mismatch")
	}

	// 3. Revert to volume-snap-001.img and verify sector 2 falls back to BackingFile while sector 1 keeps patch1!
	r1, err = r1.Revert("volume-snap-001.img", getNow())
	if err != nil {
		t.Fatalf("Revert to snap-001 failed: %v", err)
	}
	if _, err := r1.ReadAt(got, 0); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, expectedSnap1) {
		t.Fatalf("ReadAt after Revert to snap-001 did not restore BackingFile + snap-001 bytes")
	}

	// 4. Write new sector 34 (second non-zero 64 KiB region of BackingFile), take snap-003, coalesce/remove snap-001 -> snap-003.
	expectedFinal := append([]byte(nil), expectedSnap1...)
	sec34 := bytes.Repeat([]byte{0x77}, sectorSize)
	if _, err := r1.WriteAt(sec34, 34*sectorSize); err != nil {
		t.Fatal(err)
	}
	copy(expectedFinal[34*sectorSize:35*sectorSize], sec34)
	if err := r1.Snapshot("003", true, getNow(), nil); err != nil {
		t.Fatal(err)
	}
	// Remove orphaned branch snap-002 first, then coalesce snap-001 into snap-003.
	if err := r1.RemoveDiffDisk("volume-snap-002.img", true); err != nil {
		t.Fatal(err)
	}
	if err := r1.MarkDiskAsRemoved("001"); err != nil {
		t.Fatal(err)
	}
	actions, err := r1.PrepareRemoveDisk("001")
	if err != nil {
		t.Fatal(err)
	}
	for _, act := range actions {
		switch act.Action {
		case OpCoalesce:
			if err := sparse.FoldFile(r1.diskPath(act.Target), r1.diskPath(act.Source), &noopFoldOps{}); err != nil {
				t.Fatalf("FoldFile(%s -> %s) failed: %v", act.Source, act.Target, err)
			}
		case OpReplace:
			if err := r1.ReplaceDisk(act.Target, act.Source); err != nil {
				t.Fatalf("ReplaceDisk(%s, %s) failed: %v", act.Target, act.Source, err)
			}
		case OpRemove:
			if err := r1.RemoveDiffDisk(act.Source, false); err != nil {
				t.Fatalf("RemoveDiffDisk(%s) failed: %v", act.Source, err)
			}
		}
	}

	if _, err := r1.ReadAt(got, 0); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, expectedFinal) {
		t.Fatalf("ReadAt after snapshot coalesce mismatch")
	}

	// 5. Compute snapshot crc64 checksum on rep1 and simulate replica rebuild onto rep2 (syncing delta layer + meta only, sharing BackingFile).
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	if err := os.Chdir(repDir1); err != nil {
		t.Fatal(err)
	}
	sum1, err := hashSnapshot(context.Background(), "003")
	if err != nil {
		t.Fatalf("hashSnapshot on rep1 failed: %v", err)
	}

	repDir2 := filepath.Join(root, "rep2")
	if err := os.MkdirAll(repDir2, 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"volume-snap-003.img",
		"volume-snap-003.img.meta",
		r1.Info().Head,
		r1.Info().Head + ".meta",
		volumeMetaData,
	} {
		srcFile := filepath.Join(repDir1, name)
		dstFile := filepath.Join(repDir2, name)
		if !strings.HasSuffix(name, ".img") && !strings.HasSuffix(name, ".meta") {
			rawBytes, rErr := os.ReadFile(srcFile)
			if rErr != nil {
				t.Fatal(rErr)
			}
			if wErr := os.WriteFile(dstFile, rawBytes, 0644); wErr != nil {
				t.Fatal(wErr)
			}
			continue
		}
		ln, lErr := net.Listen("tcp", "127.0.0.1:0")
		if lErr != nil {
			t.Fatal(lErr)
		}
		port := ln.Addr().(*net.TCPAddr).Port
		_ = ln.Close()

		srvCtx, cancel := context.WithCancel(context.Background())
		srvDone := make(chan error, 1)
		go func() {
			err := sparserest.Server(srvCtx, strconv.Itoa(port), dstFile, &sparserest.SyncFileStub{})
			if err != nil && err != http.ErrServerClosed {
				srvDone <- err
				return
			}
			srvDone <- nil
		}()

		directIO := strings.HasSuffix(name, ".img")
		if err := sparse.SyncFile(srcFile, "127.0.0.1:"+strconv.Itoa(port), 30, directIO, false); err != nil {
			cancel()
			t.Fatalf("SyncFile(%s, directIO=%v) failed: %v", name, directIO, err)
		}
		cancel()
		if sErr := <-srvDone; sErr != nil {
			t.Fatalf("sparserest.Server(%s) failed: %v", name, sErr)
		}
	}

	if err := os.Chdir(repDir2); err != nil {
		t.Fatal(err)
	}
	sum2, err := hashSnapshot(context.Background(), "003")
	if err != nil {
		t.Fatalf("hashSnapshot on rebuilt rep2 failed: %v", err)
	}
	if sum1 != sum2 {
		t.Fatalf("rebuilt snapshot crc64 checksum mismatch: rep1=%s rep2=%s", sum1, sum2)
	}

	bf2, err := backingfile.OpenBackingFile(backingPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bf2.Disk.Close() }()

	r2, err := New(context.Background(), volumeSize, sectorSize, repDir2, bf2, false, false, 250, 0, false, false, types.ReplicaStateOpen, volumeSize, "")
	if err != nil {
		t.Fatalf("Open rebuilt rep2 failed: %v", err)
	}
	defer func() { _ = r2.Close() }()

	got2 := make([]byte, volumeSize)
	if _, err := r2.ReadAt(got2, 0); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got2, expectedFinal) {
		t.Fatalf("rebuilt rep2 byte parity mismatch against rep1")
	}
}

type noopFoldOps struct{}

func (noopFoldOps) UpdateFileHandlingProgress(int, bool, error) {}

func TestBackingFileRawAndQcow2Parity(t *testing.T) {
	t.Run("raw", func(t *testing.T) {
		runBackingFileLifecycleAndRebuildParity(t, "raw")
	})
	t.Run("qcow2", func(t *testing.T) {
		runBackingFileLifecycleAndRebuildParity(t, "qcow2")
	})
}
