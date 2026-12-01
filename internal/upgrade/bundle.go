package upgrade

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"net"
)

const (
	bundleMagic      = "NVRUPD1\n"
	bundleHeaderSize = len(bundleMagic) + 4
	elfHeaderSize    = 64
)

var errUpdateTimeout = errors.New("update data transfer timed out")

func updateReadError(err error, fallback string) error {
	var networkError net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &networkError) && networkError.Timeout()) {
		return errUpdateTimeout
	}
	return errors.New(fallback)
}

// A bundle consists of a fixed header, the signed manifest and exactly one
// executable. It has no archive names, links or decompression step.
func WriteBundle(w io.Writer, manifest []byte, executable io.Reader) error {
	if len(manifest) == 0 || len(manifest) > MaxManifestSize {
		return errors.New("invalid manifest size")
	}
	var header [bundleHeaderSize]byte
	copy(header[:], bundleMagic)
	binary.BigEndian.PutUint32(header[len(bundleMagic):], uint32(len(manifest)))
	if _, err := w.Write(header[:]); err != nil {
		return err
	}
	if _, err := w.Write(manifest); err != nil {
		return err
	}
	_, err := io.Copy(w, executable)
	return err
}

func readManifest(r io.Reader) ([]byte, error) {
	var header [bundleHeaderSize]byte
	if _, err := io.ReadFull(r, header[:]); err != nil || string(header[:len(bundleMagic)]) != bundleMagic {
		return nil, updateReadError(err, "invalid or truncated update header")
	}
	size := binary.BigEndian.Uint32(header[len(bundleMagic):])
	if size == 0 || size > MaxManifestSize {
		return nil, errors.New("invalid manifest size")
	}
	signed := make([]byte, size)
	if _, err := io.ReadFull(r, signed); err != nil {
		return nil, updateReadError(err, "truncated signed manifest")
	}
	return signed, nil
}

// ReadBundleManifest leaves r positioned at the first byte of the executable.
// Callers must verify the returned envelope and the following executable.
func ReadBundleManifest(r io.Reader) ([]byte, error) {
	return readManifest(r)
}

func BinaryDigest(binaryFile io.Reader, arch string) (int64, string, error) {
	var header [elfHeaderSize]byte
	if _, err := io.ReadFull(binaryFile, header[:]); err != nil || !matchesELF(header[:], arch) {
		return 0, "", updateReadError(err, "executable does not match the Linux architecture")
	}
	hash := sha256.New()
	hash.Write(header[:])
	n, err := io.Copy(hash, io.LimitReader(binaryFile, MaxBinarySize-elfHeaderSize+1))
	if err != nil {
		return 0, "", updateReadError(err, "could not read executable")
	}
	n += elfHeaderSize
	if n > MaxBinarySize {
		return 0, "", errors.New("executable exceeds update size limit")
	}
	return n, hex.EncodeToString(hash.Sum(nil)), nil
}

func matchesELF(header []byte, arch string) bool {
	// ELF class 64-bit, little-endian, ELF v1. Linux static executables
	// may use either the System V or Linux ABI field.
	if !bytes.Equal(header[:7], []byte{0x7f, 'E', 'L', 'F', 2, 1, 1}) ||
		(header[7] != 0 && header[7] != 3) {
		return false
	}
	kind := binary.LittleEndian.Uint16(header[16:18])
	machine := binary.LittleEndian.Uint16(header[18:20])
	return (kind == 2 || kind == 3) && ((arch == "amd64" && machine == 62) || (arch == "arm64" && machine == 183))
}
