//go:build testing

package iptables

import (
	"errors"
	"reflect"
	"testing"
)

type stubSaveExec struct {
	proto      Protocol
	saveData   []byte
	saveErr    error
	restoreErr error
	restores   int
	failFirst  int
}

func (s *stubSaveExec) Proto() Protocol        { return s.proto }
func (s *stubSaveExec) Save() ([]byte, error)  { return s.saveData, s.saveErr }
func (s *stubSaveExec) Restore([]byte) error {
	s.restores++
	if s.restores <= s.failFirst {
		return errors.New("restore failed")
	}
	return s.restoreErr
}

func TestChainOverrideInsertDeleteAndAppendLive(t *testing.T) {
	restore := SetCommitRetryDelay(0)
	defer restore()

	fake := NewFakeIPTables(ProtocolIPv4)
	ipt := NewIPTables(fake)
	_ = ipt.RegisterChainOverride("nat", "C")
	_ = ipt.Append("nat", "C", "-j", "A")
	_ = ipt.Append("nat", "C", "-j", "C")
	// Insert at middle (2), out of bounds (0, 99 ignored), and Delete existing & missing.
	_ = ipt.Insert("nat", "C", 2, "-j", "B")
	_ = ipt.Insert("nat", "C", 0, "-j", "NOPE")
	_ = ipt.Insert("nat", "C", 99, "-j", "NOPE")
	_ = ipt.Delete("nat", "C", "-j", "MISSING")
	_ = ipt.Delete("nat", "C", "-j", "B")
	if err := ipt.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := fake.GetRules("nat", "C"); !reflect.DeepEqual(got, [][]string{{"-j", "A"}, {"-j", "C"}}) {
		t.Fatalf("chain C = %v", got)
	}

	// AppendLive: uninitialized chain -> ErrChainNotInitialized.
	if err := ipt.AppendLive("nat", "NOPE", [][]string{{"-j", "X"}}); !errors.Is(err, ErrChainNotInitialized) {
		t.Fatalf("AppendLive uninit = %v", err)
	}

	// AppendLive fast-path succeeds without full Commit.
	if err := ipt.AppendLive("nat", "C", [][]string{{"-j", "D"}}); err != nil {
		t.Fatalf("AppendLive: %v", err)
	}
	if got := fake.GetRules("nat", "C"); !reflect.DeepEqual(got, [][]string{{"-j", "A"}, {"-j", "C"}, {"-j", "D"}}) {
		t.Fatalf("after AppendLive = %v", got)
	}

	// AppendLive falls back to full Commit if direct Restore fails, and truncates if Commit also fails.
	flaky := &flakyExecutable{FakeIPTables: NewFakeIPTables(ProtocolIPv4), failures: 1}
	ipt2 := NewIPTables(flaky)
	_ = ipt2.SetChain("nat", "LIVE", [][]string{{"-j", "R1"}})
	if err := ipt2.AppendLive("nat", "LIVE", [][]string{{"-j", "R2"}}); err != nil {
		t.Fatalf("AppendLive fallback = %v", err)
	}
	if got := flaky.GetRules("nat", "LIVE"); !reflect.DeepEqual(got, [][]string{{"-j", "R1"}, {"-j", "R2"}}) {
		t.Fatalf("after fallback = %v", got)
	}

	alwaysFail := &stubSaveExec{proto: ProtocolIPv6, saveData: []byte("*nat\n:LIVE - [0:0]\nCOMMIT\n"), restoreErr: errors.New("boom")}
	ipt3 := NewIPTables(alwaysFail)
	_ = ipt3.SetChain("nat", "LIVE", [][]string{{"-j", "R1"}})
	if err := ipt3.AppendLive("nat", "LIVE", [][]string{{"-j", "R2"}}); err == nil {
		t.Fatal("AppendLive with always-failing Restore succeeded")
	}
	// Verify truncate rolled back R2 from registered override rules.
	if got := len(ipt3.rules["nat"]["LIVE"].(*chainOverride).rules); got != 1 {
		t.Fatalf("override rules after failed AppendLive = %d, want 1", got)
	}
}

