//go:build windows

package replica

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/longhorn/sparse-tools/sparse"

	"github.com/longhorn/longhorn-engine/pkg/util"
)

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
