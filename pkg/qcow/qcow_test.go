package qcow

import (
	"bytes"
	"crypto/sha256"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

func buildPatternRawImage(t *testing.T, path string, virtualSize int64) []byte {
	t.Helper()
	expected := make([]byte, virtualSize)
	rng := rand.New(rand.NewSource(42))

	// Populate scattered non-zero regions (leaving sparse zero clusters in between).
	writeRegion := func(off, length int64, seed byte) {
		for i := int64(0); i < length && off+i < virtualSize; i++ {
			expected[off+i] = byte((int(seed) + int(i*17) + rng.Intn(251)) & 0xff)
		}
		// Guarantee at least one non-zero byte in the region.
		if off < virtualSize {
			expected[off] = seed | 1
		}
	}

	writeRegion(0, 12*1024, 0x11)          // cluster 0 partial
	writeRegion(65536+4096, 8192, 0x22)    // cluster 1 middle subclusters
	writeRegion(3*65536, 65536, 0x33)      // cluster 3 full
	writeRegion(5*65536+512, 70000, 0x44)  // crosses cluster 5 -> 6 boundary
	if virtualSize > 9*65536 {
		writeRegion(virtualSize-9000, 9000, 0x55) // tail cluster
	}

	if err := os.WriteFile(path, expected, 0644); err != nil {
		t.Fatal(err)
	}
	return expected
}

func assertQcowReadsMatch(t *testing.T, qcowPath string, expected []byte) {
	t.Helper()
	q, err := Open(qcowPath)
	if err != nil {
		t.Fatalf("Open(%s) failed: %v", qcowPath, err)
	}
	defer func() {
		if err := q.Close(); err != nil {
			t.Fatalf("Close(%s) failed: %v", qcowPath, err)
		}
	}()

	sz, err := q.Size()
	if err != nil {
		t.Fatalf("Size() failed: %v", err)
	}
	if sz != int64(len(expected)) {
		t.Fatalf("Size() = %d, want %d", sz, len(expected))
	}

	// Full read in 4 KiB blocks + unaligned cross-cluster reads + concurrent ReadAt.
	got := make([]byte, len(expected))
	for off := int64(0); off < sz; off += 4096 {
		end := off + 4096
		if end > sz {
			end = sz
		}
		n, readErr := q.ReadAt(got[off:end], off)
		if readErr != nil {
			t.Fatalf("ReadAt(4K, off=%d) err=%v (n=%d)", off, readErr, n)
		}
	}
	if sha256.Sum256(got) != sha256.Sum256(expected) {
		for i := range expected {
			if got[i] != expected[i] {
				t.Fatalf("4K sequential mismatch at byte %d (cluster %d+%d): got 0x%02x, want 0x%02x",
					i, i/65536, i%65536, got[i], expected[i])
			}
		}
	}

	// Cross-cluster unaligned read across cluster 5 -> 6.
	if sz >= 7*65536 {
		unalignedOff := int64(5*65536 + 333)
		unalignedBuf := make([]byte, 75000)
		n, readErr := q.ReadAt(unalignedBuf, unalignedOff)
		if readErr != nil || n != len(unalignedBuf) {
			t.Fatalf("unaligned ReadAt err=%v n=%d", readErr, n)
		}
		if !bytes.Equal(unalignedBuf, expected[unalignedOff:unalignedOff+int64(len(unalignedBuf))]) {
			t.Fatalf("unaligned cross-cluster ReadAt content mismatch")
		}
	}

	// Concurrent ReadAt stress across 8 goroutines.
	var wg sync.WaitGroup
	errCh := make(chan error, 8)
	for g := 0; g < 8; g++ {
		g := g
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := rand.New(rand.NewSource(int64(100 + g)))
			buf := make([]byte, 12288)
			for iter := 0; iter < 40; iter++ {
				maxOff := sz - int64(len(buf))
				if maxOff <= 0 {
					return
				}
				off := r.Int63n(maxOff)
				if _, e := q.ReadAt(buf, off); e != nil {
					errCh <- e
					return
				}
				if !bytes.Equal(buf, expected[off:off+int64(len(buf))]) {
					t.Errorf("concurrent goroutine %d mismatch at offset %d", g, off)
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for e := range errCh {
		t.Fatalf("concurrent ReadAt error: %v", e)
	}
}

func TestPureGoQcowRoundtripAndConversion(t *testing.T) {
	dir := t.TempDir()
	const virtualSize = 10 * 65536 // 640 KiB
	rawSrc := filepath.Join(dir, "src.raw")
	expected := buildPatternRawImage(t, rawSrc, virtualSize)

	// 1. Pure-Go ConvertRawToQcow2 -> Open -> ConvertQcow2ToRaw roundtrip (runs on Linux & Windows without qemu-img).
	pureQcow := filepath.Join(dir, "pure.qcow2")
	if err := ConvertRawToQcow2(rawSrc, pureQcow); err != nil {
		t.Fatalf("ConvertRawToQcow2 failed: %v", err)
	}
	st, err := os.Stat(pureQcow)
	if err != nil {
		t.Fatal(err)
	}
	if st.Size()%512 != 0 {
		t.Fatalf("generated qcow2 size %d is not 512-byte sector aligned", st.Size())
	}
	assertQcowReadsMatch(t, pureQcow, expected)

	rawRoundtrip := filepath.Join(dir, "roundtrip.raw")
	if err := ConvertQcow2ToRaw(pureQcow, rawRoundtrip); err != nil {
		t.Fatalf("ConvertQcow2ToRaw failed: %v", err)
	}
	gotRaw, err := os.ReadFile(rawRoundtrip)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotRaw, expected) {
		t.Fatalf("ConvertQcow2ToRaw output differs from original raw image")
	}

	// 2. If qemu-img is installed on the host, cross-validate both directions against qemu-img!
	if _, lookErr := exec.LookPath("qemu-img"); lookErr == nil {
		// Verify qemu-img check accepts our pure-Go qcow2 with zero errors/leaks.
		if out, err := exec.Command("qemu-img", "check", pureQcow).CombinedOutput(); err != nil {
			t.Fatalf("qemu-img check rejected pure-Go qcow2: %v\n%s", err, string(out))
		}
		qemuRaw := filepath.Join(dir, "qemu-from-pure.raw")
		if out, err := exec.Command("qemu-img", "convert", "-f", "qcow2", "-O", "raw", pureQcow, qemuRaw).CombinedOutput(); err != nil {
			t.Fatalf("qemu-img convert from pure-Go qcow2 failed: %v\n%s", err, string(out))
		}
		qemuRawBytes, err := os.ReadFile(qemuRaw)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(qemuRawBytes, expected) {
			t.Fatalf("qemu-img decoded different bytes from pure-Go qcow2")
		}

		// Verify our pure-Go reader decodes qemu-img v2, v3, zlib-compressed, zstd-compressed, and extended_l2 images!
		variants := []struct {
			name string
			args []string
		}{
			{"v2-compat-0.10", []string{"convert", "-f", "raw", "-O", "qcow2", "-o", "compat=0.10", rawSrc}},
			{"v3-compat-1.1", []string{"convert", "-f", "raw", "-O", "qcow2", "-o", "compat=1.1", rawSrc}},
			{"v3-compressed-zlib", []string{"convert", "-c", "-f", "raw", "-O", "qcow2", "-o", "compression_type=zlib", rawSrc}},
			{"v3-compressed-zstd", []string{"convert", "-c", "-f", "raw", "-O", "qcow2", "-o", "compression_type=zstd", rawSrc}},
			{"v3-extended-l2", []string{"convert", "-f", "raw", "-O", "qcow2", "-o", "extended_l2=on", rawSrc}},
		}
		for _, v := range variants {
			t.Run(v.name, func(t *testing.T) {
				outPath := filepath.Join(dir, v.name+".qcow2")
				args := append(append([]string{}, v.args...), outPath)
				if out, err := exec.Command("qemu-img", args...).CombinedOutput(); err != nil {
					t.Fatalf("qemu-img %v failed: %v\n%s", args, err, string(out))
				}
				assertQcowReadsMatch(t, outPath, expected)
			})
		}
	}
}
