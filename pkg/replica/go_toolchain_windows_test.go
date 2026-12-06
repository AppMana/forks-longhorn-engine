//go:build windows

package replica

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/longhorn/sparse-tools/sparse"
)

func TestBuiltWithPOSIXRemoveAll(t *testing.T) {
	ok, err := goVersionAtLeast(runtime.Version(), posixRemoveAllMinor)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("built with %s", runtime.Version())
	if !ok {
		t.Fatalf("built with %s; os.RemoveAll needs go1.%d or later to delete files the replica holds open", runtime.Version(), posixRemoveAllMinor)
	}
}

// TestRemoveNameThenLinkOverOpenImage is hardlinkDisk's sequence on an image
// that a replica still has open through sparse-tools. ReFS keeps a deleted
// open file's name until the last handle closes, so the replica removes image
// names with sparse.RemoveName.
func TestRemoveNameThenLinkOverOpenImage(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "volume-head-000.img")
	dest := filepath.Join(dir, "volume-snap-000.img")
	if err := os.WriteFile(source, []byte("head"), 0o644); err != nil {
		t.Fatal(err)
	}
	open, err := sparse.NewDirectFileIoProcessor(dest, os.O_RDWR, 0o644, true)
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	if _, err := open.WriteAt(make([]byte, 4096), 0); err != nil {
		t.Fatal(err)
	}

	if err := sparse.RemoveName(dest); err != nil {
		t.Fatalf("RemoveName(%s) with the image open: %v", dest, err)
	}
	if err := os.Link(source, dest); err != nil {
		t.Fatalf("Link onto %s after RemoveName with the old image still open: %v", dest, err)
	}
	data, err := os.ReadFile(dest)
	if err != nil || string(data) != "head" {
		t.Fatalf("%s = %q, %v; want the linked head", dest, data, err)
	}
}
