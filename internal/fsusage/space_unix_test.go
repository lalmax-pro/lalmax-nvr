//go:build linux || darwin

package fsusage

import (
	"os"
	"testing"
)

func TestMeasureDirectoryByPathAndDescriptor(t *testing.T) {
	path := t.TempDir()
	dir, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	byPath, err := MeasurePath(path)
	if err != nil {
		t.Fatal(err)
	}
	byFile, err := MeasureFile(dir)
	if err != nil {
		t.Fatal(err)
	}
	if byPath.Pool != byFile.Pool || byPath.Total != byFile.Total || byPath.BlockSize != byFile.BlockSize {
		t.Fatalf("filesystem measurements differ: %+v, %+v", byPath, byFile)
	}
	if byPath.BlockSize == 0 || byPath.Total == 0 || byPath.ReadOnly {
		t.Fatalf("invalid temporary directory filesystem measurement: %+v", byPath)
	}
}
