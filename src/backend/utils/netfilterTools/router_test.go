//go:build testing

package netfilterTools

import (
	"bytes"
	"errors"
	"net"
	"reflect"
	"slices"
	"testing"

	"magitrickle/utils/iptables"

	"github.com/vishvananda/netlink"
)

func newTestRouter(t *testing.T) (*Router, *iptables.FakeIPTables) {
	t.Helper()

	fake := iptables.NewFakeIPTables(iptables.ProtocolIPv4)
	for _, hook := range routerHooks {
		fake.SetInitialRules(hook.table, hook.chain, [][]string{{"-j", "FOREIGN"}})
	}
	ipt := iptables.NewIPTables(fake)
	for _, hook := range routerHooks {
		if err := ipt.RegisterChainPatch(hook.table, hook.chain); err != nil {
			t.Fatal(err)
		}
	}

	nh := &Helper{ChainPrefix: "MT_", IPTables4: ipt}
	router := nh.Router("ROUTING")
	if err := router.Enable(); err != nil {
		t.Fatalf("Enable: %v", err)
	}
	return router, fake
}

func testRoute(nh *Helper, name string) *Route {
	return &Route{routeSet: newFakeSet(name), link: &fakeLink{chain: nh.ChainPrefix + name}, spec: RouteSpec{Name: name}}
}

func TestRouterHooksDispatchChain(t *testing.T) {
	_, fake := newTestRouter(t)

	for _, hook := range routerHooks {
		want := [][]string{{"-j", "FOREIGN"}, append(slices.Clone(hook.args), "-j", "MT_ROUTING")}
		if got := fake.GetRules(hook.table, hook.chain); !reflect.DeepEqual(got, want) {
			t.Errorf("%s %s = %v, want %v", hook.table, hook.chain, got, want)
		}
		if !fake.ChainExists(hook.table, "MT_ROUTING") {
			t.Errorf("%s MT_ROUTING does not exist", hook.table)
		}
	}
	if got := fake.GetRules("mangle", "PREROUTING")[1]; !reflect.DeepEqual(got, []string{"!", "-i", "lo", "-j", "MT_ROUTING"}) {
		t.Errorf("mangle PREROUTING jump = %v, want [! -i lo -j MT_ROUTING]", got)
	}
}

func TestRouterDispatchKeepsGivenOrder(t *testing.T) {
	router, fake := newTestRouter(t)
	sub := testRoute(router.nh, "s1")
	first := testRoute(router.nh, "g1")
	second := testRoute(router.nh, "g2")

	for _, order := range [][]*Route{
		{sub, first, second},
		{sub, second, first},
		{second},
	} {
		if err := router.dispatch(order); err != nil {
			t.Fatalf("dispatch: %v", err)
		}
		want := make([][]string, len(order))
		for i, route := range order {
			want[i] = []string{"-j", "MT_" + route.spec.Name}
		}
		for _, hook := range routerHooks {
			if got := fake.GetRules(hook.table, "MT_ROUTING"); !reflect.DeepEqual(got, want) {
				t.Errorf("%s MT_ROUTING = %v, want %v", hook.table, got, want)
			}
		}
	}
}

func TestRouterDisableRemovesDispatchChain(t *testing.T) {
	router, fake := newTestRouter(t)

	if err := router.Disable(); err != nil {
		t.Fatalf("Disable: %v", err)
	}
	for _, hook := range routerHooks {
		want := [][]string{{"-j", "FOREIGN"}}
		if got := fake.GetRules(hook.table, hook.chain); !reflect.DeepEqual(got, want) {
			t.Errorf("%s %s = %v, want %v", hook.table, hook.chain, got, want)
		}
		if fake.ChainExists(hook.table, "MT_ROUTING") {
			t.Errorf("%s MT_ROUTING still exists", hook.table)
		}
	}
	if _, err := router.Prepare(nil, nil); err != ErrRouterDisabled {
		t.Errorf("Prepare after Disable = %v, want ErrRouterDisabled", err)
	}
}

func TestRouterPrepareRejectsDuplicateNames(t *testing.T) {
	router, _ := newTestRouter(t)

	_, err := router.Prepare([]RouteSpec{{Name: "a"}, {Name: "a"}}, nil)
	if err == nil {
		t.Fatal("Prepare with duplicate names succeeded")
	}
}

// countingIPTables считает вызовы iptables-restore и умеет их проваливать.
type countingIPTables struct {
	*iptables.FakeIPTables
	restores int
	fail     bool
}

func (c *countingIPTables) Restore(data []byte) error {
	c.restores++
	if c.fail {
		return errors.New("restore failed")
	}
	return c.FakeIPTables.Restore(data)
}

func newCountingIPTables(t *testing.T, proto iptables.Protocol) (*iptables.IPTables, *countingIPTables) {
	t.Helper()
	exec := &countingIPTables{FakeIPTables: iptables.NewFakeIPTables(proto)}
	ipt := iptables.NewIPTables(exec)
	for _, hook := range routerHooks {
		if err := ipt.RegisterChainPatch(hook.table, hook.chain); err != nil {
			t.Fatal(err)
		}
	}
	return ipt, exec
}

func TestRouterDispatchSkipsUnchangedOrder(t *testing.T) {
	ipt, exec := newCountingIPTables(t, iptables.ProtocolIPv4)
	router := (&Helper{ChainPrefix: "MT_", IPTables4: ipt}).Router("ROUTING")
	if err := router.Enable(); err != nil {
		t.Fatal(err)
	}
	a, b := testRoute(router.nh, "a"), testRoute(router.nh, "b")

	if err := router.dispatch([]*Route{a, b}); err != nil {
		t.Fatal(err)
	}
	before := exec.restores
	if err := router.dispatch([]*Route{a, b}); err != nil {
		t.Fatal(err)
	}
	if exec.restores != before {
		t.Errorf("unchanged order caused %d iptables-restore calls", exec.restores-before)
	}

	if err := router.dispatch([]*Route{b, a}); err != nil {
		t.Fatal(err)
	}
	if exec.restores == before {
		t.Error("changed order did not reach iptables")
	}
}

