package netfilterTools

import (
	"errors"
	"testing"
	"time"

	"magitrickle/utils/iptables"
)

type stubIPTablesExec struct {
	proto      iptables.Protocol
	saveErr    error
	restoreErr error
	probed     bool
}

func (s *stubIPTablesExec) Proto() iptables.Protocol { return s.proto }
func (s *stubIPTablesExec) Save() ([]byte, error) {
	s.probed = true
	return nil, s.saveErr
}
func (s *stubIPTablesExec) Restore([]byte) error {
	s.probed = true
	return s.restoreErr
}

func TestNewRejectsShortPrefixes(t *testing.T) {
	tests := []struct {
		name         string
		chain, ipset string
		wantErr      bool
	}{
		{"defaults", "MT_", "mt_", false},
		{"longer", "MAGI_", "magi_", false},
		{"empty chain prefix", "", "mt_", true},
		{"empty ipset prefix", "MT_", "", true},
		{"two characters in chain prefix", "MT", "mt_", true},
		{"two characters in ipset prefix", "MT_", "mt", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h, err := New(tc.chain, tc.ipset, true, true, 1000)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if err != nil && h != nil {
				t.Error("helper returned together with an error")
			}
		})
	}
}

func TestNewHelperIPv6Fallback(t *testing.T) {
	t.Run("disables IPv6 when nat table is missing", func(t *testing.T) {
		ipt4 := iptables.NewIPTables(&stubIPTablesExec{proto: iptables.ProtocolIPv4})
		ipt6 := iptables.NewIPTables(&stubIPTablesExec{
			proto:      iptables.ProtocolIPv6,
			restoreErr: errors.New("ip6tables-restore: unable to initialize table 'nat'"),
		})
		h, err := newHelper("MT_", "mt_", ipt4, ipt6, 1000)
		if err != nil {
			t.Fatalf("newHelper() = %v, want nil", err)
		}
		if h.IPTables4 == nil {
			t.Error("IPTables4 = nil, want non-nil")
		}
		if h.IPTables6 != nil {
			t.Error("IPTables6 != nil, want nil fallback")
		}
	})

	t.Run("disables IPv6 when ip6tables-save is missing", func(t *testing.T) {
		ipt4 := iptables.NewIPTables(&stubIPTablesExec{proto: iptables.ProtocolIPv4})
		ipt6 := iptables.NewIPTables(&stubIPTablesExec{
			proto:   iptables.ProtocolIPv6,
			saveErr: errors.New("exec: \"ip6tables-save\": executable file not found"),
		})
		h, err := newHelper("MT_", "mt_", ipt4, ipt6, 1000)
		if err != nil {
			t.Fatalf("newHelper() = %v, want nil", err)
		}
		if h.IPTables6 != nil {
			t.Error("IPTables6 != nil, want nil fallback")
		}
	})

	t.Run("returns error when IPv6 is unavailable and IPv4 is disabled", func(t *testing.T) {
		ipt6 := iptables.NewIPTables(&stubIPTablesExec{
			proto:      iptables.ProtocolIPv6,
			restoreErr: errors.New("unable to initialize table 'nat'"),
		})
		if _, err := newHelper("MT_", "mt_", nil, ipt6, 1000); err == nil {
			t.Fatal("newHelper() = nil, want error")
		}
	})

	t.Run("keeps IPv6 when probe succeeds", func(t *testing.T) {
		ipt4 := iptables.NewIPTables(&stubIPTablesExec{proto: iptables.ProtocolIPv4})
		exec6 := &stubIPTablesExec{proto: iptables.ProtocolIPv6}
		h, err := newHelper("MT_", "mt_", ipt4, iptables.NewIPTables(exec6), 1000)
		if err != nil {
			t.Fatalf("newHelper() = %v, want nil", err)
		}
		if !exec6.probed {
			t.Error("IPv6 was not probed")
		}
		if h.IPTables6 == nil {
			t.Error("IPTables6 = nil, want non-nil")
		}
	})
}

func TestHelperCloseWaitsForNetlinkUsers(t *testing.T) {
	nh := &Helper{}
	nh.initNetlink()
	_, release := nh.nl()
	closed := make(chan struct{})
	go func() {
		nh.Close()
		close(closed)
	}()
	select {
	case <-closed:
		t.Fatal("Close returned while the netlink handle was in use")
	case <-time.After(50 * time.Millisecond):
	}
	release()
	<-closed

	h, release := nh.nl()
	defer release()
	if h != defaultNetlinkHandle {
		t.Error("nl() after Close must fall back to per-call sockets")
	}
}
