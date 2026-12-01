package main

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/lalmax-pro/lalmax-nvr/internal/upgrade"
)

func readSignedManifestFile(dir string) ([]byte, error) {
	file, err := os.Open(filepath.Join(dir, upgrade.ManifestAsset))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(io.LimitReader(file, upgrade.MaxManifestSize+1))
}

func verifyAssets(dir, tag, commit string, keys []ed25519.PublicKey, archiveDir string) error {
	signed, err := readSignedManifestFile(dir)
	if err != nil {
		return err
	}
	manifest, err := upgrade.VerifyManifest(signed, keys)
	if err != nil {
		return err
	}
	if manifest.Tag != tag || manifest.Commit != commit {
		return errors.New("signed manifest does not match the release tag and commit")
	}
	var publishedIdentity *upgrade.Manifest
	if archiveDir != "" {
		publishedIdentity = &manifest
	}
	for _, artifact := range manifest.Artifacts {
		if artifact.Variant == "" {
			return fmt.Errorf("published Linux %s artifact has no CPU variant", artifact.Arch)
		}
		if artifact.BundleSize == 0 {
			return fmt.Errorf("published Linux %s artifact has no signed bundle size", artifact.Arch)
		}
		name := upgrade.BundleAsset(artifact.Arch)
		build, err := verifyBundle(filepath.Join(dir, name), signed, artifact, publishedIdentity)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if archiveDir != "" {
			if err := verifyReleaseArchive(archiveDir, artifact, manifest.Commit, build.publicKeys); err != nil {
				return err
			}
		}
	}
	return nil
}

func verifyBundle(path string, signed []byte, artifact upgrade.Artifact, identity *upgrade.Manifest) (releaseBinaryBuild, error) {
	bundle, err := os.Open(path)
	if err != nil {
		return releaseBinaryBuild{}, err
	}
	defer bundle.Close()
	manifest, err := upgrade.ReadBundleManifest(bundle)
	if err != nil {
		return releaseBinaryBuild{}, err
	}
	if !bytes.Equal(signed, manifest) {
		return releaseBinaryBuild{}, errors.New("bundle does not contain the published signed manifest")
	}
	size, digest, err := upgrade.BinaryDigest(bundle, artifact.Arch)
	if err != nil {
		return releaseBinaryBuild{}, err
	}
	if size != artifact.Size || digest != artifact.SHA256 {
		return releaseBinaryBuild{}, errors.New("bundled executable length or SHA-256 differs from the signed manifest")
	}
	if identity != nil {
		binary := io.NewSectionReader(bundle, upgrade.BundleByteSize(len(signed), 0), artifact.Size)
		build, err := inspectReleaseBinary(binary, artifact.Arch, identity.Tag, identity.Commit)
		if err != nil {
			return releaseBinaryBuild{}, err
		}
		keys, err := upgrade.ParsePublicKeys(build.publicKeys)
		if err != nil {
			return releaseBinaryBuild{}, err
		}
		if _, err := upgrade.VerifyManifest(signed, keys); err != nil {
			return releaseBinaryBuild{}, errors.New("bundled NVR does not trust its release signature")
		}
		return build, nil
	}
	return releaseBinaryBuild{}, nil
}