func TestRouterDispatchRetriesAfterFailure(t *testing.T) {
	ipt, exec := newCountingIPTables(t, iptables.ProtocolIPv4)
	router := (&Helper{ChainPrefix: "MT_", IPTables4: ipt}).Router("ROUTING")
	if err := router.Enable(); err != nil {
		t.Fatal(err)
	}
	a := testRoute(router.nh, "a")

	exec.fail = true
	if err := router.dispatch([]*Route{a}); err == nil {
		t.Fatal("dispatch error = nil, want restore failure")
	}
	exec.fail = false
	if err := router.dispatch([]*Route{a}); err != nil {
		t.Fatal(err)
	}
	if got := exec.GetRules("mangle", "MT_ROUTING"); !reflect.DeepEqual(got, [][]string{{"-j", "MT_a"}}) {
		t.Errorf("MT_ROUTING after retry = %v", got)
	}
}

func TestRouterEnableRollsBackAllFamilies(t *testing.T) {
	ipt4, exec4 := newCountingIPTables(t, iptables.ProtocolIPv4)
	ipt6, exec6 := newCountingIPTables(t, iptables.ProtocolIPv6)
	exec6.fail = true
	router := (&Helper{ChainPrefix: "MT_", IPTables4: ipt4, IPTables6: ipt6}).Router("ROUTING")

	if err := router.Enable(); err == nil {
		t.Fatal("Enable error = nil, want ipv6 failure")
	}
	for _, hook := range routerHooks {
		if exec4.ChainExists(hook.table, "MT_ROUTING") {
			t.Errorf("ipv4 %s MT_ROUTING left after failed Enable", hook.table)
		}
		if got := exec4.GetRules(hook.table, hook.chain); len(got) != 0 {
			t.Errorf("ipv4 %s %s = %v, want no jumps", hook.table, hook.chain, got)
		}
	}
}

// fakeSet — ipset без ядра. Как и IPSet, при swap объект сохраняет своё
// содержимое, а имя получает чужое.
type fakeSet struct {
	name       string
	content    map[IPv4Subnet]IPSetTimeout
	enabled    bool
	failEnable bool
	failSwap   bool
}

func newFakeSet(name string) *fakeSet {
	return &fakeSet{name: name, content: make(map[IPv4Subnet]IPSetTimeout)}
}

func (s *fakeSet) AddIPv4Subnet(subnet IPv4Subnet, ttl IPSetTimeout) error {
	s.content[subnet] = ttl
	return nil
}
func (s *fakeSet) AddIPv6Subnet(IPv6Subnet, IPSetTimeout) error { return nil }
func (s *fakeSet) AddIPv4Batch(entries []IPv4Entry) error {
	for _, e := range entries {
		var t IPSetTimeout
		if e.Timeout != 0 {
			v := e.Timeout
			t = &v
		}
		s.content[e.Subnet] = t
	}
	return nil
}
func (s *fakeSet) AddIPv6Batch([]IPv6Entry) error { return nil }
func (s *fakeSet) AddIPv4Subnets(want map[IPv4Subnet]IPSetTimeout) error {
	for subnet, ttl := range want {
		s.content[subnet] = ttl
	}
	return nil
}
func (s *fakeSet) AddIPv6Subnets(map[IPv6Subnet]IPSetTimeout) error { return nil }

func (s *fakeSet) enable() error {
	if s.failEnable {
		return errors.New("enable failed")
	}
	s.enabled = true
	return nil
}

func (s *fakeSet) disable() error {
	s.enabled = false
	return nil
}

func (s *fakeSet) swap(other routeSet) error {
	o := other.(*fakeSet)
	if s.failSwap || o.failSwap {
		return errors.New("swap failed")
	}
	s.name, o.name = o.name, s.name
	return nil
}

func (s *fakeSet) has(subnet IPv4Subnet) bool {
	_, ok := s.content[subnet]
	return ok
}

// fakeLink — привязка к интерфейсу без ядра: только состояние и управляемые сбои.
type fakeLink struct {
	chain       string
	iface       string
	ipset       string
	mark        uint32
	enabled     bool
	failEnable  bool
	failDisable bool
	// onDisable вызывается при снятии.
	onDisable func()
}

func (l *fakeLink) chainName() string { return l.chain }
func (l *fakeLink) routeMark() uint32 { return l.mark }
func (l *fakeLink) routeIface() string {
	if l.iface != "" {
		return l.iface
	}
	return "wg0"
}
func (l *fakeLink) routeIPSet(proto iptables.Protocol) string {
	base := l.ipset
	if base == "" {
		base = "mt_" + l.chain
	}
	if proto == iptables.ProtocolIPv4 {
		return base + "_4"
	}
	return base + "_6"
}
func (l *fakeLink) setRouteGuard(bool) error                { return nil }
func (l *fakeLink) setDSCPMask(uint64)                      {}
func (l *fakeLink) linkUpHook(netlink.LinkUpdate) error     { return nil }
func (l *fakeLink) addrChangeHook(netlink.AddrUpdate) error { return nil }
func (l *fakeLink) refresh() error                          { return nil }

func (l *fakeLink) enable() error {
	if l.failEnable {
		return errors.New("enable failed")
	}
	l.enabled = true
	return nil
}

func (l *fakeLink) disable() error {
	if l.onDisable != nil {
		l.onDisable()
	}
	if l.failDisable {
		return errors.New("disable failed")
	}
	l.enabled = false
	return nil
}

// kernelRouter — Router на фейковом iptables с фейковыми маршрутами.
type kernelRouter struct {
	*Router
	fake *iptables.FakeIPTables
	// sets — ipset'ы по имени, под которым они созданы: <имя>-<слот>.
	sets map[string]*fakeSet
	// links — привязки по имени экземпляра: <имя>-<слот>.
	links map[string]*fakeLink
	// failEnable — интерфейсы, через которые маршрут не поднимается.
	failEnable map[string]bool
}

func newKernelRouter(t *testing.T) *kernelRouter {
	t.Helper()
	router, fake := newTestRouter(t)
	kr := &kernelRouter{Router: router, fake: fake, sets: map[string]*fakeSet{}, links: map[string]*fakeLink{}, failEnable: map[string]bool{}}
	router.newSet = func(name string) routeSet {
		s := newFakeSet(name)
		kr.sets[name] = s
		return s
	}
	router.newLink = func(name, iface string) routeLink {
		l := &fakeLink{chain: "MT_" + name, failEnable: kr.failEnable[iface]}
		kr.links[name] = l
		return l
	}
	return kr
}

