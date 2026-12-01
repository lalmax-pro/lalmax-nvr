// nvr-update-release creates the versioned manifests and bundles published by CI.
package main

import (
	"context"
	"crypto/ed25519"
	"debug/buildinfo"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
	"github.com/lalmax-pro/lalmax-nvr/internal/upgrade"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	flags := flag.NewFlagSet("nvr-update-release", flag.ContinueOnError)
	tag := flags.String("tag", "", "release tag")
	commit := flags.String("commit", "", "full Git commit SHA")
	minimum := flags.String("minimum-source", "", "minimum compatible source version")
	notesPath := flags.String("notes", "", "plain-text release notes file")
	out := flags.String("out", "", "new output directory")
	verify := flags.String("verify", "", "directory containing published update assets to verify")
	verifyDownloads := flags.String("verify-downloads", "", "directory containing the signed manifest for both public bundle downloads")
	verifyAdvertisement := flags.String("verify-advertisement", "", "directory containing the signed manifest for the public release lookup")
	archiveDir := flags.String("archive-dir", "", "directory containing the matching Linux release archives")
	checkArchives := flags.Bool("check-archives", false, "verify the Linux release archives without a signing seed")
	checkPublicKeys := flags.Bool("check-public-keys", false, "validate the configured bootstrap trust roots")
	amd64 := flags.String("amd64", "", "Linux amd64 NVR binary")
	arm64 := flags.String("arm64", "", "Linux arm64 NVR binary")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	configuredKeys := os.Getenv("NVR_UPDATE_PUBLIC_KEYS")
	if *checkPublicKeys && strings.ContainsAny(configuredKeys, " \t\r\n") {
		return errors.New("NVR_UPDATE_PUBLIC_KEYS must contain comma-separated Ed25519 public keys without whitespace")
	}
	publicKeys, err := upgrade.ParsePublicKeys(configuredKeys)
	if err != nil {
		return err
	}
	if *checkPublicKeys {
		if flags.NFlag() != 1 || flags.NArg() != 0 {
			return errors.New("provide only -check-public-keys when validating bootstrap trust roots")
		}
		if len(publicKeys) == 0 {
			return errors.New("NVR_UPDATE_PUBLIC_KEYS must contain at least one Ed25519 public key")
		}
		return nil
	}
	paths := map[string]string{"amd64": *amd64, "arm64": *arm64}
	if *checkArchives {
		if *tag == "" || *commit == "" || *amd64 == "" || *arm64 == "" || *archiveDir == "" ||
			*verify != "" || *verifyDownloads != "" || *verifyAdvertisement != "" || *out != "" ||
			*notesPath != "" || *minimum != "" || flags.NArg() != 0 {
			return errors.New("provide -check-archives with -tag, -commit, -amd64, -arm64 and -archive-dir")
		}
		_, err := inspectReleaseArtifacts(paths, *archiveDir, *tag, *commit, configuredKeys)
		return err
	}
	if *verifyDownloads != "" || *verifyAdvertisement != "" {
		if *tag == "" || *commit == "" || *archiveDir != "" || *verify != "" || *out != "" ||
			*amd64 != "" || *arm64 != "" || *notesPath != "" || *minimum != "" || flags.NArg() != 0 ||
			(*verifyDownloads != "" && *verifyAdvertisement != "") {
			return errors.New("provide either -verify-downloads or -verify-advertisement with -tag and -commit")
		}
		dir, verifyRemote := *verifyDownloads, upgrade.VerifyPublicBundleDownloads
		if *verifyAdvertisement != "" {
			dir, verifyRemote = *verifyAdvertisement, upgrade.VerifyPublicAdvertisement
		}
		signed, err := readSignedManifestFile(dir)
		if err != nil {
			return err
		}
		return verifyRemote(context.Background(), signed, publicKeys, *tag, *commit)
	}
	if *verify != "" {
		if *out != "" || *amd64 != "" || *arm64 != "" || *notesPath != "" || *minimum != "" {
			return errors.New("provide -verify, -tag and -commit, with optional -archive-dir, when verifying assets")
		}
		return verifyAssets(*verify, *tag, *commit, publicKeys, *archiveDir)
	}
	if *out == "" || *amd64 == "" || *arm64 == "" {
		return errors.New("provide -out, -amd64 and -arm64")
	}

	seed, err := base64.StdEncoding.Strict().DecodeString(os.Getenv("NVR_UPDATE_SIGNING_SEED"))
	if err != nil || len(seed) != ed25519.SeedSize {
		return errors.New("NVR_UPDATE_SIGNING_SEED must contain a base64 Ed25519 seed")
	}
	privateKey := ed25519.NewKeyFromSeed(seed)
	notes := ""
	if *notesPath != "" {
		data, err := os.ReadFile(*notesPath)
		if err != nil {
			return err
		}
		notes = strings.ToValidUTF8(string(data), "�")
		if len(notes) > 24<<10 {
			n := 24 << 10
			for !utf8.RuneStart(notes[n]) {
				n--
			}
			notes = notes[:n]
		}
	}
	channel := "stable"
	if strings.Contains(*tag, "-") {
		channel = "prerelease"
	}
	manifest := upgrade.Manifest{
		Format: upgrade.Format, Tag: *tag, Commit: *commit, Channel: channel,
		Notes: notes, MinimumSource: *minimum, MinimumUpdater: upgrade.UpdaterProtocol,
		SourceSchema: storage.CurrentSchemaVersion, TargetSchema: storage.CurrentSchemaVersion,
	}
	manifest.Artifacts, err = inspectReleaseArtifacts(paths, *archiveDir, *tag, *commit, configuredKeys)
	if err != nil {
		return err
	}
	signed, err := signReleaseManifest(manifest, privateKey)
	if err != nil {
		return err
	}
	if _, err := upgrade.VerifyManifest(signed, publicKeys); err != nil {
		return errors.New("signing seed must match a trusted key in NVR_UPDATE_PUBLIC_KEYS")
	}
	if err := os.Mkdir(*out, 0755); err != nil {
		return err
	}
	for _, artifact := range manifest.Artifacts {
		output := filepath.Join(*out, upgrade.BundleAsset(artifact.Arch))
		if err := writeBundle(output, paths[artifact.Arch], signed, artifact.Size); err != nil {
			return err
		}
		if _, err := verifyBundle(output, signed, artifact, nil); err != nil {
			return fmt.Errorf("verify %s bundle: %w", artifact.Arch, err)
		}
	}
	return os.WriteFile(filepath.Join(*out, upgrade.ManifestAsset), signed, 0644)
}

