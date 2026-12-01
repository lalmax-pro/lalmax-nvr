// Package upgrade verifies and stages signed NVR releases.
package upgrade

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"

	"golang.org/x/mod/semver"
)

const (
	Format           = 1
	UpdaterProtocol  = 1
	ManifestAsset    = "lalmax-nvr-update.json"
	StagedBundleName = "pending.nvr-update"
	MaxManifestSize  = 128 << 10
	MaxBinarySize    = 256 << 20
	MaxBundleSize    = int64(MaxBinarySize + MaxManifestSize + bundleHeaderSize)
	repository       = "lalmax-pro/lalmax-nvr"
)

// TrustedPublicKeys returns the release trust roots built into this program.
func TrustedPublicKeys() ([]ed25519.PublicKey, error) {
	return ParsePublicKeys(releasePublicKeys)
}

// ValidateCompatibility checks the version and local SQLite schema of the
// source against a manifest previously verified by VerifyManifest.
func ValidateCompatibility(version string, schema int, manifest Manifest) error {
	running, err := normalizeVersion(version)
	if err != nil {
		return errors.New("running version is not a valid release version")
	}
	target, err := normalizeVersion(manifest.Tag)
	if err != nil {
		return err
	}
	minimum, err := normalizeVersion(manifest.MinimumSource)
	if err != nil {
		return err
	}
	switch {
	case semver.Compare(running, target) >= 0:
		return errors.New("target must be newer than the running version")
	case semver.Compare(running, minimum) < 0 || semver.Major(running) != semver.Major(target):
		return errors.New("running version is outside the signed source range")
	case manifest.MinimumUpdater > UpdaterProtocol:
		return errors.New("release requires a newer updater protocol")
	case manifest.SourceSchema != manifest.TargetSchema:
		return errors.New("release requires an unsupported database schema transition")
	case schema != manifest.SourceSchema:
		return errors.New("running database does not match the signed source schema")
	default:
		return nil
	}
}

// releasePublicKeys is supplied as a comma-separated list of base64 Ed25519
// public keys by official builds. The empty value disables release trust.
var releasePublicKeys string

var versionPattern = regexp.MustCompile(`^[vV]?[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$`)

func normalizeVersion(version string) (string, error) {
	if len(version) > 80 || !versionPattern.MatchString(version) {
		return "", errors.New("expected a three-component release version")
	}
	canonical := "v" + strings.TrimLeft(version, "vV")
	if !semver.IsValid(canonical) {
		return "", errors.New("invalid semantic version")
	}
	return canonical, nil
}

type Artifact struct {
	OS         string `json:"os"`
	Arch       string `json:"arch"`
	Variant    string `json:"variant,omitempty"`
	Size       int64  `json:"binary_size"`
	BundleSize int64  `json:"bundle_size,omitempty"`
	SHA256     string `json:"sha256"`
	URL        string `json:"download_url"`
}

type Manifest struct {
	Format         int        `json:"format"`
	Tag            string     `json:"tag"`
	Commit         string     `json:"commit"`
	Channel        string     `json:"channel"`
	Notes          string     `json:"notes"`
	MinimumSource  string     `json:"minimum_source"`
	MinimumUpdater int        `json:"minimum_updater_protocol"`
	SourceSchema   int        `json:"source_schema"`
	TargetSchema   int        `json:"target_schema"`
	Artifacts      []Artifact `json:"artifacts"`
}

type signedManifest struct {
	Payload   []byte `json:"payload"`
	Signature []byte `json:"signature"`
}

func ParsePublicKeys(value string) ([]ed25519.PublicKey, error) {
	if value == "" {
		return nil, nil
	}
	var keys []ed25519.PublicKey
	for _, key := range strings.Split(value, ",") {
		b, err := base64.StdEncoding.Strict().DecodeString(key)
		if err != nil || len(b) != ed25519.PublicKeySize {
			return nil, errors.New("invalid release public key")
		}
		keys = append(keys, ed25519.PublicKey(b))
	}
	return keys, nil
}

func BundleAsset(arch string) string { return "lalmax-nvr-linux-" + arch + ".nvr-update" }

// BundleByteSize includes the fixed header and the signed manifest envelope.
func BundleByteSize(manifestBytes int, binaryBytes int64) int64 {
	return int64(bundleHeaderSize+manifestBytes) + binaryBytes
}

