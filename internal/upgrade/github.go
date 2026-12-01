package upgrade

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/mod/semver"
)

const maxReleaseIndex = 8 << 20

type releaseSource struct {
	index  *http.Client
	assets *http.Client
}

func githubSource() releaseSource {
	return releaseSource{
		index: &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("release index redirects are disabled")
		}},
		assets: &http.Client{Timeout: 3 * time.Minute, CheckRedirect: assetRedirect},
	}
}

func assetRedirect(r *http.Request, via []*http.Request) error {
	u := r.URL
	if len(via) > 3 || u.Scheme != "https" || u.User != nil {
		return errors.New("unsafe release asset redirect")
	}
	switch u.Host {
	case "github.com", "release-assets.githubusercontent.com", "objects.githubusercontent.com":
		return nil
	default:
		return errors.New("unexpected release asset host")
	}
}

type githubRelease struct {
	Tag        string `json:"tag_name"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
	Assets     []struct {
		Name  string `json:"name"`
		State string `json:"state"`
		Size  int64  `json:"size"`
	} `json:"assets"`
}

type releaseHTTPError int

func (e releaseHTTPError) Error() string {
	return fmt.Sprintf("official release source returned HTTP %d", e)
}

func (r githubRelease) assetSize(name string) int64 {
	for _, asset := range r.Assets {
		if asset.Name == name && asset.State == "uploaded" {
			return asset.Size
		}
	}
	return 0
}

func getReleaseResponse(ctx context.Context, client *http.Client, location string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, location, nil)
	if err != nil {
		return nil, errors.New("invalid release source")
	}
	req.Header.Set("User-Agent", "lalmax-nvr-upgrade")
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := client.Do(req)
	if err != nil {
		// Redirect destinations can contain temporary credentials.
		return nil, updateReadError(err, "could not reach the official release source")
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, releaseHTTPError(resp.StatusCode)
	}
	return resp, nil
}

func readBounded(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, updateReadError(err, "release response is truncated or too large")
	}
	return data, nil
}

// find returns a complete published release. The index is a discovery hint.
// Displayed metadata and the executable digest come from the signed manifest.
func (s releaseSource) find(ctx context.Context, keys []ed25519.PublicKey, channel, requested string) ([]byte, Manifest, error) {
	if channel != "stable" && channel != "prerelease" {
		return nil, Manifest{}, errors.New("unknown release channel")
	}
	indexURL := "https://api.github.com/repos/" + repository + "/releases"
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if requested != "" {
		release, err := s.findTag(ctx, indexURL, channel, requested)
		if err != nil {
			return nil, Manifest{}, err
		}
		return s.verifyRelease(ctx, keys, release)
	}
	var selected githubRelease
	var best string
	// Availability checks are bounded even when the upstream has many releases.
	for page := 1; page <= 3; page++ {
		resp, err := getReleaseResponse(ctx, s.index, fmt.Sprintf("%s?per_page=30&page=%d", indexURL, page))
		if err != nil {
			return nil, Manifest{}, err
		}
		body, err := readBounded(resp.Body, maxReleaseIndex)
		resp.Body.Close()
		if err != nil {
			return nil, Manifest{}, err
		}
		var releases []githubRelease
		if json.Unmarshal(body, &releases) != nil {
			return nil, Manifest{}, errors.New("invalid official release index")
		}
		for _, release := range releases {
			normalized, err := normalizeVersion(release.Tag)
			if err != nil || !release.available(channel) {
				continue
			}
			if best == "" || semver.Compare(normalized, best) > 0 {
				best, selected = normalized, release
			}
		}
		if len(releases) < 30 {
			break
		}
	}
	if best == "" {
		return nil, Manifest{}, nil
	}
	return s.verifyRelease(ctx, keys, selected)
}

func (r githubRelease) available(channel string) bool {
	return !r.Draft && (channel == "prerelease" || !r.Prerelease) && r.assetSize(ManifestAsset) > 0
}

func (s releaseSource) findTag(ctx context.Context, indexURL, channel, requested string) (githubRelease, error) {
	normalized, err := normalizeVersion(requested)
	if err != nil {
		return githubRelease{}, err
	}
	lower, upper := normalized, "V"+normalized[1:]
	if strings.HasPrefix(requested, "V") {
		lower, upper = upper, lower
	}
	for _, tag := range []string{lower, upper} {
		resp, err := getReleaseResponse(ctx, s.index, indexURL+"/tags/"+url.PathEscape(tag))
		if err == releaseHTTPError(http.StatusNotFound) {
			continue
		}
		if err != nil {
			return githubRelease{}, err
		}
		body, err := readBounded(resp.Body, maxReleaseIndex)
		resp.Body.Close()
		if err != nil {
			return githubRelease{}, err
		}
		var release githubRelease
		if json.Unmarshal(body, &release) != nil || release.Tag != tag {
			return githubRelease{}, errors.New("invalid official release metadata")
		}
		if release.available(channel) {
			return release, nil
		}
	}
	return githubRelease{}, errors.New("no signed release found for that version and channel")
}

func (s releaseSource) verifyRelease(ctx context.Context, keys []ed25519.PublicKey, selected githubRelease) ([]byte, Manifest, error) {
	resp, err := getReleaseResponse(ctx, s.assets, ReleaseURL(selected.Tag, ManifestAsset))
	if err != nil {
		return nil, Manifest{}, err
	}
	defer resp.Body.Close()
	encoded, err := readBounded(resp.Body, MaxManifestSize)
	if err != nil {
		return nil, Manifest{}, err
	}
	m, err := VerifyManifest(encoded, keys)
	if err != nil {
		return nil, Manifest{}, err
	}
	if m.Tag != selected.Tag || (m.Channel == "prerelease") != selected.Prerelease ||
		int64(len(encoded)) != selected.assetSize(ManifestAsset) {
		return nil, Manifest{}, errors.New("published release and signed manifest disagree")
	}
	for _, artifact := range m.Artifacts {
		if selected.assetSize(BundleAsset(artifact.Arch)) != int64(bundleHeaderSize+len(encoded))+artifact.Size {
			return nil, Manifest{}, errors.New("release artifacts are incomplete")
		}
	}
	return encoded, m, nil
}

func (s releaseSource) download(ctx context.Context, artifact Artifact) (io.ReadCloser, error) {
	resp, err := getReleaseResponse(ctx, s.assets, artifact.URL)
	if err != nil {
		return nil, err
	}
	if encoding := resp.Header.Get("Content-Encoding"); encoding != "" && !strings.EqualFold(encoding, "identity") {
		resp.Body.Close()
		return nil, errors.New("unexpected encoding on release bundle")
	}
	return resp.Body, nil
}

// VerifyPublicBundleDownloads checks both bundles through the same anonymous
// binary download path as the NVR, before the signed manifest is advertised.
func VerifyPublicBundleDownloads(ctx context.Context, signed []byte, keys []ed25519.PublicKey, tag, commit string) error {
	return githubSource().verifyPublicBundleDownloads(ctx, signed, keys, tag, commit)
}

// VerifyPublicAdvertisement checks that the anonymous NVR lookup for this tag
// sees the exact published manifest and the expected metadata for both bundles.
func VerifyPublicAdvertisement(ctx context.Context, signed []byte, keys []ed25519.PublicKey, tag, commit string) error {
	return githubSource().verifyPublicAdvertisement(ctx, signed, keys, tag, commit)
}

func expectedReleaseManifest(signed []byte, keys []ed25519.PublicKey, tag, commit string) (Manifest, error) {
	manifest, err := VerifyManifest(signed, keys)
	if err != nil {
		return Manifest{}, err
	}
	if manifest.Tag != tag || manifest.Commit != commit {
		return Manifest{}, errors.New("signed manifest does not match the release tag and commit")
	}
	return manifest, nil
}

func (s releaseSource) verifyPublicAdvertisement(ctx context.Context, signed []byte, keys []ed25519.PublicKey, tag, commit string) error {
	manifest, err := expectedReleaseManifest(signed, keys, tag, commit)
	if err != nil {
		return err
	}
	advertised, _, err := s.find(ctx, keys, manifest.Channel, tag)
	if err != nil {
		return fmt.Errorf("public release advertisement: %w", err)
	}
	if !bytes.Equal(advertised, signed) {
		return errors.New("public release does not contain the expected signed manifest")
	}
	return nil
}

func (s releaseSource) verifyPublicBundleDownloads(ctx context.Context, signed []byte, keys []ed25519.PublicKey, tag, commit string) error {
	manifest, err := expectedReleaseManifest(signed, keys, tag, commit)
	if err != nil {
		return err
	}
	for _, artifact := range manifest.Artifacts {
		if err := s.verifyPublicBundle(ctx, artifact, signed); err != nil {
			return fmt.Errorf("public %s bundle: %w", artifact.Arch, err)
		}
	}
	return nil
}

func (s releaseSource) verifyPublicBundle(ctx context.Context, artifact Artifact, signed []byte) error {
	body, err := s.download(ctx, artifact)
	if err != nil {
		return err
	}
	defer body.Close()
	encoded, err := ReadBundleManifest(body)
	if err != nil {
		return err
	}
	if !bytes.Equal(encoded, signed) {
		return errors.New("bundle does not contain the expected signed manifest")
	}
	size, digest, err := BinaryDigest(io.LimitReader(body, artifact.Size+1), artifact.Arch)
	if err != nil {
		return err
	}
	if size != artifact.Size || digest != artifact.SHA256 {
		return errors.New("executable size or SHA-256 differs from the signed manifest")
	}
	return nil
}
