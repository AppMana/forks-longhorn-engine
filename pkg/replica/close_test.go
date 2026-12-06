package replica

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/longhorn/longhorn-engine/pkg/types"
)

// A closed replica, including one replaced by Reload, holds no file in its
// directory open. ReFS keeps removed open files in the directory until their
// last handle closes, so a leaked handle makes the directory unremovable.
func TestCloseReleasesReplicaDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "replica")
	r, err := New(context.Background(), 3*b, b, dir, nil, false, false, 250, 0, false, false, types.ReplicaStateInitial, 3*b, "")
	if err != nil {
		t.Fatal(err)
	}
	reloaded, err := r.Reload()
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if err := reloaded.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatalf("removing the directory of the closed replica: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("directory of the closed replica remains: %v", err)
	}
}

// Revert replaces the replica with a reloaded one, so the replaced replica
// must not keep files of the directory open either.
func TestRevertReleasesReplacedReplica(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "replica")
	r, err := New(context.Background(), 3*b, b, dir, nil, false, false, 250, 0, false, false, types.ReplicaStateInitial, 3*b, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Snapshot("000", true, getNow(), nil); err != nil {
		t.Fatal(err)
	}
	reverted, err := r.Revert("volume-snap-000.img", getNow())
	if err != nil {
		t.Fatal(err)
	}
	if err := reverted.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatalf("removing the directory of the closed reverted replica: %v", err)
	}
}

// Reload replaces the replica, so the replaced replica releases its files as
// soon as the new one has opened them, whether or not its caller closes it.
func TestReloadReleasesReplacedReplica(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "replica")
	r, err := New(context.Background(), 3*b, b, dir, nil, false, false, 250, 0, false, false, types.ReplicaStateInitial, 3*b, "")
	if err != nil {
		t.Fatal(err)
	}
	reloaded, err := r.Reload()
	if err != nil {
		t.Fatal(err)
	}
	for i, f := range r.volume.files {
		if f != nil && !r.isBackingFile(i) {
			t.Errorf("the replaced replica still holds layer %d open", i)
		}
	}
	if r.revisionFile != nil {
		t.Error("the replaced replica still holds the revision counter open")
	}
	if err := r.Close(); err != nil {
		t.Fatalf("closing the replaced replica: %v", err)
	}
	if err := reloaded.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatalf("removing the directory: %v", err)
	}
}
