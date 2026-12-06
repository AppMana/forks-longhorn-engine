package replica

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/longhorn/sparse-tools/sparse"

	"github.com/longhorn/longhorn-engine/pkg/types"
)

const fsctlQueryAllocatedRanges = 0x000940cf

type allocatedExtent struct {
	Logical uint64
	Length  uint64
}

type fiemapDisk interface {
	GetFieMap() *sparse.FiemapFile
}

// queryAllocatedExtents returns a layer's 4 KiB blocks from its allocation
// map, the Windows counterpart of FIEMAP on a layer. The volume's own
// allocated ranges come in units of up to 64 KiB and are not the layer's.
func queryAllocatedExtents(disk types.DiffDisk, start, length uint64, maxExtents uint32) ([]allocatedExtent, bool, error) {
	f, ok := disk.(fiemapDisk)
	if !ok {
		return nil, false, fmt.Errorf("layer %T has no allocation map", disk)
	}
	_, extents, errno := f.GetFieMap().FiemapRegion(maxExtents, start, length)
	if errno != 0 {
		return nil, false, errno
	}
	result := make([]allocatedExtent, 0, len(extents))
	for _, e := range extents {
		result = append(result, allocatedExtent{Logical: e.Logical, Length: e.Length})
	}
	more := len(extents) == int(maxExtents) && extents[len(extents)-1].Flags&sparse.FIEMAP_EXTENT_LAST == 0
	return result, more, nil
}

// extentQueriesSupported checks that the volume holding a replica answers
// FSCTL_QUERY_ALLOCATED_RANGES, which allocation maps and the allocation
// probe rely on.
func extentQueriesSupported(fd uintptr, size uint64) error {
	type rangeBuffer struct{ FileOffset, Length int64 }
	input := rangeBuffer{0, int64(size)}
	var output [1]rangeBuffer
	var returned uint32
	err := windows.DeviceIoControl(windows.Handle(fd), fsctlQueryAllocatedRanges,
		(*byte)(unsafe.Pointer(&input)), uint32(unsafe.Sizeof(input)),
		(*byte)(unsafe.Pointer(&output[0])), uint32(unsafe.Sizeof(output)), &returned, nil)
	if err == windows.ERROR_MORE_DATA {
		return nil
	}
	return err
}
