package magitrickle

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"magitrickle/constant"
	"magitrickle/models"
	"magitrickle/utils/intID"

	"go.yaml.in/yaml/v2"
)

func TestWriteConfigYAMLRoundTrip(t *testing.T) {
	mustID := func(hexStr string) intID.ID {
		t.Helper()
		id, err := intID.ParseID(hexStr)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}

	appCfg := constant.DefaultAppConfig
	appCfg.Link = []string{"br0", "eth0"}
	appCfg.HTTPWeb.Host.Port = 8080

	trickyStrings := []string{
		"", " ", " leading", "trailing ",
		"y", "Y", "yes", "Yes", "YES", "no", "No", "NO", "n", "N",
		"true", "True", "false", "FALSE", "on", "On", "off", "OFF",
		"null", "Null", "~", ".inf", "-.inf", ".nan", "<<",
		"0", "12345678", "00123456", "0b010101", "0e123456", "0x1234", "1.2", "2026-12-18", "12:34",
		"#ffffff", "*.example.com", `^foo: bar [a-z]{1,3}\d+$`, "- item", "? key",
		"'single'", `"double"`, "line1\nline2\r\n\t\x00\x01\x1b\x7f",
		"Кириллица 🚀", "a\u0085b\u2028c\u2029d", "\ufeff\ufffe\uffff",
		"192.168.1.0/24", "2001:db8::/32", "::1",
		strings.Repeat("\xff\xfe\x80", 40),
	}

	groupRules := make([]*models.Rule, 0, len(trickyStrings))
	subRules := make([]*models.SubscriptionRule, 0, len(trickyStrings))
	for i, s := range trickyStrings {
		id := intID.ID{0x00, 0x00, byte(i >> 8), byte(i)}
		groupRules = append(groupRules, &models.Rule{
			ID:     id,
			Type:   models.RuleTypeRegEx,
			Rule:   s,
			Enable: i%2 == 0,
		})
		subRules = append(subRules, &models.SubscriptionRule{
			ID:     id,
			Type:   models.RuleTypeRegEx,
			Rule:   s,
			Enable: i%2 == 0,
		})
	}

	groups := []*models.Group{
		{
			ID:        mustID("12345678"),
			Name:      "Группа: #1",
			Color:     "#abcdef",
			Interface: "nwg0",
			Enable:    true,
			Priority:  999,
			Rules:     groupRules,
		},
		{
			ID:        mustID("0b010101"),
			Name:      "empty",
			Color:     "#ffffff",
			Interface: "eth0",
			Enable:    false,
			Priority:  300,
			Rules:     nil,
		},
	}

	disabled := false
	subs := []*models.Subscription{
		{
			ID:             mustID("0e123456"),
			Name:           "Big: Sub",
			Interface:      "nwg0",
			FetchInterface: "eth1",
			Enable:         true,
			Priority:       1,
			URL:            "https://example.com/list.txt?a=1&b=2#frag",
			Interval:       86400,
			LastUpdate:     1700000000,
			LastCheck:      1700000999,
			Overrides: []models.SubscriptionOverride{
				{Rule: "*.test.ru", Enable: &disabled},
				{Rule: "example.com", Type: models.RuleTypeDomain},
			},
			Rules: subRules,
		},
		{
			ID:         mustID("aabbccdd"),
			Name:       "NoFetchIface",
			Interface:  "eth0",
			Enable:     false,
			Priority:   100,
			URL:        "http://example.org/empty.txt",
			Interval:   3600,
			LastUpdate: 0,
			Rules:      nil,
		},
	}

	var appBuf bytes.Buffer
	if err := writeAppConfigYAML(&appBuf, "0.9.9", &appCfg); err != nil {
		t.Fatalf("writeAppConfigYAML: %v", err)
	}
	if strings.Contains(appBuf.String(), "groups:") || strings.Contains(appBuf.String(), "subscriptions:") {
		t.Fatalf("config.yaml must not contain groups or subscriptions:\n%s", appBuf.String())
	}
	var decodedApp models.Config
	if err := yaml.Unmarshal(appBuf.Bytes(), &decodedApp); err != nil {
		t.Fatalf("yaml.Unmarshal app config failed: %v\n%s", err, appBuf.String())
	}
	if decodedApp.ConfigVersion != "0.9.9" {
		t.Fatalf("ConfigVersion = %q, want 0.9.9", decodedApp.ConfigVersion)
	}
	if !reflect.DeepEqual(decodedApp.App, &appCfg) {
		t.Fatalf("App mismatch:\ngot:  %+v\nwant: %+v", decodedApp.App, &appCfg)
	}

	var rulesBuf bytes.Buffer
	if err := writeRulesYAML(&rulesBuf, "0.9.9", groups, subs); err != nil {
		t.Fatalf("writeRulesYAML: %v", err)
	}
	out := rulesBuf.String()
	for _, forbidden := range []string{"last_check", "1700000999", "last_update", "1700000000"} {
		if strings.Contains(out, forbidden) {
			t.Fatalf("rules.yaml must not contain %q", forbidden)
		}
	}
	if strings.Count(out, "fetch_interface:") != 1 {
		t.Fatalf("fetch_interface should be omitted when empty, got:\n%s", out)
	}

	var decoded models.RulesConfig
	if err := yaml.Unmarshal(rulesBuf.Bytes(), &decoded); err != nil {
		t.Fatalf("yaml.Unmarshal rules failed: %v\n%s", err, out)
	}
	if decoded.ConfigVersion != "0.9.9" {
		t.Fatalf("rules ConfigVersion = %q, want 0.9.9", decoded.ConfigVersion)
	}
	if decoded.Groups == nil || len(*decoded.Groups) != len(groups) {
		t.Fatalf("Groups len mismatch")
	}
	for i, want := range groups {
		got := (*decoded.Groups)[i]
		if got.ID != want.ID || got.Name != want.Name || got.Color != want.Color || got.Interface != want.Interface || got.Enable != want.Enable || got.Priority != want.Priority {
			t.Errorf("group[%d] header mismatch: got=%+v want=%+v", i, got, want)
		}
		if len(got.Rules) != len(want.Rules) {
			t.Fatalf("group[%d] rules len = %d, want %d", i, len(got.Rules), len(want.Rules))
		}
		for j, wr := range want.Rules {
			gr := got.Rules[j]
			if gr.ID != wr.ID || gr.Type != wr.Type || gr.Rule != wr.Rule || gr.Enable != wr.Enable {
				t.Errorf("group[%d].rule[%d] mismatch:\ngot:  %+v\nwant: %+v", i, j, gr, wr)
			}
		}
	}

	if decoded.Subscriptions == nil || len(*decoded.Subscriptions) != len(subs) {
		t.Fatalf("Subscriptions len mismatch")
	}
	for i, want := range subs {
		got := (*decoded.Subscriptions)[i]
		if got.ID != want.ID || got.Name != want.Name || got.Interface != want.Interface ||
			got.FetchInterface != want.FetchInterface || got.Enable != want.Enable || got.Priority != want.Priority ||
			got.URL != want.URL || got.Interval != want.Interval || got.LastUpdate != 0 || got.LastCheck != 0 || len(got.Rules) != 0 {
			t.Errorf("sub[%d] meta mismatch: got=%+v want=%+v", i, got, want)
		}
		if !slices.EqualFunc(got.Overrides, want.Overrides, models.SubscriptionOverride.Equal) {
			t.Errorf("sub[%d] overrides mismatch: got=%+v want=%+v", i, got.Overrides, want.Overrides)
		}
	}

	// Verify subscription cache round-trips every tricky string losslessly.
	cachePath := filepath.Join(t.TempDir(), "sub"+subCacheExt)
	var cacheBuf bytes.Buffer
	if err := writeSubscriptionCache(&cacheBuf, subs[0]); err != nil {
		t.Fatalf("writeSubscriptionCache: %v", err)
	}
	if err := os.WriteFile(cachePath, cacheBuf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	gotTS, gotBodyHash, gotRules, gotHash, err := readSubscriptionCache(cachePath)
	if err != nil {
		t.Fatalf("readSubscriptionCache: %v", err)
	}
	if gotBodyHash != subs[0].BodyHash {
		t.Errorf("cache bodyHash mismatch: got=%x want=%x", gotBodyHash, subs[0].BodyHash)
	}
	wantHash, err := hashSubscriptionCache(subs[0])
	if err != nil {
		t.Fatalf("hashSubscriptionCache: %v", err)
	}
	if gotHash != wantHash {
		t.Errorf("cache hash mismatch: got=%x want=%x", gotHash, wantHash)
	}
	if gotTS != subs[0].LastUpdate {
		t.Errorf("cache LastUpdate = %d, want %d", gotTS, subs[0].LastUpdate)
	}
	if len(gotRules) != len(subRules) {
		t.Fatalf("cache rules len = %d, want %d", len(gotRules), len(subRules))
	}
	for i, wr := range subRules {
		if *gotRules[i] != *wr {
			t.Errorf("cache rule[%d] mismatch: got=%+v want=%+v", i, gotRules[i], wr)
		}
	}
}

func TestWriteConfigYAMLEmpty(t *testing.T) {
	var buf bytes.Buffer
	if err := writeRulesYAML(&buf, "0.1.0", nil, nil); err != nil {
		t.Fatalf("writeRulesYAML: %v", err)
	}
	var decoded models.RulesConfig
	if err := yaml.Unmarshal(buf.Bytes(), &decoded); err != nil {
		t.Fatalf("yaml.Unmarshal: %v", err)
	}
	if decoded.Groups == nil || len(*decoded.Groups) != 0 {
		t.Errorf("Groups = %v, want empty slice", decoded.Groups)
	}
	if decoded.Subscriptions == nil || len(*decoded.Subscriptions) != 0 {
		t.Errorf("Subscriptions = %v, want empty slice", decoded.Subscriptions)
	}
}

func TestConfigYAMLDropsLegacyRuleNameOnSave(t *testing.T) {
	legacy := `configVersion: 0.9.9
groups:
- id: "12345678"
  name: MyGroup
  color: "#ffffff"
  interface: wg0
  enable: true
  rules:
  - id: "0a1b2c3d"
    name: legacy comment
    type: domain
    rule: example.com
    enable: true
subscriptions: []
`
	var decoded models.RulesConfig
	if err := yaml.Unmarshal([]byte(legacy), &decoded); err != nil {
		t.Fatalf("yaml.Unmarshal legacy rules: %v", err)
	}
	if decoded.Groups == nil || len(*decoded.Groups) != 1 || len((*decoded.Groups)[0].Rules) != 1 {
		t.Fatalf("unexpected decoded groups: %+v", decoded.Groups)
	}
	if got := (*decoded.Groups)[0].Rules[0]; got.Rule != "example.com" || !got.Enable {
		t.Fatalf("unexpected decoded rule: %+v", got)
	}

	var buf bytes.Buffer
	if err := writeRulesYAML(&buf, "0.9.9", *decoded.Groups, nil); err != nil {
		t.Fatalf("writeRulesYAML: %v", err)
	}
	out := buf.String()
	if strings.Contains(out, "legacy comment") {
		t.Fatalf("legacy rule name was written back:\n%s", out)
	}
	if strings.Count(out, "name:") != 1 {
		t.Fatalf("expected only group name key, got:\n%s", out)
	}
}

func TestWriteConfigYAMLSchemaInSync(t *testing.T) {
	yamlFields := func(typ reflect.Type) []string {
		var fields []string
		for i := 0; i < typ.NumField(); i++ {
			tag := typ.Field(i).Tag.Get("yaml")
			if tag == "" || tag == "-" {
				continue
			}
			fields = append(fields, tag)
		}
		return fields
	}

	cases := []struct {
		typ  reflect.Type
		want []string
	}{
		{reflect.TypeOf(models.Config{}), []string{"configVersion", "app"}},
		{reflect.TypeOf(models.RulesConfig{}), []string{"configVersion", "groups", "subscriptions"}},
		{reflect.TypeOf(models.Group{}), []string{"id", "name", "color", "interface", "enable", "priority", "rules"}},
		{reflect.TypeOf(models.Rule{}), []string{"id", "type", "rule", "enable"}},
		{reflect.TypeOf(models.Subscription{}), []string{"id", "name", "interface", "fetch_interface,omitempty", "enable", "priority", "url", "interval", "overrides,omitempty"}},
		{reflect.TypeOf(models.SubscriptionOverride{}), []string{"rule", "type,omitempty", "enable,omitempty"}},
		{reflect.TypeOf(models.SubscriptionRule{}), []string{"id", "rule", "type", "enable"}},
	}
	for _, tc := range cases {
		if got := yamlFields(tc.typ); !slices.Equal(got, tc.want) {
			t.Errorf("%s yaml fields changed: got=%v want=%v — update writeRulesYAML / config_cache.go", tc.typ.Name(), got, tc.want)
		}
	}
}

type failAfterWriter struct {
	remaining int
	err       error
}

func (w *failAfterWriter) Write(p []byte) (int, error) {
	if w.remaining <= 0 {
		return 0, w.err
	}
	if len(p) > w.remaining {
		n := w.remaining
		w.remaining = 0
		return n, w.err
	}
	w.remaining -= len(p)
	return len(p), nil
}

func TestWriteConfigYAMLPropagatesWriteError(t *testing.T) {
	rules := make([]*models.Rule, 5000)
	for i := range rules {
		rules[i] = &models.Rule{
			ID:     intID.ID{0, 0, byte(i >> 8), byte(i)},
			Rule:   fmt.Sprintf("sub%d.example.com", i),
			Type:   models.RuleTypeNamespace,
			Enable: true,
		}
	}
	groups := []*models.Group{{ID: intID.ID{1, 2, 3, 4}, Name: "Group", Rules: rules}}
	wantErr := errors.New("disk full")
	err := writeRulesYAML(&failAfterWriter{remaining: 100, err: wantErr}, "0.1.0", groups, nil)
	if !errors.Is(err, wantErr) {
		t.Fatalf("err = %v, want %v", err, wantErr)
	}
}

func TestWriteConfigYAMLStreamingAllocations(t *testing.T) {
	const n = 100_000
	groupRules := make([]*models.Rule, n)
	subRules := make([]*models.SubscriptionRule, n)
	for i := 0; i < n; i++ {
		id := intID.ID{byte(i >> 24), byte(i >> 16), byte(i >> 8), byte(i)}
		pattern := fmt.Sprintf("sub%d.example-domain-name.com", i)
		groupRules[i] = &models.Rule{ID: id, Rule: pattern, Type: models.RuleTypeNamespace, Enable: true}
		subRules[i] = &models.SubscriptionRule{ID: id, Rule: pattern, Type: models.RuleTypeNamespace, Enable: true}
	}
	groups := []*models.Group{{
		ID:        intID.ID{1, 2, 3, 4},
		Name:      "BigGroup",
		Color:     "#ffffff",
		Interface: "eth0",
		Enable:    true,
		Priority:  300,
		Rules:     groupRules,
	}}

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if err := writeRulesYAML(io.Discard, "0.1.0", groups, nil); err != nil {
		t.Fatalf("writeRulesYAML: %v", err)
	}
	runtime.ReadMemStats(&after)

	allocated := after.TotalAlloc - before.TotalAlloc
	t.Logf("100k rules writeRulesYAML TotalAlloc = %.1f KB", float64(allocated)/1024)
	if allocated > 512*1024 {
		t.Fatalf("writeRulesYAML allocated %d bytes for %d rules, want < 512 KB", allocated, n)
	}

	runtime.GC()
	runtime.ReadMemStats(&before)
	if err := writeSubscriptionCacheRaw(io.Discard, 1700000000, [32]byte{}, subRules); err != nil {
		t.Fatalf("writeSubscriptionCacheRaw: %v", err)
	}
	runtime.ReadMemStats(&after)

	cacheAlloc := after.TotalAlloc - before.TotalAlloc
	t.Logf("100k rules writeSubscriptionCacheRaw TotalAlloc = %.1f KB", float64(cacheAlloc)/1024)
	if cacheAlloc > 512*1024 {
		t.Fatalf("writeSubscriptionCacheRaw allocated %d bytes for %d rules, want < 512 KB", cacheAlloc, n)
	}
}