func inspectReleaseArtifacts(paths map[string]string, archiveDir, tag, commit, publicKeys string) ([]upgrade.Artifact, error) {
	var artifacts []upgrade.Artifact
	for _, arch := range []string{"amd64", "arm64"} {
		artifact, err := inspectReleaseArtifact(paths[arch], arch, tag, commit, publicKeys)
		if err != nil {
			return nil, fmt.Errorf("%s release binary: %w", arch, err)
		}
		if archiveDir != "" {
			if err := verifyReleaseArchive(archiveDir, artifact, commit, publicKeys); err != nil {
				return nil, fmt.Errorf("%s release archive: %w", arch, err)
			}
		}
		artifacts = append(artifacts, artifact)
	}
	return artifacts, nil
}

func inspectReleaseArtifact(path, arch, tag, commit, publicKeys string) (upgrade.Artifact, error) {
	binary, err := os.Open(path)
	if err != nil {
		return upgrade.Artifact{}, err
	}
	defer binary.Close()
	build, err := inspectReleaseBinary(binary, arch, tag, commit)
	if err != nil {
		return upgrade.Artifact{}, err
	}
	if build.publicKeys != publicKeys {
		return upgrade.Artifact{}, errors.New("release binary does not embed the configured release trust roots")
	}
	size, digest, err := upgrade.BinaryDigest(binary, arch)
	if err != nil {
		return upgrade.Artifact{}, err
	}
	return upgrade.Artifact{
		OS: "linux", Arch: arch, Variant: build.variant, Size: size, SHA256: digest,
		URL: upgrade.ReleaseURL(tag, upgrade.BundleAsset(arch)),
	}, nil
}

