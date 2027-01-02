package models

import (
	"strings"
	"testing"
	"time"
)

func TestRule_IsMatch_Domain(t *testing.T) {
	rule := &Rule{
		Type: RuleTypeDomain,
		Rule: "example.com",
	}

	tests := []struct {
		domain string
		want   bool
	}{
		{"example.com", true},
		{"Example.COM", true},
		{"noexample.com", false},
		{"sub.example.com", false},
		{"example.com.ru", false},
		{"", false},
	}

	for _, tt := range tests {
		if got := rule.IsMatch(tt.domain); got != tt.want {
			t.Errorf("Rule{Type: %q, Rule: %q}.IsMatch(%q) = %v, want %v",
				rule.Type, rule.Rule, tt.domain, got, tt.want)
		}
	}
}

func TestRule_IsMatch_Namespace(t *testing.T) {
	rule := &Rule{
		Type: RuleTypeNamespace,
		Rule: "example.com",
	}

	tests := []struct {
		domain string
		want   bool
	}{
		{"example.com", true},
		{"Example.COM", true},
		{"sub.example.com", true},
		{"Sub.EXAMPLE.Com", true},
		{"deep.sub.example.com", true},
		{"noexample.com", false},
		{"notexample.com", false},
		{"example.com.ru", false},
		{"fakeexample.com", false},
		{"", false},
		{"com", false},
		{".example.com", true},
	}

	for _, tt := range tests {
		if got := rule.IsMatch(tt.domain); got != tt.want {
			t.Errorf("Rule{Type: %q, Rule: %q}.IsMatch(%q) = %v, want %v",
				rule.Type, rule.Rule, tt.domain, got, tt.want)
		}
	}
}

func TestRule_IsMatch_Namespace_Short(t *testing.T) {
	rule := &Rule{
		Type: RuleTypeNamespace,
		Rule: "ru",
	}

	tests := []struct {
		domain string
		want   bool
	}{
		{"ru", true},
		{"example.ru", true},
		{"sub.example.ru", true},
		{"ru.com", false},
		{"", false},
		{"r", false},
	}

	for _, tt := range tests {
		if got := rule.IsMatch(tt.domain); got != tt.want {
			t.Errorf("Rule{Type: %q, Rule: %q}.IsMatch(%q) = %v, want %v",
				rule.Type, rule.Rule, tt.domain, got, tt.want)
		}
	}
}

func TestRule_IsMatch_Wildcard(t *testing.T) {
	tests := []struct {
		pattern string
		domain  string
		want    bool
	}{
		{"ex*le.com", "example.com", true},
		{"ex*le.com", "exle.com", true},
		{"ex*le.com", "noexample.com", false},
		{"*.example.com", "sub.example.com", true},
		{"*.example.com", "example.com", false},
		{"*example*", "example.com", true},
		{"*example*", "myexamplesite.ru", true},
		{"test*.com", "test123.com", true},
		{"test??.com", "test12.com", true},
		{"test??.com", "test123.com", false},
		{"test.com", "test12.com", false},
		{"*", "", true},
		{"*", "anything.com", true},
		{"a*b*c", "abc", true},
		{"a*b*c", "aXbYbZc", true},
		{"a*b*c", "aXbYcZ", false},
		// Точка — обычный символ, а не «любой символ».
		{"*.google.com", "evilgoogle.com", false},
		{"*.google.com", "xgooglexcom", false},
		{"api.example.com", "apixexample-com", false},
		// '?' — ровно один символ.
		{"api?.x.com", "api.x.com", false},
		{"api?.x.com", "api1.x.com", true},
		{"API?.X.com", "api1.x.COM", true},
		{"*.Example.COM", "Sub.example.com", true},
		{"a?b", "ab", false},
		// Граничные случаи для быстрых форм compileWildcard (литерал, **, pre*suf перекрытие, *needle*).
		{"", "", true},
		{"", "a", false},
		{"**", "", true},
		{"**", "anything", true},
		{"foo*ob", "foob", false},
		{"foo*ob", "fooob", true},
		{"*NEEDLE*", "pre-needle-suf", true},
		{"*needle*", "PRE-NEEDLE-SUF", true},
		{"*needle*", "miss", false},
		{"prefix*", "PREFIX.example", true},
		{"prefix*", "xprefix", false},
	}

	for _, tt := range tests {
		rule := &Rule{
			Type: RuleTypeWildcard,
			Rule: tt.pattern,
		}
		if got := rule.IsMatch(tt.domain); got != tt.want {
			t.Errorf("Rule{Type: %q, Rule: %q}.IsMatch(%q) = %v, want %v",
				rule.Type, rule.Rule, tt.domain, got, tt.want)
		}
		if got := matchWildcard(tt.pattern, tt.domain); got != tt.want {
			t.Errorf("matchWildcard(%q, %q) = %v, want %v", tt.pattern, tt.domain, got, tt.want)
		}
	}
}

func TestRule_IsMatch_RegEx(t *testing.T) {
	tests := []struct {
		pattern string
		domain  string
		want    bool
	}{
		{"^ex[apm]{3}le.com$", "example.com", true},
		{"^ex[apm]{3}le.com$", "exapple.com", true},
		{"^ex[apm]{3}le.com$", "noexample.com", false},
		{"example", "example.com", true},     // частичное совпадение
		{"^example$", "example.com", false},  // полное совпадение
		{"(?i)EXAMPLE", "example.com", true}, // case insensitive (уже включено)
		{"\\d+\\.example", "123.example", true},
	}

	for _, tt := range tests {
		rule := &Rule{
			Type: RuleTypeRegEx,
			Rule: tt.pattern,
		}
		if got := rule.IsMatch(tt.domain); got != tt.want {
			t.Errorf("Rule{Type: %q, Rule: %q}.IsMatch(%q) = %v, want %v",
				rule.Type, rule.Rule, tt.domain, got, tt.want)
		}
	}
}

