package updater

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"magitrickle/constant"
)

func TestReleaseHelpersAndEdgeCases(t *testing.T) {
	// installedRevision parsing
	oldRev := constant.PackageRevision
	t.Cleanup(func() { constant.PackageRevision = oldRev })
	for raw, want := range map[string]uint32{"": 1, "0": 1, "abc": 1, "3": 3} {
		constant.PackageRevision = raw
		if got := installedRevision(); got != want {
			t.Errorf("installedRevision(%q) = %d, want %d", raw, got, want)
		}
	}

	// isExecutable: missing, dir, non-exec file, exec file
	dir := t.TempDir()
	if isExecutable(filepath.Join(dir, "missing")) {
		t.Error("missing file reported executable")
	}
	if isExecutable(dir) {
		t.Error("directory reported executable")
	}
	nonExec := filepath.Join(dir, "plain")
	_ = os.WriteFile(nonExec, []byte("x"), 0o644)
	if isExecutable(nonExec) {
		t.Error("0644 file reported executable")
	}
	execFile := filepath.Join(dir, "bin")
	_ = os.WriteFile(execFile, []byte("#!/bin/sh\n"), 0o755)
	if !isExecutable(execFile) {
		t.Error("0755 file not reported executable")
	}

	// ValidTag
	if !ValidTag("0.9.4-dev1") || ValidTag("0.9..4") || ValidTag("") || ValidTag("a/b") {
		t.Error("ValidTag mismatch")
	}

	// ParseVersion boundary checks
	if _, ok := ParseVersion("0.9.4", 0); ok {
		t.Error("ParseVersion accepted defaultRevision=0")
	}
	if _, ok := ParseVersion(strings.Repeat("1", 128), 1); ok {
		t.Error("ParseVersion accepted >=128 char version")
	}
	if _, ok := ParseVersion("999999999999.0.0", 1); ok {
		t.Error("ParseVersion accepted uint32 overflow part")
	}

	// CompareVersions development vs stable and compareNatural non-digit diff.
	devV, ok1 := ParseVersion("0.9.4-dev1", 1)
	stableV, ok2 := ParseVersion("0.9.4", 1)
	if !ok1 || !ok2 || CompareVersions(devV, stableV) != -1 {
		t.Fatalf("CompareVersions(dev, stable) = %d, want -1", CompareVersions(devV, stableV))
	}
	if compareNatural("alpha", "beta") != -1 {
		t.Error("compareNatural alpha vs beta failed")
	}

	// parseAssetVersion edge cases
	for _, bad := range []string{
		"other_0.9.4-1_sfx.ipk",
		"magitrickle_0.9.4-1_wrong.ipk",
		"magitrickle_nodash_sfx.ipk",
		"magitrickle_0.9.4-_sfx.ipk",
		"magitrickle_0.9.4-0_sfx.ipk",
		"magitrickle_0.9.4-abc_sfx.ipk",
	} {
		if _, ok := parseAssetVersion(bad, "sfx.ipk"); ok {
			t.Errorf("parseAssetVersion(%q) succeeded", bad)
		}
	}

	// compareNatural edge cases (prefix length & digit length & leading zeros)
	if compareNatural("a", "ab") != -1 || compareNatural("ab", "a") != 1 {
		t.Error("compareNatural length comparison failed")
	}
	if compareNatural("dev02", "dev2") != 0 || compareNatural("dev2", "dev10") != -1 {
		t.Error("compareNatural numeric comparison failed")
	}

	// DownloadHostAllowed empty / invalid URL
	if DownloadHostAllowed("") || DownloadHostAllowed("https://github.com/a#frag") {
		t.Error("DownloadHostAllowed accepted empty or fragment URL")
	}
	if !DownloadHostAllowed("https://objects.githubusercontent.com/x") || !DownloadHostAllowed("https://release-assets.githubusercontent.com/x") {
		t.Error("DownloadHostAllowed rejected allowed GitHub CDN hosts")
	}
}

