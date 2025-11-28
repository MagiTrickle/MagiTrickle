package netfilterTools

import (
	"errors"
	"fmt"
	"net"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

type IPv4Subnet struct {
	Address [4]byte
	CIDR    uint8
}

func (subnet IPv4Subnet) String() string {
	if subnet.CIDR == 0 {
		return fmt.Sprintf("%d.%d.%d.%d", subnet.Address[0], subnet.Address[1], subnet.Address[2], subnet.Address[3])
	} else {
		return fmt.Sprintf("%d.%d.%d.%d/%d", subnet.Address[0], subnet.Address[1], subnet.Address[2], subnet.Address[3], subnet.CIDR)
	}
}

type IPv6Subnet struct {
	Address [16]byte
	CIDR    uint8
}

func (subnet IPv6Subnet) String() string {
	if subnet.CIDR == 0 {
		return fmt.Sprintf("%x:%x:%x:%x:%x:%x:%x:%x:%x:%x:%x:%x:%x:%x:%x:%x", subnet.Address[0], subnet.Address[1], subnet.Address[2], subnet.Address[3], subnet.Address[4], subnet.Address[5], subnet.Address[6], subnet.Address[7], subnet.Address[8], subnet.Address[9], subnet.Address[10], subnet.Address[11], subnet.Address[12], subnet.Address[13], subnet.Address[14], subnet.Address[15])
	} else {
		return fmt.Sprintf("%x:%x:%x:%x:%x:%x:%x:%x:%x:%x:%x:%x:%x:%x:%x:%x/%d", subnet.Address[0], subnet.Address[1], subnet.Address[2], subnet.Address[3], subnet.Address[4], subnet.Address[5], subnet.Address[6], subnet.Address[7], subnet.Address[8], subnet.Address[9], subnet.Address[10], subnet.Address[11], subnet.Address[12], subnet.Address[13], subnet.Address[14], subnet.Address[15], subnet.CIDR)
	}
}

type IPSetTimeout *uint32

var zeroTimeout = IPSetTimeout(new(uint32))

type IPSet struct {
	enabled atomic.Bool
	locker  sync.Mutex

	ipsetName string
}

func (r *IPSet) AddIPv4Subnet(subnet IPv4Subnet, timeout IPSetTimeout) error {
	r.locker.Lock()
	defer r.locker.Unlock()

	if !r.enabled.Load() {
		return nil
	}

	if timeout == nil {
		timeout = zeroTimeout
	}

	err := netlink.IpsetAdd(r.ipsetName+"_4", &netlink.IPSetEntry{
		IP:      subnet.Address[:],
		CIDR:    subnet.CIDR,
		Timeout: timeout,
		Replace: true,
	})
	if err != nil {
		return fmt.Errorf("failed to add address: %w", err)
	}

	return nil
}

func (r *IPSet) AddIPv6Subnet(subnet IPv6Subnet, timeout IPSetTimeout) error {
	r.locker.Lock()
	defer r.locker.Unlock()

	if !r.enabled.Load() {
		return nil
	}

	if timeout == nil {
		timeout = zeroTimeout
	}

	err := netlink.IpsetAdd(r.ipsetName+"_6", &netlink.IPSetEntry{
		IP:      subnet.Address[:],
		CIDR:    subnet.CIDR,
		Timeout: timeout,
		Replace: true,
	})
	if err != nil {
		return fmt.Errorf("failed to add address: %w", err)
	}

	return nil
}

func (r *IPSet) DelIPv4Subnet(subnet IPv4Subnet) error {
	r.locker.Lock()
	defer r.locker.Unlock()

	if !r.enabled.Load() {
		return nil
	}

	err := netlink.IpsetDel(r.ipsetName+"_4", &netlink.IPSetEntry{
		IP:   subnet.Address[:],
		CIDR: subnet.CIDR,
	})
	if err != nil {
		return fmt.Errorf("failed to delete address: %w", err)
	}

	return nil
}

func (r *IPSet) DelIPv6Subnet(subnet IPv6Subnet) error {
	r.locker.Lock()
	defer r.locker.Unlock()

	if !r.enabled.Load() {
		return nil
	}

	err := netlink.IpsetDel(r.ipsetName+"_6", &netlink.IPSetEntry{
		IP:   subnet.Address[:],
		CIDR: subnet.CIDR,
	})
	if err != nil {
		return fmt.Errorf("failed to delete address: %w", err)
	}

	return nil
}

func (r *IPSet) ListIPv4Subnets() (map[IPv4Subnet]IPSetTimeout, error) {
	r.locker.Lock()
	defer r.locker.Unlock()

	if !r.enabled.Load() {
		return nil, nil
	}

	addresses := make(map[IPv4Subnet]IPSetTimeout)

	list, err := netlink.IpsetList(r.ipsetName + "_4")
	if err != nil {
		return nil, err
	}
	for _, entry := range list.Entries {
		if len(entry.IP) != net.IPv4len {
			continue
		}
		subnet := IPv4Subnet{
			Address: [4]byte(entry.IP),
			CIDR:    entry.CIDR,
		}
		if entry.Timeout != nil && *entry.Timeout == 0 {
			addresses[subnet] = nil
		} else {
			addresses[subnet] = entry.Timeout
		}
	}

	return addresses, nil
}

func (r *IPSet) ListIPv6Subnets() (map[IPv6Subnet]IPSetTimeout, error) {
	r.locker.Lock()
	defer r.locker.Unlock()

	if !r.enabled.Load() {
		return nil, nil
	}

	addresses := make(map[IPv6Subnet]IPSetTimeout)

	list, err := netlink.IpsetList(r.ipsetName + "_6")
	if err != nil {
		return nil, err
	}
	for _, entry := range list.Entries {
		if len(entry.IP) != net.IPv6len {
			continue
		}
		subnet := IPv6Subnet{
			Address: [16]byte(entry.IP),
			CIDR:    entry.CIDR,
		}
		if entry.Timeout != nil && *entry.Timeout == 0 {
			addresses[subnet] = nil
		} else {
			addresses[subnet] = entry.Timeout
		}
	}

	return addresses, nil
}

func formatSubnet(addr []byte, cidr uint8) string {
	ip := net.IP(addr).String()
	if cidr == 0 {
		return ip
	}
	return fmt.Sprintf("%s/%d", ip, cidr)
}

func (r *IPSet) replaceSubnets(setName string, family string, subnets []string, timeouts []IPSetTimeout) error {
	var builder strings.Builder
	builder.WriteString(fmt.Sprintf("create %s hash:net family %s timeout 300 -exist\n", setName, family))
	builder.WriteString(fmt.Sprintf("flush %s\n", setName))

	for i, subnet := range subnets {
		if timeouts[i] == nil {
			builder.WriteString(fmt.Sprintf("add %s %s timeout 0 -exist\n", setName, subnet))
			continue
		}
		builder.WriteString(fmt.Sprintf("add %s %s timeout %d -exist\n", setName, subnet, *timeouts[i]))
	}

	cmd := exec.Command("ipset", "restore")
	cmd.Stdin = strings.NewReader(builder.String())
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("ipset restore failed: %w, output: %s", err, string(out))
	}
	return nil
}

