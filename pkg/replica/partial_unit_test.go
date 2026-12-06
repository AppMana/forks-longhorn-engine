package replica

import (
	"context"
	"os"

	. "gopkg.in/check.v1"

	"github.com/longhorn/longhorn-engine/pkg/types"
)

// Windows volumes allocate sparse files in units larger than a block: 64 KiB
// on NTFS and on ReFS with 64 KiB clusters. A block written to the head must
// not make the head claim the other blocks of its unit, which belong to the
// snapshots below, before or after a reload.

const unitBlocks = 16

func (s *TestSuite) partialUnitReplica(c *C) (*Replica, string, []byte) {
	dir, err := os.MkdirTemp("", "replica")
	c.Assert(err, IsNil)
	r, err := New(context.Background(), 2*unitBlocks*b, b, dir, nil, false, false, 250, 0, false, false, types.ReplicaStateInitial, 2*unitBlocks*b, "")
	c.Assert(err, IsNil)
	parent := make([]byte, 2*unitBlocks*b)
	fill(parent, 7)
	_, err = r.WriteAt(parent, 0)
	c.Assert(err, IsNil)
	c.Assert(r.Snapshot("000", true, getNow(), nil), IsNil)
	return r, dir, parent
}

func (s *TestSuite) assertPartialUnitView(c *C, r *Replica, want []byte, location []byte) {
	got := make([]byte, len(want))
	_, err := r.ReadAt(got, 0)
	c.Assert(err, IsNil)
	byteEquals(c, got, want)
	byteEquals(c, r.volume.location, location)
}

func (s *TestSuite) testPartialUnitWrite(c *C, value byte) {
	r, dir, want := s.partialUnitReplica(c)
	defer func() {
		c.Assert(os.RemoveAll(dir), IsNil)
	}()
	block := make([]byte, b)
	fill(block, value)
	_, err := r.WriteAt(block, 3*b)
	c.Assert(err, IsNil)
	_, err = r.WriteAt(block, (unitBlocks+unitBlocks-1)*b)
	c.Assert(err, IsNil)
	copy(want[3*b:], block)
	copy(want[(2*unitBlocks-1)*b:], block)

	location := make([]byte, 2*unitBlocks)
	for i := range location {
		location[i] = 1
	}
	location[3] = 2
	location[2*unitBlocks-1] = 2
	s.assertPartialUnitView(c, r, want, location)

	reloaded, err := r.Reload()
	c.Assert(err, IsNil)
	c.Assert(r.Close(), IsNil)
	r = reloaded
	defer func() {
		c.Assert(r.Close(), IsNil)
	}()
	s.assertPartialUnitView(c, r, want, location)
}

func (s *TestSuite) TestPartialUnitWriteOverParent(c *C) {
	s.testPartialUnitWrite(c, 9)
}

// Zeros written over a snapshot's data are the head's data, as on Linux,
// not a hole that shows the snapshot.
func (s *TestSuite) TestZeroWriteOverParent(c *C) {
	s.testPartialUnitWrite(c, 0)
}

// Unmapping a block of the head punches exactly that block. As upstream on
// Linux, the head keeps the block in its location map until a reload, so it
// reads zeros; after a reload the block reads through to the snapshot. The
// rest of the unit stays the head's.
func (s *TestSuite) TestPartialUnitUnmapOverParent(c *C) {
	r, dir, want := s.partialUnitReplica(c)
	defer func() {
		c.Assert(os.RemoveAll(dir), IsNil)
	}()
	head := make([]byte, unitBlocks*b)
	fill(head, 9)
	_, err := r.WriteAt(head, 0)
	c.Assert(err, IsNil)
	copy(want, head)
	unmapped, err := r.UnmapAt(b, 3*b)
	c.Assert(err, IsNil)
	c.Assert(unmapped, Equals, b)

	location := make([]byte, 2*unitBlocks)
	for i := range location {
		location[i] = 1
		if i < unitBlocks {
			location[i] = 2
		}
	}
	beforeReload := append([]byte(nil), want...)
	copy(beforeReload[3*b:4*b], make([]byte, b))
	s.assertPartialUnitView(c, r, beforeReload, location)

	reloaded, err := r.Reload()
	c.Assert(err, IsNil)
	c.Assert(r.Close(), IsNil)
	r = reloaded
	defer func() {
		c.Assert(r.Close(), IsNil)
	}()
	afterReload := append([]byte(nil), want...)
	fill(afterReload[3*b:4*b], 7)
	location[3] = 1
	s.assertPartialUnitView(c, r, afterReload, location)
}
