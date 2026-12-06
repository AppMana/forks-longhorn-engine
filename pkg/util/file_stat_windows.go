package util

import (
	"fmt"
	"os"
	"unsafe"

	"github.com/sirupsen/logrus"
	"golang.org/x/sys/windows"

	"github.com/longhorn/sparse-tools/sparse"
)

type fileStandardInfo struct {
	AllocationSize int64
	EndOfFile      int64
	NumberOfLinks  uint32
	DeletePending  byte
	Directory      byte
	Padding        [2]byte
}

func DuplicateDevice(src, dest string) error {
	return fmt.Errorf("block device duplication is not supported on Windows: %s to %s", src, dest)
}

// getFileAllocationSize returns the bytes allocated to a file. For a sparse
// file that is the sum of its allocated ranges: they include data still in
// the cache, as st_blocks does on Linux, while FileStandardInfo.AllocationSize
// counts only data the cache has flushed.
func getFileAllocationSize(path string) (int64, error) {
	file, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	info := fileStandardInfo{}
	if err := windows.GetFileInformationByHandleEx(
		windows.Handle(file.Fd()), windows.FileStandardInfo,
		(*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)),
	); err != nil {
		return 0, err
	}
	var basic windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &basic); err != nil {
		return 0, err
	}
	if basic.FileAttributes&windows.FILE_ATTRIBUTE_SPARSE_FILE == 0 {
		return info.AllocationSize, nil
	}
	return allocatedRangesSize(sparse.NewFiemapFile(file), uint64(info.EndOfFile))
}

func allocatedRangesSize(file *sparse.FiemapFile, end uint64) (int64, error) {
	total := int64(0)
	for start := uint64(0); start < end; {
		_, extents, errno := file.FiemapRegion(1024, start, end-start)
		if errno != 0 {
			return 0, errno
		}
		if len(extents) == 0 {
			break
		}
		for _, e := range extents {
			total += int64(e.Length)
		}
		last := extents[len(extents)-1]
		if last.Flags&sparse.FIEMAP_EXTENT_LAST != 0 {
			break
		}
		start = last.Logical + last.Length
	}
	return total, nil
}

func GetFileActualSize(path string) int64 {
	size, err := getFileAllocationSize(path)
	if err != nil {
		logrus.WithError(err).Errorf("Failed to get size of file %v", path)
		return -1
	}
	return size
}

func GetHeadFileModifyTimeAndSize(path string) (int64, int64, error) {
	fileInfo, err := os.Stat(path)
	if err != nil {
		return 0, 0, err
	}
	size, err := getFileAllocationSize(path)
	if err != nil {
		return 0, 0, err
	}
	return int64(fileInfo.ModTime().Nanosecond()), size, nil
}
