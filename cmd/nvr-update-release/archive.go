package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"debug/buildinfo"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/lalmax-pro/lalmax-nvr/internal/upgrade"
)

func verifyReleaseArchive(dir string, artifact upgrade.Artifact, commit, publicKeys string) error {
	if artifact.OS != "linux" || upgrade.BaselineVariant(artifact.Arch) == "" {
		return errors.New("unsupported Linux release archive")
	}
	name := "lalmax-nvr-linux-" + artifact.Arch
	file, err := os.Open(filepath.Join(dir, name+".tar.gz"))
	if err != nil {
		return err
	}
	defer file.Close()
	compressed, err := gzip.NewReader(file)
	if err != nil {
		return fmt.Errorf("open release archive gzip: %w", err)
	}
	defer compressed.Close()

	reader := tar.NewReader(compressed)
	releaseDir := name + "-release"
	executable := releaseDir + "/" + name
	otaDir := releaseDir + "/ota"
	updater := otaDir + "/lalmax-nvr-updater"
	required := []string{
		executable,
		updater,
		releaseDir + "/config.example.yaml",
		otaDir + "/README.md",
		otaDir + "/updater.json",
		otaDir + "/lalmax-nvr.service",
		otaDir + "/lalmax-nvr-updater.service",
		otaDir + "/lalmax-nvr-updater-recover.service",
		otaDir + "/lalmax-nvr-updater.conf",
	}
	found := make(map[string]bool, len(required))
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("read release archive: %w", err)
		}
		member := path.Clean(strings.TrimLeft(header.Name, "/"))
		if (member == releaseDir || member == otaDir) && header.Typeflag != tar.TypeDir {
			return fmt.Errorf("release archive member %q is not a directory", member)
		}
		if !slices.Contains(required, member) {
			continue
		}
		if header.Name != member || header.Typeflag != tar.TypeReg || header.Size <= 0 {
			return fmt.Errorf("release archive must contain a nonempty regular file at %q", member)
		}
		if found[member] {
			return fmt.Errorf("duplicate release archive member %q", member)
		}
		switch member {
		case executable:
			if header.Size != artifact.Size {
				return errors.New("release archive executable length differs from the signed manifest")
			}
			size, digest, err := upgrade.BinaryDigest(reader, artifact.Arch)
			if err != nil {
				return fmt.Errorf("read release archive executable: %w", err)
			}
			if size != artifact.Size || digest != artifact.SHA256 {
				return errors.New("release archive executable length or SHA-256 differs from the signed manifest")
			}
		case updater:
			if err := verifyArchiveUpdater(reader, header.Size, artifact.Arch, commit, publicKeys); err != nil {
				return fmt.Errorf("verify release archive updater: %w", err)
			}
		}
		found[member] = true
	}
	if err := verifyArchivePadding(compressed); err != nil {
		return err
	}
	for _, member := range required {
		if !found[member] {
			return fmt.Errorf("release archive is missing required file %q", member)
		}
	}
	return nil
}

func verifyArchiveUpdater(reader io.Reader, size int64, arch, commit, publicKeys string) error {
	if size > upgrade.MaxBinarySize {
		return errors.New("release archive updater exceeds the supported executable size")
	}
	data, err := io.ReadAll(io.LimitReader(reader, size))
	if err != nil {
		return err
	}
	binary := bytes.NewReader(data)
	if _, _, err := upgrade.BinaryDigest(binary, arch); err != nil {
		return err
	}
	info, err := buildinfo.Read(binary)
	if err != nil {
		return fmt.Errorf("read updater Go build settings: %w", err)
	}
	return verifyArchiveUpdaterBuild(info, arch, commit, publicKeys)
}

func verifyArchiveUpdaterBuild(info *buildinfo.BuildInfo, arch, commit, publicKeys string) error {
	if info.Path != "github.com/lalmax-pro/lalmax-nvr/cmd/lalmax-nvr-updater" {
		return errors.New("expected a build of the independent updater command")
	}
	settings, err := linuxReleaseBuildSettings(info, arch)
	if err != nil {
		return err
	}
	if commit == "" || settings["vcs.revision"] != commit {
		return errors.New("updater build commit does not match the release")
	}
	bindings, err := releaseLinkerBindings(settings["-ldflags"])
	if err != nil {
		return err
	}
	if publicKeys == "" || bindings[releasePublicKeySymbol] != publicKeys {
		return errors.New("updater trust roots do not match the archived NVR")
	}
	return nil
}

func verifyArchivePadding(reader io.Reader) error {
	// The tar reader stops at the end marker. Read gzip to EOF to validate
	// its checksum and reject further tar members hidden after that marker.
	var block [4096]byte
	for {
		n, err := reader.Read(block[:])
		if bytes.Count(block[:n], []byte{0}) != n {
			return errors.New("unexpected data after the release tar archive")
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("finish release archive gzip: %w", err)
		}
	}
}
