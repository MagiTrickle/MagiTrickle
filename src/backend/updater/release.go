package updater

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"magitrickle/constant"
)

const (
	Repo         = "MagiTrickle/MagiTrickle"
	ReleaseAPI   = "https://api.github.com/repos/" + Repo + "/releases"
	ReleaseWeb   = "https://github.com/" + Repo + "/releases"
	JSONLimit    = 4 * 1024 * 1024
	PackageLimit = 64 * 1024 * 1024
)

type Version struct {
	Parts       [4]uint32
	Revision    uint32
	Development bool
	PreTag      string
	Base        string
	APKBase     string
}

type Asset struct {
	Tag      string
	Version  string
	Revision uint32
	Name     string
	URL      string
	SHA256   string
	Size     int64
}

type githubRelease struct {
	ID          int64         `json:"id"`
	TagName     string        `json:"tag_name"`
	PublishedAt string        `json:"published_at"`
	Draft       *bool         `json:"draft"`
	Prerelease  *bool         `json:"prerelease"`
	Assets      []githubAsset `json:"assets"`
}

type githubAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	State              string `json:"state"`
	Size               int64  `json:"size"`
	Digest             string `json:"digest"`
	UpdatedAt          string `json:"updated_at"`
}

var (
	versionRe = regexp.MustCompile(`^(v?\d{1,9}\.\d{1,9}(?:\.\d{1,9}){0,2})(?:-rev(\d{1,9})|([~.]git\d{14}\.[a-fA-F0-9]{7,40}|_pre\d{14}|[-_](?:dev|alpha|beta|rc|pre)[a-zA-Z0-9._-]{0,32}))?$`)
	gitSnapRe = regexp.MustCompile(`[~.]git(\d{14})\.[a-fA-F0-9]{7,40}$`)
	sha256Re  = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
	targetRe  = regexp.MustCompile(`^[a-z0-9_.-]+$`)
	tagRe     = regexp.MustCompile(`^[a-zA-Z0-9._~+-]{1,80}$`)
	isoTimeRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$`)
)

func installedRevision() uint32 {
	v, err := strconv.ParseUint(constant.PackageRevision, 10, 32)
	if err != nil || v == 0 {
		return 1
	}
	return uint32(v)
}

func isExecutable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Mode()&0111 != 0
}

func ValidTag(tag string) bool {
	return tagRe.MatchString(tag) && !strings.Contains(tag, "..")
}

func parseAssetVersion(name, suffix string) (Version, bool) {
	const prefix = "magitrickle_"
	tail := "_" + suffix
	if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, tail) {
		return Version{}, false
	}
	mid := name[len(prefix) : len(name)-len(tail)]
	dash := strings.LastIndexByte(mid, '-')
	if dash <= 0 || dash == len(mid)-1 {
		return Version{}, false
	}
	verPart := mid[:dash]
	revPart := mid[dash+1:]
	if strings.HasSuffix(suffix, ".apk") {
		revPart = strings.TrimPrefix(revPart, "r")
	}
	rev, err := strconv.ParseUint(revPart, 10, 32)
	if err != nil || rev == 0 {
		return Version{}, false
	}
	return ParseVersion(verPart, uint32(rev))
}

func ParseVersion(text string, defaultRevision uint32) (Version, bool) {
	if defaultRevision == 0 || len(text) == 0 || len(text) >= 128 {
		return Version{}, false
	}
	m := versionRe.FindStringSubmatch(text)
	if m == nil {
		return Version{}, false
	}
	core := strings.TrimPrefix(m[1], "v")
	seg := strings.Split(core, ".")
	var out Version
	for i, s := range seg {
		v, err := strconv.ParseUint(s, 10, 32)
		if err != nil {
			return Version{}, false
		}
		out.Parts[i] = uint32(v)
	}
	out.Revision = defaultRevision
	if m[2] != "" {
		rev, err := strconv.ParseUint(m[2], 10, 32)
		if err != nil || rev == 0 {
			return Version{}, false
		}
		out.Revision = uint32(rev)
	}
	if m[3] != "" {
		out.Development = true
		// GitHub replaces '~' with '.' in uploaded asset filenames; normalize back to '~git'
		// so asset versions match the installed ~git version string.
		if strings.HasPrefix(m[3], ".git") {
			out.PreTag = "~" + m[3][1:]
		} else {
			out.PreTag = m[3]
		}
	}
	out.Base = core + out.PreTag
	out.APKBase = gitSnapRe.ReplaceAllString(out.Base, "_pre$1")
	return out, true
}

// preCompareKey normalizes ~git and _pre snapshot tags to the same _pre<timestamp> form
// so OpenWrt APK filenames compare consistently against the binary's ~git version.
func preCompareKey(preTag string) string {
	return gitSnapRe.ReplaceAllString(preTag, "_pre$1")
}

func compareNatural(a, b string) int {
	for i, j := 0, 0; i < len(a) || j < len(b); {
		if i >= len(a) {
			return -1
		}
		if j >= len(b) {
			return 1
		}
		if isDigit(a[i]) && isDigit(b[j]) {
			ai, aj := i, j
			for i < len(a) && isDigit(a[i]) {
				i++
			}
			for j < len(b) && isDigit(b[j]) {
				j++
			}
			na := strings.TrimLeft(a[ai:i], "0")
			nb := strings.TrimLeft(b[aj:j], "0")
			if c := cmp.Or(cmp.Compare(len(na), len(nb)), cmp.Compare(na, nb)); c != 0 {
				return c
			}
			continue
		}
		if c := cmp.Compare(a[i], b[j]); c != 0 {
			return c
		}
		i++
		j++
	}
	return 0
}

func isDigit(b byte) bool { return b >= '0' && b <= '9' }

func CompareVersions(a, b Version) int {
	for i := range 4 {
		if c := cmp.Compare(a.Parts[i], b.Parts[i]); c != 0 {
			return c
		}
	}
	if a.Development != b.Development {
		if a.Development {
			return -1
		}
		return 1
	}
	if a.Development {
		if c := compareNatural(preCompareKey(a.PreTag), preCompareKey(b.PreTag)); c != 0 {
			return c
		}
	}
	return cmp.Compare(a.Revision, b.Revision)
}

func DownloadHostAllowed(rawURL string) bool {
	if rawURL == "" || strings.ContainsAny(rawURL, "\r\n#") {
		return false
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.User != nil {
		return false
	}
	return slices.Contains([]string{
		"github.com",
		"release-assets.githubusercontent.com",
		"objects.githubusercontent.com",
	}, u.Host)
}

func validateTargetTag(tag string, preview bool, current Version) (target Version, tagHasVersion bool, errKey string) {
	if !ValidTag(tag) {
		return Version{}, false, "Invalid release tag"
	}
	target, tagHasVersion = ParseVersion(tag, 1)
	if tagHasVersion {
		if CompareVersions(target, current) <= 0 {
			return Version{}, true, "No newer version"
		}
		return target, true, ""
	}
	if !preview {
		return Version{}, false, "Invalid release tag"
	}
	return Version{}, false, ""
}

func isPublished(r githubRelease) bool {
	return r.Draft != nil && !*r.Draft && r.Prerelease != nil && isoTimeRe.MatchString(r.PublishedAt)
}

// releaseTimestamp accounts for rolling prereleases whose assets are replaced without changing published_at.
func releaseTimestamp(r githubRelease) string {
	ts := r.PublishedAt
	if r.Prerelease != nil && *r.Prerelease {
		for _, a := range r.Assets {
			if a.State == "uploaded" && isoTimeRe.MatchString(a.UpdatedAt) && a.UpdatedAt > ts {
				ts = a.UpdatedAt
			}
		}
	}
	return ts
}

// Resolve validates the target release against independently fetched GitHub metadata.
// Only strictly newer versions are permitted; downgrades and reinstalls are rejected.
func Resolve(rawJSON []byte, preview bool, tag string, releaseID int64, suffix string,
	installed string, installedRev uint32) (Asset, string) {
	current, ok := ParseVersion(installed, installedRev)
	if !ok {
		return Asset{}, "Unknown installed version"
	}
	target, tagHasVersion, errKey := validateTargetTag(tag, preview, current)
	if errKey != "" {
		return Asset{}, errKey
	}
	if len(rawJSON) == 0 || len(rawJSON) > JSONLimit {
		return Asset{}, "Invalid release metadata"
	}
	var releases []githubRelease
	if err := json.Unmarshal(rawJSON, &releases); err != nil {
		return Asset{}, "Invalid release metadata"
	}

	var selected *githubRelease
	var selectedTS string
	for i := range releases {
		r := &releases[i]
		if !isPublished(*r) {
			continue
		}
		if !preview && *r.Prerelease {
			continue
		}
		ts := releaseTimestamp(*r)
		if selected == nil || ts > selectedTS {
			selected = r
			selectedTS = ts
		}
	}
	if selected == nil || selected.TagName != tag || releaseID <= 0 || selected.ID != releaseID {
		return Asset{}, "Release changed; check again"
	}
	if suffix == "" {
		return Asset{}, "Unsupported build target"
	}

	var match *githubAsset
	if tagHasVersion {
		expected := []string{fmt.Sprintf("magitrickle_%s-%d_%s", target.Base, target.Revision, suffix)}
		if strings.HasSuffix(suffix, ".apk") {
			apkName := fmt.Sprintf("magitrickle_%s-r%d_%s", target.APKBase, target.Revision, suffix)
			expected = append(expected, apkName)
			if alt := fmt.Sprintf("magitrickle_%s-r%d_%s", target.Base, target.Revision, suffix); alt != apkName {
				expected = append(expected, alt)
			}
		}
		for i := range selected.Assets {
			a := &selected.Assets[i]
			if !slices.Contains(expected, a.Name) {
				continue
			}
			if match != nil {
				return Asset{}, "Ambiguous package assets"
			}
			match = a
		}
	} else {
		if !*selected.Prerelease {
			return Asset{}, "Invalid release tag"
		}
		for i := range selected.Assets {
			a := &selected.Assets[i]
			ver, ok := parseAssetVersion(a.Name, suffix)
			if !ok {
				continue
			}
			if match != nil {
				return Asset{}, "Ambiguous package assets"
			}
			match = a
			target = ver
		}
	}
	if match == nil {
		return Asset{}, "No compatible package"
	}
	if !tagHasVersion {
		if CompareVersions(target, current) <= 0 {
			return Asset{}, "No newer version"
		}
	}
	if match.State != "uploaded" || !sha256Re.MatchString(match.Digest) || match.Size < 1 || match.Size > PackageLimit {
		return Asset{}, "Package verification metadata missing"
	}
	wantURL := fmt.Sprintf("%s/download/%s/%s", ReleaseWeb, tag, match.Name)
	if match.BrowserDownloadURL != wantURL {
		return Asset{}, "Invalid package URL"
	}

	return Asset{
		Tag:      tag,
		Version:  target.Base,
		Revision: target.Revision,
		Name:     match.Name,
		URL:      wantURL,
		SHA256:   strings.TrimPrefix(match.Digest, "sha256:"),
		Size:     match.Size,
	}, ""
}