func (r *IPSet) ReplaceIPv4Subnets(subnets map[IPv4Subnet]IPSetTimeout) error {
	r.locker.Lock()
	defer r.locker.Unlock()

	if !r.enabled.Load() {
		return nil
	}

	subnetStrings := make([]string, 0, len(subnets))
	timeouts := make([]IPSetTimeout, 0, len(subnets))
	for subnet, ttl := range subnets {
		subnetStrings = append(subnetStrings, formatSubnet(subnet.Address[:], subnet.CIDR))
		timeouts = append(timeouts, ttl)
	}

	return r.replaceSubnets(r.ipsetName+"_4", "inet", subnetStrings, timeouts)
}

func (r *IPSet) ReplaceIPv6Subnets(subnets map[IPv6Subnet]IPSetTimeout) error {
	r.locker.Lock()
	defer r.locker.Unlock()

	if !r.enabled.Load() {
		return nil
	}

	subnetStrings := make([]string, 0, len(subnets))
	timeouts := make([]IPSetTimeout, 0, len(subnets))
	for subnet, ttl := range subnets {
		subnetStrings = append(subnetStrings, formatSubnet(subnet.Address[:], subnet.CIDR))
		timeouts = append(timeouts, ttl)
	}

	return r.replaceSubnets(r.ipsetName+"_6", "inet6", subnetStrings, timeouts)
}

func (r *IPSet) ipsetCreate() error {
	create := func(name string, family uint8) error {
		err := netlink.IpsetCreate(name, "hash:net", netlink.IpsetCreateOptions{
			Timeout: func(i uint32) *uint32 { return &i }(300),
			Family:  family,
		})
		if err != nil && !errors.Is(err, unix.EEXIST) {
			return fmt.Errorf("failed to create ipset %s: %w", name, err)
		}
		if errors.Is(err, unix.EEXIST) {
			if flushErr := netlink.IpsetFlush(name); flushErr != nil {
				return fmt.Errorf("failed to flush ipset %s: %w", name, flushErr)
			}
		}
		return nil
	}

	if err := create(r.ipsetName+"_4", uint8(unix.AF_INET)); err != nil {
		return err
	}

	if err := create(r.ipsetName+"_6", uint8(unix.AF_INET6)); err != nil {
		return err
	}

	return nil
}

func (r *IPSet) ipsetDestroy() error {
	var errs []error

	if err := netlink.IpsetFlush(r.ipsetName + "_4"); err != nil && !errors.Is(err, unix.ENOENT) {
		errs = append(errs, err)
	}
	if err := netlink.IpsetFlush(r.ipsetName + "_6"); err != nil && !errors.Is(err, unix.ENOENT) {
		errs = append(errs, err)
	}

	if len(errs) > 0 {
		return fmt.Errorf("failed to flush ipsets: %w", errors.Join(errs...))
	}
	return nil
}

func (r *IPSet) enable() error {
	if !r.enabled.CompareAndSwap(false, true) {
		return nil
	}

	return r.ipsetCreate()
}

func (r *IPSet) Enable() error {
	r.locker.Lock()
	defer r.locker.Unlock()

	err := r.enable()
	if err != nil {
		r.disable()
	}

	return err
}

func (r *IPSet) disable() error {
	if !r.enabled.Load() {
		return nil
	}
	defer r.enabled.Store(false)

	return r.ipsetDestroy()
}

func (r *IPSet) Disable() error {
	r.locker.Lock()
	defer r.locker.Unlock()

	return r.disable()
}

func (nh *Helper) IPSet(name string) *IPSet {
	return &IPSet{
		ipsetName: nh.IpsetPrefix + name,
	}
}