func (kr *kernelRouter) apply(t *testing.T, specs ...RouteSpec) ([]*Route, error) {
	t.Helper()
	return kr.applyRefill(t, nil, specs...)
}

// applyRefill проводит обе фазы, а для не поднявшихся маршрутов оставляет
// прежние — как это делает routing.Table.
func (kr *kernelRouter) applyRefill(t *testing.T, refill map[string]bool, specs ...RouteSpec) ([]*Route, error) {
	t.Helper()
	routes, err := kr.Prepare(specs, refill)
	if routes == nil {
		return nil, err
	}
	active := kr.activeByName()
	var commit []*Route
	for i, route := range routes {
		if route == nil {
			route = active[specs[i].Name]
		}
		if route != nil {
			commit = append(commit, route)
		}
	}
	return routes, errors.Join(err, kr.Commit(commit))
}

// set возвращает ipset, который сейчас называется name (после swap имена
// обмениваются).
func (kr *kernelRouter) set(name string) *fakeSet {
	for _, s := range kr.sets {
		if s.name == name && s.enabled {
			return s
		}
	}
	return nil
}

func (kr *kernelRouter) dispatched() [][]string {
	return kr.fake.GetRules("mangle", "MT_ROUTING")
}

func jumps(chains ...string) [][]string {
	out := make([][]string, len(chains))
	for i, chain := range chains {
		out[i] = []string{"-j", chain}
	}
	return out
}