func signReleaseManifest(manifest upgrade.Manifest, key ed25519.PrivateKey) ([]byte, error) {
	manifest.Artifacts = slices.Clone(manifest.Artifacts)
	for i := range manifest.Artifacts {
		manifest.Artifacts[i].BundleSize = 0
	}
	// Adding package sizes can change the manifest length until the decimal
	// widths stabilize. The first encoding omits the size fields.
	for range 5 {
		signed, err := upgrade.SignManifest(manifest, key)
		if err != nil {
			return nil, err
		}
		complete := true
		for i := range manifest.Artifacts {
			artifact := &manifest.Artifacts[i]
			size := upgrade.BundleByteSize(len(signed), artifact.Size)
			complete = complete && artifact.BundleSize == size
			artifact.BundleSize = size
		}
		if complete {
			return signed, nil
		}
	}
	return nil, errors.New("could not resolve signed update bundle lengths")
}

const releasePublicKeySymbol = "github.com/lalmax-pro/lalmax-nvr/internal/upgrade.releasePublicKeys"

type releaseBinaryBuild struct {
	variant    string
	publicKeys string
}

func inspectReleaseBinary(binary io.ReaderAt, arch, tag, commit string) (releaseBinaryBuild, error) {
	info, err := buildinfo.Read(binary)
	if err != nil {
		return releaseBinaryBuild{}, fmt.Errorf("read Go build settings: %w", err)
	}
	return verifyReleaseBuild(info, arch, tag, commit)
}

func verifyReleaseBuild(info *buildinfo.BuildInfo, arch, tag, commit string) (releaseBinaryBuild, error) {
	if info.Path != "github.com/lalmax-pro/lalmax-nvr/cmd/lalmax-nvr" {
		return releaseBinaryBuild{}, errors.New("expected a build of the NVR command")
	}
	settings, err := linuxReleaseBuildSettings(info, arch)
	if err != nil {
		return releaseBinaryBuild{}, err
	}
	bindings, err := releaseLinkerBindings(settings["-ldflags"])
	if err != nil {
		return releaseBinaryBuild{}, err
	}
	if bindings["main.appVersion"] != tag || bindings["main.commitHash"] != commit ||
		(settings["vcs.revision"] != "" && settings["vcs.revision"] != commit) {
		return releaseBinaryBuild{}, errors.New("build version or commit does not match the release")
	}
	keys, err := upgrade.ParsePublicKeys(bindings[releasePublicKeySymbol])
	if err != nil || len(keys) == 0 {
		return releaseBinaryBuild{}, errors.New("build does not embed valid release trust roots")
	}
	return releaseBinaryBuild{variant: upgrade.BaselineVariant(arch), publicKeys: bindings[releasePublicKeySymbol]}, nil
}

func linuxReleaseBuildSettings(info *buildinfo.BuildInfo, arch string) (map[string]string, error) {
	settingName := "GO" + strings.ToUpper(arch)
	settings := make(map[string]string, len(info.Settings))
	for _, s := range info.Settings {
		settings[s.Key] = s.Value
	}
	variant := upgrade.BaselineVariant(arch)
	if variant == "" || settings["GOOS"] != "linux" || settings["GOARCH"] != arch || settings[settingName] != variant {
		return nil, fmt.Errorf("Go build settings must target Linux %s with %s=%s", arch, settingName, variant)
	}
	return settings, nil
}

func releaseLinkerBindings(flags string) (map[string]string, error) {
	bindings := make(map[string]string)
	args := strings.Fields(flags)
	for i := 0; i < len(args); i++ {
		arg, joined := strings.CutPrefix(args[i], "-X=")
		if !joined {
			if args[i] != "-X" {
				continue
			}
			i++
			if i == len(args) {
				return nil, errors.New("missing build linker assignment")
			}
			arg = args[i]
		}
		symbol, value, ok := strings.Cut(strings.Trim(arg, "'\""), "=")
		if !ok || symbol == "" {
			return nil, errors.New("invalid build linker assignment")
		}
		if _, duplicate := bindings[symbol]; duplicate {
			return nil, errors.New("ambiguous build linker assignments")
		}
		bindings[symbol] = value
	}
	return bindings, nil
}

func writeBundle(outputPath, inputPath string, signed []byte, size int64) error {
	input, err := os.Open(inputPath)
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := os.OpenFile(outputPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return err
	}
	err = upgrade.WriteBundle(output, signed, io.LimitReader(input, size+1))
	return errors.Join(err, output.Close())
}
