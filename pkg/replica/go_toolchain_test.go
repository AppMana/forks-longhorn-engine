package replica

import (
	"fmt"
	"regexp"
	"strconv"
	"testing"
)

// posixRemoveAllMinor is the first Go 1.x release whose os.RemoveAll deletes
// with FILE_DISPOSITION_POSIX_SEMANTICS on Windows. Earlier releases call
// DeleteFileW, which leaves the name in place while another handle is open,
// so hardlinkDisk and rmDisk could not reuse the name of an image the replica
// still holds open.
const posixRemoveAllMinor = 25

var goReleaseVersion = regexp.MustCompile(`^go1\.(\d+)(?:\.\d+|rc\d+)?$`)

// goVersionAtLeast reports whether a release version string such as
// runtime.Version()'s "go1.26.6" is go1.<minor> or later.
func goVersionAtLeast(version string, minor int) (bool, error) {
	m := goReleaseVersion.FindStringSubmatch(version)
	if m == nil {
		return false, fmt.Errorf("%q is not a Go 1.x release version", version)
	}
	got, err := strconv.Atoi(m[1])
	if err != nil {
		return false, err
	}
	return got >= minor, nil
}

func TestGoVersionAtLeast(t *testing.T) {
	for _, c := range []struct {
		version string
		want    bool
	}{
		{"go1.24.8", false},
		{"go1.24.13", false},
		{"go1.25.0", true},
		{"go1.25rc1", true},
		{"go1.26.6", true},
		{"go1.27", true},
	} {
		got, err := goVersionAtLeast(c.version, posixRemoveAllMinor)
		if err != nil || got != c.want {
			t.Errorf("goVersionAtLeast(%q, %d) = %v, %v; want %v", c.version, posixRemoveAllMinor, got, err, c.want)
		}
	}
	for _, version := range []string{"devel go1.27-abcdef", "go2.0", ""} {
		if _, err := goVersionAtLeast(version, posixRemoveAllMinor); err == nil {
			t.Errorf("goVersionAtLeast(%q) accepted a version it cannot order", version)
		}
	}
}