func TestRouterSwitchesInterfaceWithoutGap(t *testing.T) {
	kr := newKernelRouter(t)
	if _, err := kr.apply(t, RouteSpec{Name: "g", Interface: "wg0"}); err != nil {
		t.Fatal(err)
	}

	routes, err := kr.Prepare([]RouteSpec{{Name: "g", Interface: "wg1"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Новый экземпляр поднят рядом, а трафик ещё идёт по старому.
	if !kr.links["g-0"].enabled || !kr.links["g-1"].enabled {
		t.Fatal("both instances must be up between Prepare and Commit")
	}
	if got := kr.dispatched(); !reflect.DeepEqual(got, jumps("MT_g-0")) {
		t.Fatalf("dispatcher changed before Commit: %v", got)
	}
	if routes[0].spec.Interface != "wg1" {
		t.Fatalf("Prepare returned %+v, want the new instance", routes[0].spec)
	}

	if err := kr.Commit(routes); err != nil {
		t.Fatal(err)
	}
	if got := kr.dispatched(); !reflect.DeepEqual(got, jumps("MT_g-1")) {
		t.Fatalf("dispatcher after Commit = %v, want the new instance", got)
	}
	if kr.links["g-0"].enabled || kr.sets["g-0"].enabled {
		t.Error("old instance was not removed after Commit")
	}
}

func TestRouterKeepsOldRouteWhenNewOneFails(t *testing.T) {
	kr := newKernelRouter(t)
	if _, err := kr.apply(t, RouteSpec{Name: "g", Interface: "wg0"}); err != nil {
		t.Fatal(err)
	}
	kr.failEnable["broken"] = true

	routes, err := kr.apply(t, RouteSpec{Name: "g", Interface: "broken"})
	var routeErr *RouteError
	if !errors.As(err, &routeErr) || routeErr.Name != "g" {
		t.Fatalf("error = %v, want RouteError for g", err)
	}
	if routes[0] != nil {
		t.Error("failed route returned as prepared")
	}
	if got := kr.dispatched(); !reflect.DeepEqual(got, jumps("MT_g-0")) {
		t.Fatalf("dispatcher = %v, want the old instance kept", got)
	}
	if !kr.links["g-0"].enabled || !kr.sets["g-0"].enabled {
		t.Fatal("old instance was removed although the new one failed")
	}
	if kr.sets["g-1"].enabled {
		t.Error("ipset of the failed instance was left")
	}

	// Откат к прежнему интерфейсу возвращает действующий маршрут без пересоздания.
	back, err := kr.apply(t, RouteSpec{Name: "g", Interface: "wg0"})
	if err != nil {
		t.Fatal(err)
	}
	if back[0].slot != 0 {
		t.Error("rollback recreated the route instead of reusing the active one")
	}
}

func TestRouterSurvivesFailedRemovalOfOldRoute(t *testing.T) {
	kr := newKernelRouter(t)
	if _, err := kr.apply(t, RouteSpec{Name: "g", Interface: "wg0"}); err != nil {
		t.Fatal(err)
	}
	kr.links["g-0"].failDisable = true

	if _, err := kr.apply(t, RouteSpec{Name: "g", Interface: "wg1"}); err != nil {
		t.Fatalf("failed removal of the old instance broke the switch: %v", err)
	}
	if got := kr.dispatched(); !reflect.DeepEqual(got, jumps("MT_g-1")) {
		t.Fatalf("dispatcher = %v, want the new instance", got)
	}
	if !kr.links["g-1"].enabled {
		t.Error("new instance is not up")
	}
}

func TestRouterDropsUncommittedPrepare(t *testing.T) {
	kr := newKernelRouter(t)
	if _, err := kr.apply(t, RouteSpec{Name: "g", Interface: "wg0"}); err != nil {
		t.Fatal(err)
	}

	if _, err := kr.Prepare([]RouteSpec{{Name: "g", Interface: "wg1"}}, nil); err != nil {
		t.Fatal(err)
	}
	// Commit не случился; следующий Prepare снимает брошенный экземпляр.
	if _, err := kr.Prepare([]RouteSpec{{Name: "g", Interface: "wg0"}}, nil); err != nil {
		t.Fatal(err)
	}
	if kr.links["g-1"].enabled || kr.sets["g-1"].enabled {
		t.Error("uncommitted instance was left up")
	}
	if !kr.links["g-0"].enabled || !kr.sets["g-0"].enabled {
		t.Error("active instance was removed")
	}
}

func TestRouterRemovesRoutesNotCommitted(t *testing.T) {
	kr := newKernelRouter(t)
	if _, err := kr.apply(t, RouteSpec{Name: "a", Interface: "wg0"}, RouteSpec{Name: "b", Interface: "wg0"}); err != nil {
		t.Fatal(err)
	}
	if _, err := kr.apply(t, RouteSpec{Name: "b", Interface: "wg0"}); err != nil {
		t.Fatal(err)
	}

	if kr.links["a-0"].enabled || kr.sets["a-0"].enabled {
		t.Error("removed route is still up")
	}
	if got := kr.dispatched(); !reflect.DeepEqual(got, jumps("MT_b-0")) {
		t.Fatalf("dispatcher = %v, want only b", got)
	}
}

var (
	oldHost = IPv4Subnet{Address: [4]byte{1, 1, 1, 1}}
	newHost = IPv4Subnet{Address: [4]byte{2, 2, 2, 2}}
)

// refillScenario поднимает маршрут g со старым содержимым и готовит замену с
// новым. Возвращает действующий и подготовленный маршруты.
func refillScenario(t *testing.T, kr *kernelRouter) (live, staged *Route) {
	t.Helper()
	spec := RouteSpec{Name: "g", Interface: "wg0"}
	routes, err := kr.apply(t, spec)
	if err != nil {
		t.Fatal(err)
	}
	live = routes[0]
	_ = live.AddIPv4Subnet(oldHost, nil)

	routes, err = kr.Prepare([]RouteSpec{spec}, map[string]bool{"g": true})
	if err != nil {
		t.Fatal(err)
	}
	staged = routes[0]
	if staged == live {
		t.Fatal("refill returned the live route")
	}
	_ = staged.AddIPv4Subnet(newHost, nil)
	return live, staged
}

func TestRouterRefillReplacesContentOnlyOnCommit(t *testing.T) {
	kr := newKernelRouter(t)
	_, staged := refillScenario(t, kr)

	// До Commit трафик видит только старое содержимое.
	if kr.sets["g-0"].has(newHost) || !kr.sets["g-0"].has(oldHost) {
		t.Fatal("live ipset changed before Commit")
	}
	before := kr.fake.GetRules("mangle", "MT_g-0")

	if err := kr.Commit([]*Route{staged}); err != nil {
		t.Fatal(err)
	}
	// Под именем, на которое ссылаются правила, теперь новое содержимое.
	live := kr.set("g-0")
	if live == nil || !live.has(newHost) || live.has(oldHost) {
		t.Fatal("ipset referenced by rules does not have the new content")
	}
	if staged.routeSet != live {
		t.Error("committed route does not own the live ipset")
	}
	if got := kr.dispatched(); !reflect.DeepEqual(got, jumps("MT_g-0")) {
		t.Errorf("dispatcher = %v, want the same chain", got)
	}
	if !kr.links["g-0"].enabled {
		t.Error("link shared with the committed route was removed")
	}
	if !reflect.DeepEqual(kr.fake.GetRules("mangle", "MT_g-0"), before) {
		t.Error("refill touched iptables rules of the route")
	}
	// Старое содержимое (теперь под вторым именем) удалено.
	for _, set := range kr.sets {
		if set != staged.routeSet && set.enabled {
			t.Errorf("ipset %q with old content was left", set.name)
		}
	}
}

func TestRouterRefillIsUndoneWhenDispatchFails(t *testing.T) {
	ipt, exec := newCountingIPTables(t, iptables.ProtocolIPv4)
	router := (&Helper{ChainPrefix: "MT_", IPTables4: ipt}).Router("ROUTING")
	if err := router.Enable(); err != nil {
		t.Fatal(err)
	}
	kr := &kernelRouter{Router: router, sets: map[string]*fakeSet{}, links: map[string]*fakeLink{}, failEnable: map[string]bool{}}
	router.newSet = func(name string) routeSet { s := newFakeSet(name); kr.sets[name] = s; return s }
	router.newLink = func(name, iface string) routeLink { l := &fakeLink{chain: "MT_" + name}; kr.links[name] = l; return l }

	live, staged := refillScenario(t, kr)
	other, err := router.Prepare([]RouteSpec{{Name: "g", Interface: "wg0"}, {Name: "h", Interface: "wg0"}}, map[string]bool{"g": true})
	if err != nil {
		t.Fatal(err)
	}
	staged = other[0]
	_ = staged.AddIPv4Subnet(newHost, nil)

	// Новый маршрут h меняет диспетчер, и это не удаётся.
	exec.fail = true
	if err := router.Commit(other); err == nil {
		t.Fatal("Commit error = nil, want dispatch failure")
	}
	if !live.routeSet.(*fakeSet).has(oldHost) || live.routeSet.(*fakeSet).name != "g-0" {
		t.Error("live ipset content was not restored after a failed Commit")
	}
	if staged.routeSet.(*fakeSet).has(oldHost) {
		t.Error("staged route got the live content")
	}
}

func TestRouterRefillIsUndoneWhenSwapFails(t *testing.T) {
	kr := newKernelRouter(t)
	a, err := kr.apply(t, RouteSpec{Name: "a", Interface: "wg0"}, RouteSpec{Name: "b", Interface: "wg0"})
	if err != nil {
		t.Fatal(err)
	}
	_ = a[0].AddIPv4Subnet(oldHost, nil)

	routes, err := kr.Prepare([]RouteSpec{{Name: "a", Interface: "wg0"}, {Name: "b", Interface: "wg0"}}, map[string]bool{"a": true, "b": true})
	if err != nil {
		t.Fatal(err)
	}
	kr.sets["b-1"].failSwap = true
	if err := kr.Commit(routes); err == nil {
		t.Fatal("Commit error = nil, want swap failure")
	}
	if !kr.sets["a-0"].has(oldHost) || kr.sets["a-0"].name != "a-0" {
		t.Error("ipset swapped before the failure was not swapped back")
	}
}

func TestRouterDisableRemovesDispatcherBeforeRoutes(t *testing.T) {
	kr := newKernelRouter(t)
	if _, err := kr.apply(t, RouteSpec{Name: "a", Interface: "wg0"}, RouteSpec{Name: "b", Interface: "wg1"}); err != nil {
		t.Fatal(err)
	}
	// Заменяемое содержимое ждёт Commit — его ipset тоже должен сняться.
	if _, err := kr.Prepare([]RouteSpec{{Name: "a", Interface: "wg0"}, {Name: "b", Interface: "wg1"}}, map[string]bool{"a": true}); err != nil {
		t.Fatal(err)
	}
	for name, link := range kr.links {
		link.onDisable = func() {
			for _, hook := range routerHooks {
				if kr.fake.ChainExists(hook.table, "MT_ROUTING") {
					t.Errorf("route %s removed while %s MT_ROUTING still refers to it", name, hook.table)
				}
			}
		}
	}

	if err := kr.Disable(); err != nil {
		t.Fatal(err)
	}
	for name, link := range kr.links {
		if link.enabled {
			t.Errorf("link %s is still up", name)
		}
	}
	for name, set := range kr.sets {
		if set.enabled {
			t.Errorf("ipset %s is still up", name)
		}
	}
}

// stagedLink имитирует IPSetToLink.Enable/Disable: регистрирует изменения
// цепочек в iptables без вызова Commit.
type stagedLink struct {
	ipt     *iptables.IPTables
	chain   string
	enabled bool
}

func (l *stagedLink) chainName() string                       { return l.chain }
func (l *stagedLink) routeMark() uint32                       { return 0 }
func (l *stagedLink) routeIface() string                      { return "wg0" }
func (l *stagedLink) routeIPSet(iptables.Protocol) string     { return "mt_" + l.chain + "_4" }
func (l *stagedLink) setRouteGuard(bool) error                { return nil }
func (l *stagedLink) setDSCPMask(uint64)                      {}
func (l *stagedLink) linkUpHook(netlink.LinkUpdate) error     { return nil }
func (l *stagedLink) addrChangeHook(netlink.AddrUpdate) error { return nil }
func (l *stagedLink) refresh() error                          { return nil }

func (l *stagedLink) enable() error {
	for _, hook := range routerHooks {
		if err := l.ipt.RegisterChainOverride(hook.table, l.chain); err != nil {
			return err
		}
		if err := l.ipt.Append(hook.table, l.chain, "-j", "RETURN"); err != nil {
			return err
		}
	}
	l.enabled = true
	return nil
}

func (l *stagedLink) disable() error {
	for _, hook := range routerHooks {
		if err := l.ipt.RegisterChainDelete(hook.table, l.chain); err != nil {
			return err
		}
	}
	l.enabled = false
	return nil
}

func TestRouterBatchesIPTablesCommitAcrossManyRoutes(t *testing.T) {
	ipt, exec := newCountingIPTables(t, iptables.ProtocolIPv4)
	router := (&Helper{ChainPrefix: "MT_", IPTables4: ipt}).Router("ROUTING")
	if err := router.Enable(); err != nil {
		t.Fatal(err)
	}
	sets := map[string]*fakeSet{}
	links := map[string]*stagedLink{}
	router.newSet = func(name string) routeSet { s := newFakeSet(name); sets[name] = s; return s }
	router.newLink = func(name, iface string) routeLink {
		l := &stagedLink{ipt: ipt, chain: "MT_" + name}
		links[name] = l
		return l
	}

	specs := make([]RouteSpec, 10)
	for i := range specs {
		specs[i] = RouteSpec{Name: "r" + string(rune('a'+i)), Interface: "wg0"}
	}

	beforePrepare := exec.restores
	routes, err := router.Prepare(specs, nil)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if got := exec.restores - beforePrepare; got != 1 {
		t.Fatalf("Prepare for 10 routes caused %d iptables-restore calls, want 1", got)
	}
	if err := router.Commit(routes); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	// Removing all 10 routes: 1 restore in dispatch (empty MT_ROUTING) + 1 batched restore in release.
	beforeRemove := exec.restores
	if err := router.Commit(nil); err != nil {
		t.Fatalf("Commit(nil): %v", err)
	}
	if got := exec.restores - beforeRemove; got != 2 {
		t.Fatalf("removing 10 routes caused %d iptables-restore calls, want 2 (dispatch + batched release)", got)
	}
	for name, s := range sets {
		if s.enabled {
			t.Errorf("ipset %s still enabled after release", name)
		}
	}
}

func TestRouterPrepareRollsBackAllRoutesOnBatchCommitFailure(t *testing.T) {
	ipt, exec := newCountingIPTables(t, iptables.ProtocolIPv4)
	router := (&Helper{ChainPrefix: "MT_", IPTables4: ipt}).Router("ROUTING")
	if err := router.Enable(); err != nil {
		t.Fatal(err)
	}
	sets := map[string]*fakeSet{}
	links := map[string]*stagedLink{}
	router.newSet = func(name string) routeSet { s := newFakeSet(name); sets[name] = s; return s }
	router.newLink = func(name, iface string) routeLink {
		l := &stagedLink{ipt: ipt, chain: "MT_" + name}
		links[name] = l
		return l
	}

	exec.fail = true
	routes, err := router.Prepare([]RouteSpec{{Name: "a", Interface: "wg0"}, {Name: "b", Interface: "wg0"}}, nil)
	if err == nil {
		t.Fatal("Prepare error = nil, want commit failure")
	}
	for i, r := range routes {
		if r != nil {
			t.Errorf("routes[%d] != nil after failed batch commit", i)
		}
	}
	for name, s := range sets {
		if s.enabled {
			t.Errorf("ipset %s was not disabled after failed batch commit", name)
		}
	}
	for name, l := range links {
		if l.enabled {
			t.Errorf("link %s was not disabled after failed batch commit", name)
		}
	}
}

func TestRouterRawOutGuard(t *testing.T) {
	fake := iptables.NewFakeIPTables(iptables.ProtocolIPv4)
	for _, hook := range routerHooks {
		fake.SetInitialRules(hook.table, hook.chain, [][]string{{"-j", "FOREIGN"}})
	}
	fake.SetInitialRules("raw_out", "POSTROUTING", nil)

	ipt := iptables.NewIPTables(fake)
	for _, hook := range routerHooks {
		if err := ipt.RegisterChainPatch(hook.table, hook.chain); err != nil {
			t.Fatal(err)
		}
	}
	if err := ipt.RegisterChainPatch("raw_out", "POSTROUTING"); err != nil {
		t.Fatal(err)
	}

	nh := &Helper{ChainPrefix: "MT_", IPTables4: ipt, rawOut: [2]bool{true, false}}
	router := nh.Router("ROUTING")
	addrs := []net.Addr{
		&net.IPNet{IP: net.ParseIP("192.168.1.1"), Mask: net.CIDRMask(24, 32)},
		&net.IPNet{IP: net.ParseIP("192.168.10.121"), Mask: net.CIDRMask(24, 32)},
	}
	router.localAddrs = func() ([]net.Addr, error) { return addrs, nil }

	if err := router.Enable(); err != nil {
		t.Fatalf("Enable: %v", err)
	}
	if got := fake.GetRules("raw_out", "POSTROUTING"); !reflect.DeepEqual(got, [][]string{{"!", "-o", "lo", "-j", "MT_ROUTING"}}) {
		t.Fatalf("raw_out POSTROUTING = %v", got)
	}
	if got := fake.GetRules("raw_out", "MT_ROUTING"); !reflect.DeepEqual(got, [][]string{{"-j", "RETURN"}}) {
		t.Fatalf("empty raw_out MT_ROUTING = %v, want [[-j RETURN]]", got)
	}

	low := &Route{
		routeSet: newFakeSet("low"),
		link:     &fakeLink{chain: "MT_low-0", iface: "nwg0", ipset: "mt_low-0", mark: 0x4d616769},
		spec:     RouteSpec{Name: "low", Interface: "nwg0"},
	}
	high := &Route{
		routeSet: newFakeSet("high"),
		link:     &fakeLink{chain: "MT_high-0", iface: Blackhole, ipset: "mt_high-0", mark: 0x4d61676a},
		spec:     RouteSpec{Name: "high", Interface: Blackhole},
	}
	if err := router.dispatch([]*Route{low, high}); err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	// Highest priority (high / blackhole) must come before low (nwg0).
	wantDefault := [][]string{
		{"-m", "conntrack", "--ctdir", "REPLY", "-j", "RETURN"},
		{"-m", "conntrack", "--ctorigsrc", "192.168.1.1/32", "-j", "RETURN"},
		{"-m", "conntrack", "--ctorigsrc", "192.168.10.121/32", "-j", "RETURN"},
		{"-m", "set", "--match-set", "mt_high-0_4", "dst", "-j", "DROP"},
		{"-m", "set", "--match-set", "mt_low-0_4", "dst", "-o", "nwg0", "-m", "mark", "--mark", "0x4d616769", "-j", "RETURN"},
		{"-m", "set", "--match-set", "mt_low-0_4", "dst", "-j", "DROP"},
	}
	if got := fake.GetRules("raw_out", "MT_ROUTING"); !reflect.DeepEqual(got, wantDefault) {
		t.Fatalf("raw_out default =\n%v\nwant:\n%v", got, wantDefault)
	}

	// Changing local addresses refreshes raw_out even when policy filtering is off.
	router.active = []*Route{low, high}
	addrs = append(addrs, &net.IPNet{IP: net.ParseIP("10.0.0.2"), Mask: net.CIDRMask(24, 32)})
	if err := router.RefreshPolicy(); err != nil {
		t.Fatalf("RefreshPolicy: %v", err)
	}
	if got := fake.GetRules("raw_out", "MT_ROUTING"); !slices.ContainsFunc(got, func(r []string) bool {
		return reflect.DeepEqual(r, []string{"-m", "conntrack", "--ctorigsrc", "10.0.0.2/32", "-j", "RETURN"})
	}) {
		t.Fatalf("raw_out did not pick up new local addr: %v", got)
	}

	// Include policy mode only drops packets carrying policyMark or route mark.
	if err := router.SetPolicy(PolicyScope{Mode: PolicyTrafficInclude, Mark: 0x0ffffd00}); err != nil {
		t.Fatalf("SetPolicy include: %v", err)
	}
	wantInclude := [][]string{
		{"-m", "conntrack", "--ctdir", "REPLY", "-j", "RETURN"},
		{"-m", "conntrack", "--ctorigsrc", "10.0.0.2/32", "-j", "RETURN"},
		{"-m", "conntrack", "--ctorigsrc", "192.168.1.1/32", "-j", "RETURN"},
		{"-m", "conntrack", "--ctorigsrc", "192.168.10.121/32", "-j", "RETURN"},
		{"-m", "set", "--match-set", "mt_high-0_4", "dst", "-m", "mark", "--mark", "0xffffd00/0xfffffff", "-j", "DROP"},
		{"-m", "set", "--match-set", "mt_high-0_4", "dst", "-m", "mark", "--mark", "0x4d61676a", "-j", "DROP"},
		{"-m", "set", "--match-set", "mt_low-0_4", "dst", "-o", "nwg0", "-m", "mark", "--mark", "0x4d616769", "-j", "RETURN"},
		{"-m", "set", "--match-set", "mt_low-0_4", "dst", "-m", "mark", "--mark", "0xffffd00/0xfffffff", "-j", "DROP"},
		{"-m", "set", "--match-set", "mt_low-0_4", "dst", "-m", "mark", "--mark", "0x4d616769", "-j", "DROP"},
	}
	if got := fake.GetRules("raw_out", "MT_ROUTING"); !reflect.DeepEqual(got, wantInclude) {
		t.Fatalf("raw_out include =\n%v\nwant:\n%v", got, wantInclude)
	}

	// Disable unhooks and deletes raw_out MT_ROUTING cleanly.
	if err := router.Disable(); err != nil {
		t.Fatalf("Disable: %v", err)
	}
	if got := fake.GetRules("raw_out", "POSTROUTING"); len(got) != 0 {
		t.Errorf("raw_out POSTROUTING after Disable = %v, want empty", got)
	}
	if fake.ChainExists("raw_out", "MT_ROUTING") {
		t.Error("raw_out MT_ROUTING still exists after Disable")
	}
}

func TestRouterDSCPDispatchAndRawOut(t *testing.T) {
	fake := iptables.NewFakeIPTables(iptables.ProtocolIPv4)
	for _, hook := range routerHooks {
		fake.SetInitialRules(hook.table, hook.chain, nil)
	}
	fake.SetInitialRules("raw_out", "POSTROUTING", nil)
	ipt := iptables.NewIPTables(fake)
	for _, hook := range routerHooks {
		if err := ipt.RegisterChainPatch(hook.table, hook.chain); err != nil {
			t.Fatal(err)
		}
	}
	if err := ipt.RegisterChainPatch("raw_out", "POSTROUTING"); err != nil {
		t.Fatal(err)
	}

	nh := &Helper{ChainPrefix: "MT_", IPTables4: ipt, rawOut: [2]bool{true, false}}
	router := nh.Router("ROUTING")
	addrs := []net.Addr{
		&net.IPNet{IP: net.ParseIP("192.168.1.1"), Mask: net.CIDRMask(24, 32)},
	}
	router.localAddrs = func() ([]net.Addr, error) { return addrs, nil }
	if err := router.Enable(); err != nil {
		t.Fatalf("Enable: %v", err)
	}

	route := &Route{
		routeSet: newFakeSet("dscp"),
		link:     &fakeLink{chain: "MT_dscp-0", iface: "nwg0", ipset: "mt_dscp-0", mark: 0x4d616769},
		spec:     RouteSpec{Name: "dscp", Interface: "nwg0", DSCPMask: uint64(1 << 26)},
	}
	if err := router.dispatch([]*Route{route}); err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	router.active = []*Route{route}

	wantMangle := [][]string{
		{"-m", "conntrack", "--ctdir", "REPLY", "-j", "RETURN"},
		{"-d", "192.168.1.1/32", "-j", "RETURN"},
		{"-j", "MT_dscp-0"},
	}
	if got := fake.GetRules("mangle", "MT_ROUTING"); !reflect.DeepEqual(got, wantMangle) {
		t.Fatalf("mangle MT_ROUTING =\n%v\nwant:\n%v", got, wantMangle)
	}

	wantRawOut := [][]string{
		{"-m", "conntrack", "--ctdir", "REPLY", "-j", "RETURN"},
		{"-m", "conntrack", "--ctorigsrc", "192.168.1.1/32", "-j", "RETURN"},
		{"-d", "127.0.0.0/8", "-j", "RETURN"},
		{"-d", "169.254.0.0/16", "-j", "RETURN"},
		{"-d", "224.0.0.0/4", "-j", "RETURN"},
		{"-d", "240.0.0.0/4", "-j", "RETURN"},
		{"-o", "nwg0", "-m", "mark", "--mark", "0x4d616769", "-j", "RETURN"},
		{"-m", "set", "--match-set", "mt_dscp-0_4", "dst", "-o", "nwg0", "-m", "mark", "--mark", "0x4d616769", "-j", "RETURN"},
		{"-m", "set", "--match-set", "mt_dscp-0_4", "dst", "-j", "DROP"},
		{"-m", "dscp", "--dscp", "26", "-j", "DROP"},
	}
	if got := fake.GetRules("raw_out", "MT_ROUTING"); !reflect.DeepEqual(got, wantRawOut) {
		t.Fatalf("raw_out MT_ROUTING =\n%v\nwant:\n%v", got, wantRawOut)
	}

	// RefreshPolicy updates mangle local CIDR guard when router addresses change even with policy off.
	addrs = append(addrs, &net.IPNet{IP: net.ParseIP("10.0.0.1"), Mask: net.CIDRMask(24, 32)})
	if err := router.RefreshPolicy(); err != nil {
		t.Fatalf("RefreshPolicy: %v", err)
	}
	if got := fake.GetRules("mangle", "MT_ROUTING"); !slices.ContainsFunc(got, func(r []string) bool {
		return reflect.DeepEqual(r, []string{"-d", "10.0.0.1/32", "-j", "RETURN"})
	}) {
		t.Fatalf("mangle MT_ROUTING did not pick up new local addr: %v", got)
	}

	// Include mode scopes DSCP DROP to policy/route marks.
	if err := router.SetPolicy(PolicyScope{Mode: PolicyTrafficInclude, Mark: 0x0ffffd00}); err != nil {
		t.Fatalf("SetPolicy include: %v", err)
	}
	gotInclude := fake.GetRules("raw_out", "MT_ROUTING")
	if !slices.ContainsFunc(gotInclude, func(r []string) bool {
		return reflect.DeepEqual(r, []string{"-m", "dscp", "--dscp", "26", "-m", "mark", "--mark", "0xffffd00/0xfffffff", "-j", "DROP"})
	}) || !slices.ContainsFunc(gotInclude, func(r []string) bool {
		return reflect.DeepEqual(r, []string{"-m", "dscp", "--dscp", "26", "-m", "mark", "--mark", "0x4d616769", "-j", "DROP"})
	}) {
		t.Fatalf("raw_out include missing scoped DSCP drops: %v", gotInclude)
	}
}

func TestRouterMSSClamping(t *testing.T) {
	fake := iptables.NewFakeIPTables(iptables.ProtocolIPv4)
	for _, hook := range routerHooks {
		fake.SetInitialRules(hook.table, hook.chain, [][]string{{"-j", "FOREIGN"}})
	}
	fake.SetInitialRules("mangle", "FORWARD", [][]string{{"-j", "FOREIGN"}})
	ipt := iptables.NewIPTables(fake)
	for _, hook := range routerHooks {
		if err := ipt.RegisterChainPatch(hook.table, hook.chain); err != nil {
			t.Fatal(err)
		}
	}
	if err := ipt.RegisterChainPatch("mangle", "FORWARD"); err != nil {
		t.Fatal(err)
	}

	router := (&Helper{ChainPrefix: "MT_", IPTables4: ipt}).Router("ROUTING")
	if err := router.Enable(); err != nil {
		t.Fatalf("Enable: %v", err)
	}
	if got := fake.GetRules("mangle", "FORWARD"); !reflect.DeepEqual(got, [][]string{{"-j", "MT_MSS"}, {"-j", "FOREIGN"}}) {
		t.Fatalf("mangle FORWARD = %v", got)
	}

	routes := []*Route{
		{routeSet: newFakeSet("r1"), link: &fakeLink{chain: "MT_r1", iface: "wg1"}, spec: RouteSpec{Name: "r1", Interface: "wg1"}},
		{routeSet: newFakeSet("r2"), link: &fakeLink{chain: "MT_r2", iface: "wg0"}, spec: RouteSpec{Name: "r2", Interface: "wg0"}},
		{routeSet: newFakeSet("r3"), link: &fakeLink{chain: "MT_r3", iface: "wg1"}, spec: RouteSpec{Name: "r3", Interface: "wg1"}},
		{routeSet: newFakeSet("bh"), link: &fakeLink{chain: "MT_bh", iface: Blackhole}, spec: RouteSpec{Name: "bh", Interface: Blackhole}},
	}
	if err := router.dispatch(routes); err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	wantMSS := [][]string{
		{"-o", "wg0", "-p", "tcp", "-m", "tcp", "--tcp-flags", "SYN,RST", "SYN", "-j", "TCPMSS", "--clamp-mss-to-pmtu"},
		{"-o", "wg1", "-p", "tcp", "-m", "tcp", "--tcp-flags", "SYN,RST", "SYN", "-j", "TCPMSS", "--clamp-mss-to-pmtu"},
	}
	if got := fake.GetRules("mangle", "MT_MSS"); !reflect.DeepEqual(got, wantMSS) {
		t.Fatalf("mangle MT_MSS = %v, want %v", got, wantMSS)
	}

	if err := router.Disable(); err != nil {
		t.Fatalf("Disable: %v", err)
	}
	if got := fake.GetRules("mangle", "FORWARD"); !reflect.DeepEqual(got, [][]string{{"-j", "FOREIGN"}}) {
		t.Fatalf("mangle FORWARD after Disable = %v", got)
	}
	if fake.ChainExists("mangle", "MT_MSS") {
		t.Fatal("mangle MT_MSS still exists after Disable")
	}
}

type rejectTokenIPTables struct {
	*iptables.FakeIPTables
	reject []byte
}

func (r *rejectTokenIPTables) Restore(data []byte) error {
	if len(r.reject) > 0 && bytes.Contains(data, r.reject) {
		return errors.New("unsupported target")
	}
	return r.FakeIPTables.Restore(data)
}

func TestRouterMSSClampingFallback(t *testing.T) {
	t.Cleanup(iptables.SetCommitRetryDelay(0))

	exec := &rejectTokenIPTables{
		FakeIPTables: iptables.NewFakeIPTables(iptables.ProtocolIPv4),
		reject:       []byte("TCPMSS"),
	}
	ipt := iptables.NewIPTables(exec)
	for _, hook := range routerHooks {
		_ = ipt.RegisterChainPatch(hook.table, hook.chain)
	}
	_ = ipt.RegisterChainPatch("mangle", "FORWARD")

	router := (&Helper{ChainPrefix: "MT_", IPTables4: ipt}).Router("ROUTING")
	if err := router.Enable(); err != nil {
		t.Fatalf("Enable: %v", err)
	}
	route := &Route{routeSet: newFakeSet("r1"), link: &fakeLink{chain: "MT_r1", iface: "wg0"}, spec: RouteSpec{Name: "r1", Interface: "wg0"}}
	if err := router.dispatch([]*Route{route}); err != nil {
		t.Fatalf("dispatch without TCPMSS support failed: %v", err)
	}
	if !router.mssDisabled[iptables.ProtocolIPv4] {
		t.Fatal("expected mssDisabled[IPv4] = true after fallback")
	}
	if exec.ChainExists("mangle", "MT_MSS") {
		t.Fatal("mangle MT_MSS still exists after fallback")
	}
	if got := exec.GetRules("mangle", "MT_ROUTING"); !reflect.DeepEqual(got, [][]string{{"-j", "MT_r1"}}) {
		t.Fatalf("mangle MT_ROUTING = %v, want [[-j MT_r1]]", got)
	}
	if err := router.Disable(); err != nil {
		t.Fatalf("Disable after fallback: %v", err)
	}
}

func TestRouterMSSClampingRestoresStateWhenFallbackFails(t *testing.T) {
	t.Cleanup(iptables.SetCommitRetryDelay(0))

	exec := &rejectTokenIPTables{
		FakeIPTables: iptables.NewFakeIPTables(iptables.ProtocolIPv4),
	}
	ipt := iptables.NewIPTables(exec)
	for _, hook := range routerHooks {
		_ = ipt.RegisterChainPatch(hook.table, hook.chain)
	}
	_ = ipt.RegisterChainPatch("mangle", "FORWARD")

	router := (&Helper{ChainPrefix: "MT_", IPTables4: ipt}).Router("ROUTING")
	if err := router.Enable(); err != nil {
		t.Fatalf("Enable: %v", err)
	}
	route := &Route{routeSet: newFakeSet("r1"), link: &fakeLink{chain: "MT_r1", iface: "wg0"}, spec: RouteSpec{Name: "r1", Interface: "wg0"}}
	// Both the primary commit and the MSS fallback fail (unrelated error).
	exec.reject = []byte("MT_r1")
	if err := router.dispatch([]*Route{route}); err == nil {
		t.Fatal("dispatch unexpectedly succeeded")
	}
	if router.mssDisabled[iptables.ProtocolIPv4] {
		t.Fatal("mssDisabled set to true despite failed fallback commit")
	}
	// Once the transient failure clears, MSS jump and rules must still be present.
	exec.reject = nil
	if err := router.dispatch([]*Route{route}); err != nil {
		t.Fatalf("subsequent dispatch: %v", err)
	}
	if got := exec.GetRules("mangle", "FORWARD"); !reflect.DeepEqual(got, [][]string{{"-j", "MT_MSS"}}) {
		t.Fatalf("mangle FORWARD = %v, want [[-j MT_MSS]]", got)
	}
	if got := exec.GetRules("mangle", "MT_MSS"); len(got) != 1 {
		t.Fatalf("mangle MT_MSS = %v, want 1 rule", got)
	}
}