func TestRule_IsMatch_RegEx_Invalid(t *testing.T) {
	rule := &Rule{
		Type: RuleTypeRegEx,
		Rule: "[invalid(regex",
	}

	// Невалидный regex не должен матчить ничего
	if rule.IsMatch("anything") {
		t.Error("Invalid regex should not match anything")
	}

	// Проверяем что Compile возвращает ошибку
	if err := rule.Compile(); err == nil {
		t.Error("Compile() should return error for invalid regex")
	}
	if rule.compiled("anything") {
		t.Error("fallback compiled func should return false")
	}
}

func TestRule_IsMatch_CaseInsensitiveRule(t *testing.T) {
	tests := []struct {
		ruleType, rule, domain string
	}{
		{RuleTypeDomain, "Ya.Ru", "ya.ru"},
		{RuleTypeNamespace, "Ya.Ru", "mail.ya.ru"},
		{RuleTypeWildcard, "*.Ya.Ru", "mail.ya.ru"},
		{RuleTypeWildcard, "Api?.Ya.Ru", "api1.ya.ru"},
		{RuleTypeRegEx, `^Ya\.Ru$`, "ya.ru"},
	}
	for _, tt := range tests {
		rule := &Rule{Type: tt.ruleType, Rule: tt.rule}
		if !rule.IsMatch(tt.domain) {
			t.Errorf("Rule{Type: %q, Rule: %q}.IsMatch(%q) = false, want true", tt.ruleType, tt.rule, tt.domain)
		}
	}
}

func TestRule_IsMatch_UnknownType(t *testing.T) {
	rule := &Rule{
		Type: "unknown",
		Rule: "example.com",
	}

	if rule.IsMatch("example.com") {
		t.Error("Unknown rule type should not match anything")
	}
}

func TestParseDSCP(t *testing.T) {
	valid := []struct {
		in   string
		want uint8
	}{
		{"1", 1},
		{"26", 26},
		{"46", 46},
		{"63", 63},
		{"EF", 46},
		{"ef", 46},
		{"AF31", 26},
		{"cs1", 8},
		{"CS7", 56},
		{"VA", 44},
		{"le", 1},
	}
	for _, tc := range valid {
		got, ok := ParseDSCP(tc.in)
		if !ok || got != tc.want {
			t.Errorf("ParseDSCP(%q) = (%d, %v), want (%d, true)", tc.in, got, ok, tc.want)
		}
	}

	invalid := []string{"", "0", "00", "01", "64", "-1", "+1", " 46", "46 ", "cs0", "be", "af99", "abc"}
	for _, in := range invalid {
		if got, ok := ParseDSCP(in); ok {
			t.Errorf("ParseDSCP(%q) = (%d, true), want false", in, got)
		}
	}

	if (&Rule{Type: RuleTypeDSCP, Rule: "46"}).IsMatch("example.com") {
		t.Error("DSCP rule must not match domain names")
	}
}

// Бенчмарки

func BenchmarkRule_IsMatch_Domain(b *testing.B) {
	rule := &Rule{Type: RuleTypeDomain, Rule: "example.com"}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rule.IsMatch("example.com")
	}
}

func BenchmarkRule_IsMatch_Namespace(b *testing.B) {
	rule := &Rule{Type: RuleTypeNamespace, Rule: "example.com"}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rule.IsMatch("sub.example.com")
	}
}

func BenchmarkRule_IsMatch_Namespace_NoMatch(b *testing.B) {
	rule := &Rule{Type: RuleTypeNamespace, Rule: "example.com"}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rule.IsMatch("notexample.com")
	}
}

func BenchmarkRule_IsMatch_Wildcard(b *testing.B) {
	rule := &Rule{Type: RuleTypeWildcard, Rule: "*.example.com"}
	rule.Compile()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rule.IsMatch("sub.example.com")
	}
}

func BenchmarkRule_IsMatch_Wildcard_NoCompile(b *testing.B) {
	rule := &Rule{Type: RuleTypeWildcard, Rule: "*.example.com"}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rule.IsMatch("sub.example.com")
	}
}

func BenchmarkRule_IsMatch_RegEx(b *testing.B) {
	rule := &Rule{Type: RuleTypeRegEx, Rule: "^.*\\.example\\.com$"}
	rule.Compile()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rule.IsMatch("sub.example.com")
	}
}

func BenchmarkRule_IsMatch_RegEx_NoCompile(b *testing.B) {
	rule := &Rule{Type: RuleTypeRegEx, Rule: "^.*\\.example\\.com$"}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rule.IsMatch("sub.example.com")
	}
}

func TestRule_IsMatch_RegEx_MatchTimeout(t *testing.T) {
	rule := &Rule{Type: RuleTypeRegEx, Rule: `^(a+)+$`}
	if err := rule.Compile(); err != nil {
		t.Fatalf("Compile: %v", err)
	}
	start := time.Now()
	// Evil input that triggers exponential backtracking without a timeout.
	if rule.IsMatch(strings.Repeat("a", 30) + "!") {
		t.Fatal("expected backtracking pattern not to match")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("IsMatch took %v, expected bounded timeout", elapsed)
	}
}
