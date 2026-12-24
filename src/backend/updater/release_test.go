package updater

import (
	"encoding/json"
	"strings"
	"testing"
)

func makeReleaseJSON(t *testing.T, releases []map[string]any) []byte {
	t.Helper()
	b, err := json.Marshal(releases)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func makeAsset(tag, name string) map[string]any {
	return map[string]any{
		"name":                 name,
		"browser_download_url": ReleaseWeb + "/download/" + tag + "/" + name,
		"state":                "uploaded",
		"size":                 123456,
		"digest":               "sha256:" + strings.Repeat("a", 64),
	}
}

func TestParseAndCompareVersions(t *testing.T) {
	cases := []struct {
		a, b string
		aRev uint32
		bRev uint32
		want int
	}{
		{"0.9.4", "0.9.3", 1, 1, 1},
		{"v0.9.4", "0.9.4", 1, 1, 0},
		{"0.9.10", "0.9.9", 1, 1, 1},
		{"0.9.3-rev2", "0.9.3", 1, 1, 1},
		{"0.9.3", "0.9.3", 1, 2, -1},
		{"0.9.4", "0.9.4~git20261224120000.abcdef0", 1, 1, 1},
		{"0.9.4", "0.9.4_pre20261224120000", 1, 1, 1},
		{"0.9.4", "0.9.4-dev1", 1, 1, 1},
		{"0.9.4-dev2", "0.9.4-dev1", 1, 1, 1},
		{"0.9.4-dev10", "0.9.4-dev2", 1, 1, 1},
		{"0.9.4_pre20261224120000", "0.9.4~git20261224120000.abcdef0", 1, 1, 0},
		{"0.9.4_pre20261225000000", "0.9.4~git20261224120000.abcdef0", 1, 1, 1},
		{"0.9.3", "0.9.4-dev1", 1, 1, -1},
	}
	for _, tc := range cases {
		va, ok := ParseVersion(tc.a, tc.aRev)
		if !ok {
			t.Fatalf("ParseVersion(%q) failed", tc.a)
		}
		vb, ok := ParseVersion(tc.b, tc.bRev)
		if !ok {
			t.Fatalf("ParseVersion(%q) failed", tc.b)
		}
		if got := CompareVersions(va, vb); got != tc.want {
			t.Errorf("CompareVersions(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
	for _, bad := range []string{"", "unattached", "0.9.3/../../evil", "0.9.3-rev0"} {
		if _, ok := ParseVersion(bad, 1); ok {
			t.Errorf("ParseVersion(%q) unexpectedly succeeded", bad)
		}
	}
}

func TestResolveUpgradeAndChannelSwitch(t *testing.T) {
	stableTag := "0.9.3"
	devTag := "0.9.4-dev1"
	suffix := "entware_aarch64-3.10_kn.ipk"

	payload := makeReleaseJSON(t, []map[string]any{
		{
			"id":           10,
			"tag_name":     stableTag,
			"published_at": "2026-12-20T12:00:00Z",
			"draft":        false,
			"prerelease":   false,
			"assets":       []any{makeAsset(stableTag, "magitrickle_0.9.3-1_"+suffix)},
		},
		{
			"id":           11,
			"tag_name":     devTag,
			"published_at": "2026-12-24T12:00:00Z",
			"draft":        false,
			"prerelease":   true,
			"assets":       []any{makeAsset(devTag, "magitrickle_0.9.4-dev1-1_"+suffix)},
		},
	})

	// Stable -> Dev (Pre-release)
	asset, errKey := Resolve(payload, true, devTag, 11, suffix, "0.9.3", 1)
	if errKey != "" || asset.Tag != devTag {
		t.Fatalf("stable->dev: asset=%+v err=%q", asset, errKey)
	}

	// Downgrade (Dev -> Stable) is rejected
	if _, errKey = Resolve(payload, false, stableTag, 10, suffix, "0.9.4-dev1", 1); errKey != "No newer version" {
		t.Fatalf("expected No newer version on downgrade, got %q", errKey)
	}

	// Same version is rejected
	if _, errKey = Resolve(payload, false, stableTag, 10, suffix, "0.9.3", 1); errKey != "No newer version" {
		t.Fatalf("expected No newer version on equal, got %q", errKey)
	}

	// Pre-release rejected on stable channel
	if _, errKey = Resolve(payload, false, devTag, 11, suffix, "0.9.2", 1); errKey != "Release changed; check again" {
		t.Fatalf("expected Release changed, got %q", errKey)
	}

	// v-prefixed tag resolves against unprefixed package asset name
	vPayload := makeReleaseJSON(t, []map[string]any{
		{
			"id":           12,
			"tag_name":     "v0.9.5",
			"published_at": "2026-12-25T12:00:00Z",
			"draft":        false,
			"prerelease":   false,
			"assets":       []any{makeAsset("v0.9.5", "magitrickle_0.9.5-1_"+suffix)},
		},
	})
	if asset, errKey = Resolve(vPayload, false, "v0.9.5", 12, suffix, "0.9.4", 1); errKey != "" || asset.Version != "0.9.5" {
		t.Fatalf("v-prefixed tag resolve: asset=%+v err=%q", asset, errKey)
	}
}

func TestResolveOpenWrtAPKAndValidation(t *testing.T) {
	tag := "0.9.4~git20261224120000.abcdef0"
	suffix := "openwrt_aarch64_cortex-a53.apk"
	apkName := "magitrickle_0.9.4_pre20261224120000-r1_" + suffix
	payload := makeReleaseJSON(t, []map[string]any{
		{
			"id":           20,
			"tag_name":     tag,
			"published_at": "2026-12-24T12:00:00Z",
			"draft":        false,
			"prerelease":   true,
			"assets":       []any{makeAsset(tag, apkName)},
		},
	})

	asset, errKey := Resolve(payload, true, tag, 20, suffix, "0.9.3", 1)
	if errKey != "" || asset.Name != apkName {
		t.Fatalf("apk resolve: asset=%+v err=%q", asset, errKey)
	}

	if !DownloadHostAllowed("https://github.com/MagiTrickle/MagiTrickle/releases/download/0.9.3/a.ipk") {
		t.Error("expected github.com allowed")
	}
	for _, badURL := range []string{
		"https://evil.example/a.ipk",
		"https://github.com/a\nb",
		"https://github.com@evil.example/a.ipk",
		"https://github.com.evil.example/a.ipk",
		"http://github.com/MagiTrickle/MagiTrickle/releases/download/0.9.3/a.ipk",
	} {
		if DownloadHostAllowed(badURL) {
			t.Errorf("expected unsafe URL %q rejected", badURL)
		}
	}
}

func TestResolvePrereleaseNonVersionTag(t *testing.T) {
	suffix := "entware_aarch64-3.10_kn.ipk"
	assetName := "magitrickle_0.9.4-1_" + suffix
	payload := makeReleaseJSON(t, []map[string]any{
		{
			"id":           496079184,
			"tag_name":     "Prerelease",
			"published_at": "2026-12-24T12:22:21Z",
			"draft":        false,
			"prerelease":   true,
			"assets":       []any{makeAsset("Prerelease", assetName)},
		},
	})

	asset, errKey := Resolve(payload, true, "Prerelease", 496079184, suffix, "0.9.3", 1)
	if errKey != "" || asset.Version != "0.9.4" || asset.Revision != 1 || asset.Name != assetName {
		t.Fatalf("Prerelease resolve: asset=%+v err=%q", asset, errKey)
	}
	if _, errKey = Resolve(payload, true, "Prerelease", 496079184, suffix, "0.9.4", 1); errKey != "No newer version" {
		t.Fatalf("expected No newer version, got %q", errKey)
	}
	if _, errKey = Resolve(payload, false, "Prerelease", 496079184, suffix, "0.9.3", 1); errKey != "Invalid release tag" {
		t.Fatalf("expected Invalid release tag on stable channel, got %q", errKey)
	}

	// GitHub replaces '~' with '.' in uploaded asset filenames
	gitAsset := "magitrickle_0.9.4.git20261224123127.b4f9d12-1_" + suffix
	gitPayload := makeReleaseJSON(t, []map[string]any{
		{
			"id":           496079185,
			"tag_name":     "Prerelease",
			"published_at": "2026-12-24T12:33:06Z",
			"draft":        false,
			"prerelease":   true,
			"assets":       []any{makeAsset("Prerelease", gitAsset)},
		},
	})
	asset, errKey = Resolve(gitPayload, true, "Prerelease", 496079185, suffix, "0.9.3", 1)
	if errKey != "" || asset.Version != "0.9.4~git20261224123127.b4f9d12" || asset.Name != gitAsset {
		t.Fatalf("git .git asset resolve: asset=%+v err=%q", asset, errKey)
	}
	if _, errKey = Resolve(gitPayload, true, "Prerelease", 496079185, suffix, "0.9.4~git20261224123127.b4f9d12", 1); errKey != "No newer version" {
		t.Fatalf("expected same ~git/.git snapshot to be up to date, got %q", errKey)
	}

	// OpenWrt APK uses _pre<timestamp> filenames while the binary embeds ~git<timestamp>.<sha>.
	apkSuffix := "openwrt_aarch64_cortex-a53.apk"
	apkAsset := "magitrickle_0.9.4_pre20261225000000-r1_" + apkSuffix
	apkPayload := makeReleaseJSON(t, []map[string]any{
		{
			"id":           496079186,
			"tag_name":     "Prerelease",
			"published_at": "2026-12-25T00:00:00Z",
			"draft":        false,
			"prerelease":   true,
			"assets":       []any{makeAsset("Prerelease", apkAsset)},
		},
	})
	asset, errKey = Resolve(apkPayload, true, "Prerelease", 496079186, apkSuffix, "0.9.4~git20261224123127.b4f9d12", 1)
	if errKey != "" || asset.Name != apkAsset || asset.Version != "0.9.4_pre20261225000000" {
		t.Fatalf("openwrt apk prerelease upgrade: asset=%+v err=%q", asset, errKey)
	}
	if _, errKey = Resolve(apkPayload, true, "Prerelease", 496079186, apkSuffix, "0.9.4~git20261225000000.deadbee", 1); errKey != "No newer version" {
		t.Fatalf("expected same _pre/~git snapshot to be up to date, got %q", errKey)
	}
}

func TestResolveRollingPrereleaseAssetUpdatedAt(t *testing.T) {
	suffix := "entware_aarch64-3.10_kn.ipk"
	preAsset := makeAsset("Prerelease", "magitrickle_0.9.5.git20270102100000.abcdef0-1_"+suffix)
	preAsset["updated_at"] = "2027-01-02T10:00:00Z"

	payload := makeReleaseJSON(t, []map[string]any{
		{
			"id":           100,
			"tag_name":     "Prerelease",
			"published_at": "2026-12-24T12:22:21Z",
			"draft":        false,
			"prerelease":   true,
			"assets":       []any{preAsset},
		},
		{
			"id":           101,
			"tag_name":     "0.9.4",
			"published_at": "2026-12-30T12:00:00Z",
			"draft":        false,
			"prerelease":   false,
			"assets":       []any{makeAsset("0.9.4", "magitrickle_0.9.4-1_"+suffix)},
		},
	})

	asset, errKey := Resolve(payload, true, "Prerelease", 100, suffix, "0.9.4", 1)
	if errKey != "" || asset.Version != "0.9.5~git20270102100000.abcdef0" {
		t.Fatalf("rolling prerelease should win over older stable: asset=%+v err=%q", asset, errKey)
	}

	asset, errKey = Resolve(payload, false, "0.9.4", 101, suffix, "0.9.3", 1)
	if errKey != "" || asset.Tag != "0.9.4" {
		t.Fatalf("stable channel should still pick 0.9.4: asset=%+v err=%q", asset, errKey)
	}

	// Before new prerelease assets are uploaded, newer stable wins on beta channel too.
	preAsset["updated_at"] = "2026-12-25T10:00:00Z"
	olderPayload := makeReleaseJSON(t, []map[string]any{
		{
			"id":           100,
			"tag_name":     "Prerelease",
			"published_at": "2026-12-24T12:22:21Z",
			"draft":        false,
			"prerelease":   true,
			"assets":       []any{preAsset},
		},
		{
			"id":           101,
			"tag_name":     "0.9.4",
			"published_at": "2026-12-30T12:00:00Z",
			"draft":        false,
			"prerelease":   false,
			"assets":       []any{makeAsset("0.9.4", "magitrickle_0.9.4-1_"+suffix)},
		},
	})
	asset, errKey = Resolve(olderPayload, true, "0.9.4", 101, suffix, "0.9.4~git20261224123127.b4f9d12", 1)
	if errKey != "" || asset.Tag != "0.9.4" {
		t.Fatalf("newer stable should win over stale prerelease: asset=%+v err=%q", asset, errKey)
	}
}