// BaselineVariant identifies the CPU baseline supported for each Linux OTA architecture.
func BaselineVariant(arch string) string {
	switch arch {
	case "amd64":
		return "v1"
	case "arm64":
		return "v8.0"
	default:
		return ""
	}
}

func ReleaseURL(tag, asset string) string {
	return "https://github.com/" + repository + "/releases/download/" + url.PathEscape(tag) + "/" + asset
}

func (m Manifest) ArtifactFor(os, arch string) (Artifact, bool) {
	for _, artifact := range m.Artifacts {
		if artifact.OS == os && artifact.Arch == arch {
			return artifact, true
		}
	}
	return Artifact{}, false
}

func (m Manifest) validate() error {
	target, err := normalizeVersion(m.Tag)
	if err != nil || (!strings.HasPrefix(m.Tag, "v") && !strings.HasPrefix(m.Tag, "V")) {
		return errors.New("invalid release tag")
	}
	source, err := normalizeVersion(m.MinimumSource)
	if err != nil || semver.Major(source) != semver.Major(target) || semver.Compare(source, target) >= 0 {
		return errors.New("invalid minimum source version")
	}
	expectedChannel := "stable"
	if semver.Prerelease(target) != "" {
		expectedChannel = "prerelease"
	}
	if m.Format != Format || m.Channel != expectedChannel || m.MinimumUpdater < 1 ||
		m.SourceSchema < 1 || m.TargetSchema < 1 || len(m.Notes) > 24<<10 || !hexString(m.Commit, 20) {
		return errors.New("invalid release metadata")
	}
	if len(m.Artifacts) != 2 {
		return errors.New("expected Linux amd64 and arm64 artifacts")
	}
	for _, arch := range []string{"amd64", "arm64"} {
		artifact, ok := m.ArtifactFor("linux", arch)
		if !ok || artifact.Size < 1 || artifact.Size > MaxBinarySize ||
			!hexString(artifact.SHA256, sha256.Size) || artifact.URL != ReleaseURL(m.Tag, BundleAsset(arch)) {
			return fmt.Errorf("invalid Linux %s artifact", arch)
		}
		// Previously prepared development packages omitted the baseline.
		if artifact.Variant != "" && artifact.Variant != BaselineVariant(arch) {
			return fmt.Errorf("unsupported Linux %s CPU variant", arch)
		}
		if artifact.BundleSize != 0 && (artifact.BundleSize <= artifact.Size || artifact.BundleSize > MaxBundleSize) {
			return fmt.Errorf("invalid Linux %s bundle size", arch)
		}
	}
	return nil
}

func hexString(value string, size int) bool {
	if len(value) != size*2 || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func SignManifest(m Manifest, key ed25519.PrivateKey) ([]byte, error) {
	if err := m.validate(); err != nil {
		return nil, err
	}
	payload, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	if len(key) != ed25519.PrivateKeySize {
		return nil, errors.New("invalid signing key")
	}
	return json.Marshal(signedManifest{Payload: payload, Signature: ed25519.Sign(key, payload)})
}

func VerifyManifest(encoded []byte, keys []ed25519.PublicKey) (Manifest, error) {
	var envelope signedManifest
	if len(encoded) > MaxManifestSize || decodeJSON(encoded, &envelope) != nil {
		return Manifest{}, errors.New("invalid signed manifest")
	}
	for _, key := range keys {
		if len(key) != ed25519.PublicKeySize || !ed25519.Verify(key, envelope.Payload, envelope.Signature) {
			continue
		}
		var m Manifest
		if err := decodeJSON(envelope.Payload, &m); err != nil {
			return Manifest{}, errors.New("invalid release manifest")
		}
		if err := m.validate(); err != nil {
			return m, err
		}
		for _, artifact := range m.Artifacts {
			if artifact.BundleSize != 0 && artifact.BundleSize != BundleByteSize(len(encoded), artifact.Size) {
				return Manifest{}, fmt.Errorf("signed Linux %s bundle size does not match the manifest and binary lengths", artifact.Arch)
			}
		}
		return m, nil
	}
	return Manifest{}, errors.New("release signature is not trusted")
}

func decodeJSON(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return errors.New("unexpected data after JSON object")
	}
	return nil
}