func TestGetCurrentRulesParseErrors(t *testing.T) {
	// Save error propagated.
	if _, err := NewIPTables(&stubSaveExec{saveErr: errors.New("no binary")}).GetCurrentRules(); err == nil {
		t.Fatal("Save error ignored")
	}

	// Valid input with comments & blank lines.
	valid := "# header\n\n*filter\n:INPUT ACCEPT [0:0]\n:EMPTY\n-A INPUT -j ACCEPT\nCOMMIT\n"
	rules, err := NewIPTables(&stubSaveExec{saveData: []byte(valid)}).GetCurrentRules()
	if err != nil || len(rules["filter"]["INPUT"]) != 1 || rules["filter"]["EMPTY"] == nil {
		t.Fatalf("valid parse = (%v, %v)", rules, err)
	}

	// Invalid inputs.
	for name, input := range map[string]string{
		"empty chain":     "*filter\n: \nCOMMIT\n",
		"rule no table":   "-A INPUT -j ACCEPT\n",
		"short rule":      "*filter\n-A\n",
		"short command":   "*filter\n- INPUT\n",
		"unknown command": "*filter\n-Z INPUT\n",
		"unknown line":    "GARBAGE\n",
	} {
		if _, err := NewIPTables(&stubSaveExec{saveData: []byte(input)}).GetCurrentRules(); err == nil {
			t.Errorf("%s: GetCurrentRules succeeded", name)
		}
	}

	// Rule.Contains check
	r := ruleFromStrings([]string{"-j", "MT_ROUTING"})
	if !r.Contains("-j MT_") || r.Contains("NOPE") {
		t.Error("Rule.Contains mismatch")
	}

	// Commit propagates GetCurrentRules error.
	restore := SetCommitRetryDelay(0)
	defer restore()
	iptErr := NewIPTables(&stubSaveExec{saveErr: errors.New("save boom")})
	if err := iptErr.Commit(); err == nil {
		t.Fatal("Commit with Save error succeeded")
	}

	// chainPatch last-write-wins compacts earlier rule (shiftedIdx != idx).
	fake := NewFakeIPTables(ProtocolIPv4)
	ipt := NewIPTables(fake)
	_ = ipt.RegisterChainPatch("filter", "FORWARD")
	_ = ipt.Append("filter", "FORWARD", "-j", "A")
	_ = ipt.Append("filter", "FORWARD", "-j", "B")
	_ = ipt.Append("filter", "FORWARD", "-j", "A")
	if err := ipt.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := fake.GetRules("filter", "FORWARD"); !reflect.DeepEqual(got, [][]string{{"-j", "B"}, {"-j", "A"}}) {
		t.Fatalf("compacted chainPatch = %v", got)
	}

	// FakeIPTables.Restore edge/error cases.
	f := NewFakeIPTables(ProtocolIPv4)
	if err := f.Restore([]byte("# comment\n*filter\n:C - [0:0]\n-I C 99 -j ACCEPT\nCOMMIT\n")); err != nil {
		t.Fatalf("FakeIPTables.Restore valid: %v", err)
	}
	for name, bad := range map[string]string{
		"empty chain":     "*filter\n:\n",
		"outside table":   "-A INPUT -j ACCEPT\n",
		"short rule":      "*filter\n-A\n",
		"short insert":    "*filter\n-I C\n",
		"bad insert pos":  "*filter\n-I C 0 -j ACCEPT\n",
		"delete missing":  "*filter\n-D C -j DROP\n",
		"delete nonempty": "*filter\n-X C\n",
		"unknown cmd":     "*filter\n-Z C\n",
		"unknown line":    "GARBAGE\n",
	} {
		if err := f.Restore([]byte(bad)); err == nil {
			t.Errorf("FakeIPTables.Restore(%s) succeeded", name)
		}
	}
}
