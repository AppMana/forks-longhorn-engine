//go:build windows

package replica

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/longhorn/sparse-tools/sparse"

	"github.com/longhorn/longhorn-engine/pkg/types"
	"github.com/longhorn/longhorn-engine/pkg/util"
)

var getDiskFreeSpaceW = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetDiskFreeSpaceW")

// exactAllocationVolume is this test's own oracle: ReFS with 4 KiB clusters
// reports sparse allocation per 4 KiB block; NTFS allocates sparse files in
// 64 KiB units.
func exactAllocationVolume(t *testing.T, dir string) (string, bool) {
	t.Helper()
	path, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		t.Fatal(err)
	}
	root := make([]uint16, windows.MAX_PATH)
	if err := windows.GetVolumePathName(path, &root[0], uint32(len(root))); err != nil {
		t.Fatal(err)
	}
	fsName := make([]uint16, windows.MAX_PATH)
	if err := windows.GetVolumeInformation(&root[0], nil, 0, nil, nil, nil, &fsName[0], uint32(len(fsName))); err != nil {
		t.Fatal(err)
	}
	var sectorsPerCluster, bytesPerSector, freeClusters, totalClusters uint32
	if ok, _, err := getDiskFreeSpaceW.Call(
		uintptr(unsafe.Pointer(&root[0])),
		uintptr(unsafe.Pointer(&sectorsPerCluster)),
		uintptr(unsafe.Pointer(&bytesPerSector)),
		uintptr(unsafe.Pointer(&freeClusters)),
		uintptr(unsafe.Pointer(&totalClusters)),
	); ok == 0 {
		t.Fatal(err)
	}
	fs := windows.UTF16ToString(fsName)
	cluster := sectorsPerCluster * bytesPerSector
	t.Logf("%s is %s with %d-byte clusters", windows.UTF16ToString(root), fs, cluster)
	return windows.UTF16ToString(root), fs == "ReFS" && cluster == 4096
}

// The replica builds each layer's block map from its allocated ranges, so a
// volume that reports allocation coarser than 4 KiB reads blocks from the
// wrong layer. Opening a replica there must fail.
func TestNewChecksAllocationGranularity(t *testing.T) {
	dir := t.TempDir()
	root, exact := exactAllocationVolume(t, dir)
	r, err := New(context.Background(), 3*b, b, dir+`\replica`, nil, false, false, 250, 0, false, false, types.ReplicaStateInitial, 3*b, "")
	if r != nil {
		defer r.Close()
	}
	if exact {
		if err != nil {
			t.Fatalf("New on %s refused a volume with exact allocation: %v", root, err)
		}
		return
	}
	if err == nil {
		t.Fatalf("New on %s accepted a volume without exact 4 KiB allocation", root)
	}
	for _, want := range []string{root, "ReFS with 4 KiB clusters"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q does not name %q", err, want)
		}
	}
}

// The actual size of a layer counts blocks written through a handle whose
// data the cache has not flushed yet, like st_blocks counts delayed
// allocation on Linux. FileStandardInfo.AllocationSize leaves them out, so
// UnmapAt reported unmapping nothing right after a write.
func TestActualSizeCountsUnflushedWrites(t *testing.T) {
	name := filepath.Join(t.TempDir(), "volume-head-000.img")
	f, err := sparse.NewDirectFileIoProcessor(name, os.O_RDWR, 0o600, true)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(1 << 20); err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 8*b)
	fill(data, 1)
	if _, err := f.WriteAt(data, 0); err != nil {
		t.Fatal(err)
	}
	if got := util.GetFileActualSize(name); got != 8*b {
		t.Fatalf("actual size after an unflushed %d-byte write = %d", 8*b, got)
	}
	if _, err := f.UnmapAt(b, 0); err != nil {
		t.Fatal(err)
	}
	if got := util.GetFileActualSize(name); got != 7*b {
		t.Fatalf("actual size after unmapping %d bytes = %d, want %d", b, got, 7*b)
	}
}