func TestResolveErrorBranches(t *testing.T) {
	suffix := "entware_aarch64-3.10_kn.ipk"

	if _, errKey := Resolve([]byte("[]"), false, "0.9.4", 1, suffix, "unattached", 1); errKey != "Unknown installed version" {
		t.Fatalf("bad installed = %q", errKey)
	}
	if _, errKey := Resolve(nil, false, "0.9.4", 1, suffix, "0.9.3", 1); errKey != "Invalid release metadata" {
		t.Fatalf("empty json = %q", errKey)
	}
	if _, errKey := Resolve([]byte("{bad"), false, "0.9.4", 1, suffix, "0.9.3", 1); errKey != "Invalid release metadata" {
		t.Fatalf("invalid json = %q", errKey)
	}

	// Draft release is skipped -> Release changed
	draftPayload := makeReleaseJSON(t, []map[string]any{{
		"id":           1,
		"tag_name":     "0.9.4",
		"published_at": "2026-12-25T12:00:00Z",
		"draft":        true,
		"prerelease":   false,
		"assets":       []any{makeAsset("0.9.4", "magitrickle_0.9.4-1_"+suffix)},
	}})
	if _, errKey := Resolve(draftPayload, false, "0.9.4", 1, suffix, "0.9.3", 1); errKey != "Release changed; check again" {
		t.Fatalf("draft = %q", errKey)
	}

	// Empty suffix
	validPayload := makeReleaseJSON(t, []map[string]any{{
		"id":           1,
		"tag_name":     "0.9.4",
		"published_at": "2026-12-25T12:00:00Z",
		"draft":        false,
		"prerelease":   false,
		"assets":       []any{makeAsset("0.9.4", "magitrickle_0.9.4-1_"+suffix)},
	}})
	if _, errKey := Resolve(validPayload, false, "0.9.4", 1, "", "0.9.3", 1); errKey != "Unsupported build target" {
		t.Fatalf("empty suffix = %q", errKey)
	}

	// Ambiguous assets for versioned tag
	ambigPayload := makeReleaseJSON(t, []map[string]any{{
		"id":           1,
		"tag_name":     "0.9.4",
		"published_at": "2026-12-25T12:00:00Z",
		"draft":        false,
		"prerelease":   false,
		"assets": []any{
			makeAsset("0.9.4", "magitrickle_0.9.4-1_"+suffix),
			makeAsset("0.9.4", "magitrickle_0.9.4-1_"+suffix),
		},
	}})
	if _, errKey := Resolve(ambigPayload, false, "0.9.4", 1, suffix, "0.9.3", 1); errKey != "Ambiguous package assets" {
		t.Fatalf("ambiguous versioned = %q", errKey)
	}

	// Non-version tag on non-prerelease release -> Invalid release tag
	nonPrePayload := makeReleaseJSON(t, []map[string]any{{
		"id":           2,
		"tag_name":     "latest",
		"published_at": "2026-12-25T12:00:00Z",
		"draft":        false,
		"prerelease":   false,
		"assets":       []any{makeAsset("latest", "magitrickle_0.9.4-1_"+suffix)},
	}})
	if _, errKey := Resolve(nonPrePayload, true, "latest", 2, suffix, "0.9.3", 1); errKey != "Invalid release tag" {
		t.Fatalf("non-prerelease non-version = %q", errKey)
	}

	// Ambiguous assets on prerelease non-version tag (with a non-matching asset skipped first)
	ambigPrePayload := makeReleaseJSON(t, []map[string]any{{
		"id":           3,
		"tag_name":     "Prerelease",
		"published_at": "2026-12-25T12:00:00Z",
		"draft":        false,
		"prerelease":   true,
		"assets": []any{
			makeAsset("Prerelease", "magitrickle_0.9.4-1_other.ipk"),
			makeAsset("Prerelease", "magitrickle_0.9.4-1_"+suffix),
			makeAsset("Prerelease", "magitrickle_0.9.5-1_"+suffix),
		},
	}})
	if _, errKey := Resolve(ambigPrePayload, true, "Prerelease", 3, suffix, "0.9.3", 1); errKey != "Ambiguous package assets" {
		t.Fatalf("ambiguous prerelease = %q", errKey)
	}

	// No compatible package
	noPkgPayload := makeReleaseJSON(t, []map[string]any{{
		"id":           4,
		"tag_name":     "0.9.4",
		"published_at": "2026-12-25T12:00:00Z",
		"draft":        false,
		"prerelease":   false,
		"assets":       []any{makeAsset("0.9.4", "magitrickle_0.9.4-1_other.ipk")},
	}})
	if _, errKey := Resolve(noPkgPayload, false, "0.9.4", 4, suffix, "0.9.3", 1); errKey != "No compatible package" {
		t.Fatalf("no compatible package = %q", errKey)
	}

	// Bad verification metadata (missing digest / bad state / invalid size)
	badMetaAsset := makeAsset("0.9.4", "magitrickle_0.9.4-1_"+suffix)
	badMetaAsset["digest"] = ""
	badMetaPayload := makeReleaseJSON(t, []map[string]any{{
		"id":           5,
		"tag_name":     "0.9.4",
		"published_at": "2026-12-25T12:00:00Z",
		"draft":        false,
		"prerelease":   false,
		"assets":       []any{badMetaAsset},
	}})
	if _, errKey := Resolve(badMetaPayload, false, "0.9.4", 5, suffix, "0.9.3", 1); errKey != "Package verification metadata missing" {
		t.Fatalf("bad meta = %q", errKey)
	}

	// Mismatched download URL
	badURLAsset := makeAsset("0.9.4", "magitrickle_0.9.4-1_"+suffix)
	badURLAsset["browser_download_url"] = "https://github.com/other/repo/releases/download/0.9.4/x.ipk"
	badURLPayload := makeReleaseJSON(t, []map[string]any{{
		"id":           6,
		"tag_name":     "0.9.4",
		"published_at": "2026-12-25T12:00:00Z",
		"draft":        false,
		"prerelease":   false,
		"assets":       []any{badURLAsset},
	}})
	if _, errKey := Resolve(badURLPayload, false, "0.9.4", 6, suffix, "0.9.3", 1); errKey != "Invalid package URL" {
		t.Fatalf("bad url = %q", errKey)
	}
}
