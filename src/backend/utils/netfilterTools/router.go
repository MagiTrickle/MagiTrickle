package netfilterTools

import (
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"sync"

	"magitrickle/utils/iptables"

	"github.com/rs/zerolog/log"
	"github.com/vishvananda/netlink"
)

var ErrRouterDisabled = errors.New("router is disabled")

// RouteError — маршрут Name поднять не удалось. Остальные маршруты при
// этом подготовлены.
type RouteError struct {
	Name string
	Err  error
}

func (e *RouteError) Error() string {
	return fmt.Sprintf("failed to enable route %s: %v", e.Name, e.Err)
}

func (e *RouteError) Unwrap() error {
	return e.Err
}

// Встроенные цепочки, из которых Router вызывает цепочки маршрутов.
// В mangle PREROUTING исключаем lo: локальный трафик роутера на 127.0.0.1/::1
// не должен попадать в маршрутизацию, даже если этот адрес оказался в ipset.
var routerHooks = []struct {
	table, chain string
	args         []string
}{
	{"filter", "FORWARD", nil},
	{"mangle", "PREROUTING", []string{"!", "-i", "lo"}},
	{"nat", "POSTROUTING", nil},
}

// RouteSpec описывает маршрут: трафик на адреса из ipset Name уходит в
// интерфейс Interface. Name должен быть уникален в пределах Router.
type RouteSpec struct {
	Name      string
	Interface string
	DSCPMask  uint64
}

// routeSet — ipset маршрута. Наполняется только добавлением: маршрут с
// другим содержимым получает новый ipset (см. Router).
type routeSet interface {
	AddIPv4Subnet(subnet IPv4Subnet, ttl IPSetTimeout) error
	AddIPv6Subnet(subnet IPv6Subnet, ttl IPSetTimeout) error
	AddIPv4Batch(entries []IPv4Entry) error
	AddIPv6Batch(entries []IPv6Entry) error
	AddIPv4Subnets(want map[IPv4Subnet]IPSetTimeout) error
	AddIPv6Subnets(want map[IPv6Subnet]IPSetTimeout) error

	enable() error
	disable() error
	// swap атомарно обменивает содержимое двух наборов (см. IPSet.Swap).
	swap(other routeSet) error
}

// routeLink — привязка ipset маршрута к интерфейсу: цепочки iptables,
// правило и таблица маршрутизации.
type routeLink interface {
	enable() error
	disable() error
	chainName() string
	routeMark() uint32
	routeIface() string
	routeIPSet(proto iptables.Protocol) string
	setRouteGuard(enabled bool) error
	setDSCPMask(mask uint64)
	linkUpHook(event netlink.LinkUpdate) error
	addrChangeHook(event netlink.AddrUpdate) error
	refresh() error
}

// Route — поднятый маршрут. Через него наполняется ipset; после снятия
// маршрута все операции становятся пустыми.
type Route struct {
	routeSet
	link routeLink
	spec RouteSpec
	slot int
	// replaces — действующий маршрут, содержимое которого этот заменит при
	// Commit. Привязка к интерфейсу у них общая, свой у этого только ipset.
	replaces *Route
}

// netlinkSet — ipset в настоящем ядре.
type netlinkSet struct{ *IPSet }

// enable создаёт ipset. ipset с тем же именем, оставшийся от прошлых
// запусков, пересоздаётся.
func (s netlinkSet) enable() error  { return s.IPSet.Enable() }
func (s netlinkSet) disable() error { return s.IPSet.Disable() }
func (s netlinkSet) swap(other routeSet) error {
	return s.IPSet.Swap(other.(netlinkSet).IPSet)
}

// netlinkLink — привязка к интерфейсу в настоящем ядре. Остатки прошлых
// запусков здесь не чистятся: цепочки убирает CleanIPTables при старте.
type netlinkLink struct{ *IPSetToLink }

func (l netlinkLink) enable() error                  { return l.IPSetToLink.Enable() }
func (l netlinkLink) disable() error                 { return l.IPSetToLink.Disable() }
func (l netlinkLink) chainName() string                          { return l.IPSetToLink.ChainName() }
func (l netlinkLink) routeMark() uint32                          { return l.IPSetToLink.Mark() }
func (l netlinkLink) routeIface() string                         { return l.IPSetToLink.IfaceName() }
func (l netlinkLink) routeIPSet(proto iptables.Protocol) string  { return l.IPSetToLink.IPSetName(proto) }
func (l netlinkLink) setRouteGuard(enabled bool) error           { return l.IPSetToLink.SetRouteGuard(enabled) }
func (l netlinkLink) setDSCPMask(mask uint64)                    { l.IPSetToLink.SetDSCPMask(mask) }
func (l netlinkLink) linkUpHook(event netlink.LinkUpdate) error {
	return l.IPSetToLink.LinkUpHook(event)
}
func (l netlinkLink) addrChangeHook(event netlink.AddrUpdate) error {
	return l.IPSetToLink.AddrChangeHook(event)
}
func (l netlinkLink) refresh() error { return l.IPSetToLink.Refresh() }

// Router держит упорядоченный список маршрутов.
//
// Встроенные цепочки (FORWARD, mangle PREROUTING, nat POSTROUTING) вызывают
// одну диспетчерскую цепочку Router'а, а та — цепочки маршрутов строго в
// заданном порядке. Пакет проходит все маршруты подряд, поэтому при
// пересечении метку оставляет последний совпавший: чем позже маршрут в
// списке, тем выше его приоритет.
//
// Маршруты меняются в две фазы. Prepare поднимает то, что нужно, не трогая
// трафик; вызывающий успевает наполнить новые ipset'ы. Commit разом
// переключает трафик и только потом снимает лишнее. Экземпляры маршрута
// живут в двух слотах (<имя>-0 и <имя>-1):
//   - при смене интерфейса новый экземпляр целиком поднимается во втором
//     слоте, и Commit переключает на него диспетчер;
//   - при замене содержимого во втором слоте поднимается только ipset, и
//     Commit атомарно подменяет им действующий (ipset swap), не трогая
//     iptables.
//
// Так трафик не видит ни частично наполненных ipset'ов, ни промежутка без
// маршрута, а неудавшийся Commit оставляет всё как было.
type Router struct {
	mu         sync.Mutex
	nh         *Helper
	chainName  string
	enabled    bool
	newSet     func(name string) routeSet
	newLink    func(name, iface string) routeLink
	localAddrs func() ([]net.Addr, error)

	active   []*Route          // в диспетчере, в его порядке
	prepared map[string]*Route // подняты Prepare и ждут Commit

	policy PolicyScope

	onMarksChanged func([]uint32)
	lastMarks      []uint32

	// dispatched — цепочки и политика, которые сейчас применяет диспетчер, если
	// dispatchedValid; иначе состояние диспетчера неизвестно.
	dispatched           []string
	dispatchedPolicy     PolicyScope
	dispatchedHasDSCP    bool
	dispatchedLocalAddrs [2][]string
	dispatchedValid      bool
	mssDisabled          [2]bool
}

func (nh *Helper) Router(name string) *Router {
	return &Router{
		nh:        nh,
		chainName: nh.ChainPrefix + name,
		newSet: func(name string) routeSet {
			return netlinkSet{nh.IPSet(name)}
		},
		newLink: func(name, iface string) routeLink {
			return netlinkLink{nh.IPSetToLink(name, iface, nh.IpsetPrefix+name)}
		},
		prepared: make(map[string]*Route),
	}
}

// Enable создаёт диспетчерские цепочки и подключает их к встроенным.
// Встроенные цепочки должны быть заранее зарегистрированы через
// RegisterChainPatch.
func (rt *Router) Enable() error {
	rt.mu.Lock()
	defer rt.mu.Unlock()

	if rt.enabled {
		return nil
	}
	for _, ipt := range rt.nh.Enabled() {
		if err := rt.hook(ipt); err != nil {
			for _, ipt := range rt.nh.Enabled() {
				_ = rt.unhook(ipt)
			}
			return err
		}
	}
	rt.enabled = true
	if !rt.policy.Active() && !rt.nh.hasAnyRawOut() {
		rt.dispatched, rt.dispatchedPolicy, rt.dispatchedValid = nil, rt.policy, true
		return nil
	}
	rt.dispatched, rt.dispatchedHasDSCP, rt.dispatchedValid = nil, false, false
	if err := rt.dispatch(nil); err != nil {
		rt.enabled = false
		for _, ipt := range rt.nh.Enabled() {
			_ = rt.unhook(ipt)
		}
		return err
	}
	return nil
}

// SetPolicy sets the Keenetic policy traffic scope on the router dispatcher and route chains.
func (rt *Router) SetPolicy(scope PolicyScope) error {
	rt.mu.Lock()
	defer rt.mu.Unlock()

	if rt.policy == scope && (!rt.enabled || rt.dispatchedValid) {
		return nil
	}
	prevActive := rt.policy.Active()
	rt.policy = scope
	if !rt.enabled {
		return nil
	}
	if scope.Active() != prevActive {
		if err := rt.eachLink(func(*Route) bool { return true }, func(link routeLink) error {
			return link.setRouteGuard(scope.Active())
		}); err != nil {
			rt.dispatchedValid = false
			return err
		}
	}
	rt.dispatchedValid = false
	return rt.dispatch(rt.active)
}

// RefreshPolicy re-checks local router addresses when policy filtering or the raw_out
// egress guard is active, updating mangle/raw_out MT_ROUTING only if the address set
// changed or a previous apply failed.
func (rt *Router) RefreshPolicy() error {
	rt.mu.Lock()
	defer rt.mu.Unlock()

	if !rt.enabled || (!rt.policy.Active() && !rt.nh.hasAnyRawOut() && !rt.dispatchedHasDSCP) {
		return nil
	}
	if rt.dispatchedValid && rt.dispatchedPolicy == rt.policy {
		if rt.policy.Mode == PolicyTrafficNone {
			return nil
		}
		changed := false
		for _, ipt := range rt.nh.Enabled() {
			if !rt.policy.Active() && !rt.nh.HasRawOut(ipt.Proto()) && !rt.dispatchedHasDSCP {
				continue
			}
			cidrs, err := localAddrCIDRs(ipt.Proto(), rt.localAddrs)
			if err != nil {
				return err
			}
			if !slices.Equal(cidrs, rt.dispatchedLocalAddrs[ipt.Proto()]) {
				changed = true
				break
			}
		}
		if !changed {
			return nil
		}
	}
	rt.dispatchedValid = false
	return rt.dispatch(rt.active)
}

// ActiveMarks returns sorted, deduplicated non-zero route marks currently dispatched by Router.
func (rt *Router) ActiveMarks() []uint32 {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.activeMarksLocked()
}

// OnMarksChanged registers a callback invoked (outside Router's lock) whenever active route marks change.
func (rt *Router) OnMarksChanged(fn func([]uint32)) {
	rt.mu.Lock()
	rt.onMarksChanged = fn
	rt.mu.Unlock()
}

func (rt *Router) activeMarksLocked() []uint32 {
	if len(rt.active) == 0 {
		return nil
	}
	marks := make([]uint32, 0, len(rt.active))
	for _, route := range rt.active {
		if m := route.link.routeMark(); m != 0 {
			marks = append(marks, m)
		}
	}
	slices.Sort(marks)
	return slices.Compact(marks)
}

func (rt *Router) prepareMarksNotifyLocked() func() {
	marks := rt.activeMarksLocked()
	if slices.Equal(marks, rt.lastMarks) {
		return nil
	}
	rt.lastMarks = marks
	cb := rt.onMarksChanged
	if cb == nil {
		return nil
	}
	arg := slices.Clone(marks)
	return func() { cb(arg) }
}

// Disable снимает все маршруты и удаляет диспетчерские цепочки.
func (rt *Router) Disable() error {
	var notify func()
	defer func() {
		if notify != nil {
			notify()
		}
	}()
	rt.mu.Lock()
	defer rt.mu.Unlock()

	if !rt.enabled {
		return nil
	}
	rt.enabled = false

	// Сначала убираем диспетчер (unhook очищает и удаляет его цепочку):
	// пока он ссылается на цепочки маршрутов, их и ipset'ы не удалить.
	var errs []error
	for _, ipt := range rt.nh.Enabled() {
		errs = append(errs, rt.unhook(ipt))
	}
	rt.dispatched, rt.dispatchedHasDSCP, rt.dispatchedValid = nil, false, false
	rt.release(nil)
	rt.active, rt.prepared = nil, make(map[string]*Route)
	notify = rt.prepareMarksNotifyLocked()
	return errors.Join(errs...)
}

// Prepare готовит маршруты для specs, не меняя трафик:
//   - маршрут, который уже в диспетчере с тем же интерфейсом, возвращается
//     как есть, если его имени нет в refill;
//   - для имени из refill поднимается пустой ipset, которым Commit заменит
//     содержимое действующего маршрута;
//   - для нового маршрута или маршрута со сменившимся интерфейсом
//     поднимается новый экземпляр с пустым ipset.
//
// Возвращает маршруты в порядке specs. Если маршрут поднять не удалось, на
// его месте nil, а в ошибке есть *RouteError с его именем. Если не
// возвращено ничего, ничего и не изменилось. Всё, что подготовил прошлый
// Prepare и не взял Commit, снимается.
func (rt *Router) Prepare(specs []RouteSpec, refill map[string]bool) ([]*Route, error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()

	if !rt.enabled {
		return nil, ErrRouterDisabled
	}
	names := make(map[string]struct{}, len(specs))
	for _, spec := range specs {
		if _, ok := names[spec.Name]; ok {
			return nil, fmt.Errorf("duplicate route name %q", spec.Name)
		}
		names[spec.Name] = struct{}{}
	}

	rt.release(rt.active)
	rt.prepared = make(map[string]*Route)

	active := rt.activeByName()
	result := make([]*Route, len(specs))
	var broughtUp []int
	var errs []error
	for i, spec := range specs {
		current := active[spec.Name]
		var route *Route
		var err error
		switch {
		case current != nil && current.spec == spec && !refill[spec.Name]:
			result[i] = current
			continue
		case current != nil && current.spec == spec:
			route, err = rt.stage(current)
		default:
			route, err = rt.bringUp(spec, current)
			if err == nil {
				broughtUp = append(broughtUp, i)
			}
		}
		if err != nil {
			errs = append(errs, &RouteError{Name: spec.Name, Err: err})
			continue
		}
		rt.prepared[spec.Name] = route
		result[i] = route
	}

	if len(broughtUp) > 0 {
		if err := rt.commitIPTables(); err != nil {
			rolledBack := make([]*Route, 0, len(broughtUp))
			for _, idx := range broughtUp {
				route := result[idx]
				delete(rt.prepared, specs[idx].Name)
				result[idx] = nil
				rolledBack = append(rolledBack, route)
				_ = route.link.disable()
				errs = append(errs, &RouteError{Name: specs[idx].Name, Err: err})
			}
			_ = rt.commitIPTables()
			for _, route := range rolledBack {
				// ipsets are destroyed only after staged chain deletions are committed.
				_ = route.disable()
			}
		}
	}
	return result, errors.Join(errs...)
}

// bringUp поднимает новый экземпляр маршрута в слоте, свободном от current.
func (rt *Router) bringUp(spec RouteSpec, current *Route) (*Route, error) {
	slot := 0
	if current != nil {
		slot = 1 - current.slot
	}
	name := instanceName(spec.Name, slot)
	set := rt.newSet(name)
	if err := set.enable(); err != nil {
		return nil, fmt.Errorf("failed to initialize ipset: %w", err)
	}
	link := rt.newLink(name, spec.Interface)
	link.setDSCPMask(spec.DSCPMask)
	if err := link.setRouteGuard(rt.policy.Active()); err != nil {
		_ = set.disable()
		return nil, fmt.Errorf("failed to configure route guard: %w", err)
	}
	if err := link.enable(); err != nil {
		_ = link.disable()
		_ = set.disable()
		return nil, fmt.Errorf("failed to link ipset to interface: %w", err)
	}
	return &Route{routeSet: set, link: link, spec: spec, slot: slot}, nil
}

// stage поднимает пустой ipset во втором слоте current. После Commit он
// займёт место ipset'а current, поэтому маршрут сразу числится в слоте current.
func (rt *Router) stage(current *Route) (*Route, error) {
	set := rt.newSet(instanceName(current.spec.Name, 1-current.slot))
	if err := set.enable(); err != nil {
		return nil, fmt.Errorf("failed to initialize ipset: %w", err)
	}
	return &Route{routeSet: set, link: current.link, spec: current.spec, slot: current.slot, replaces: current}, nil
}

func instanceName(name string, slot int) string {
	return fmt.Sprintf("%s-%d", name, slot)
}

// Commit делает действующими routes в этом порядке и снимает всё
// остальное. Каждый маршрут должен быть действующим или взятым из
// последнего Prepare; для имени, у которого новый маршрут не поднялся или
// не наполнился, вызывающий передаёт прежний, и трафик идёт по нему.
//
// Сначала подменяется содержимое ipset'ов, потом переключается диспетчер.
// Если что-то не удалось, возвращается прежнее состояние. Ошибки снятия
// лишнего только логируются: на трафик оно уже не влияет.
func (rt *Router) Commit(routes []*Route) error {
	var notify func()
	defer func() {
		if notify != nil {
			notify()
		}
	}()
	rt.mu.Lock()
	defer rt.mu.Unlock()

	if !rt.enabled {
		return ErrRouterDisabled
	}
	known := make(map[*Route]struct{})
	for _, route := range rt.all() {
		known[route] = struct{}{}
	}
	names := make(map[string]struct{}, len(routes))
	for _, route := range routes {
		if _, ok := known[route]; !ok {
			return fmt.Errorf("route %s is neither active nor prepared", route.spec.Name)
		}
		if _, ok := names[route.spec.Name]; ok {
			return fmt.Errorf("duplicate route name %q", route.spec.Name)
		}
		names[route.spec.Name] = struct{}{}
	}

	var swapped []*Route
	for _, route := range routes {
		if route.replaces == nil {
			continue
		}
		if err := route.swap(route.replaces.routeSet); err != nil {
			return errors.Join(fmt.Errorf("route %s: %w", route.spec.Name, err), rt.unswap(swapped))
		}
		swapped = append(swapped, route)
	}

	if err := rt.dispatch(routes); err != nil {
		// Возвращаем прежнее состояние, чтобы подготовленное можно было
		// снять следующим Prepare.
		if restoreErr := rt.dispatch(rt.active); restoreErr != nil {
			err = errors.Join(err, fmt.Errorf("failed to restore dispatcher: %w", restoreErr))
		}
		return errors.Join(err, rt.unswap(swapped))
	}

	for _, route := range swapped {
		route.replaces = nil
	}
	rt.release(routes)
	rt.active, rt.prepared = slices.Clone(routes), make(map[string]*Route)
	notify = rt.prepareMarksNotifyLocked()
	return nil
}

// unswap возвращает на место содержимое, подменённое Commit.
func (rt *Router) unswap(swapped []*Route) error {
	var errs []error
	for _, route := range swapped {
		if err := route.swap(route.replaces.routeSet); err != nil {
			errs = append(errs, fmt.Errorf("route %s: failed to swap ipset back: %w", route.spec.Name, err))
		}
	}
	return errors.Join(errs...)
}

// LinkUpHook передаёт событие поднятия интерфейса маршрутам через него.
func (rt *Router) LinkUpHook(event netlink.LinkUpdate) error {
	rt.mu.Lock()
	defer rt.mu.Unlock()

	ifaceName := event.Link.Attrs().Name
	return rt.eachLink(func(route *Route) bool { return route.spec.Interface == ifaceName }, func(link routeLink) error {
		return link.linkUpHook(event)
	})
}

// AddrChangeHook передаёт событие смены адреса интерфейса ifaceName
// маршрутам через него.
func (rt *Router) AddrChangeHook(ifaceName string, event netlink.AddrUpdate) error {
	rt.mu.Lock()
	defer rt.mu.Unlock()

	return rt.eachLink(func(route *Route) bool { return route.spec.Interface == ifaceName }, func(link routeLink) error {
		return link.addrChangeHook(event)
	})
}

// Refresh восстанавливает маршруты всех привязок (см. IPSetToLink.Refresh).
func (rt *Router) Refresh() error {
	rt.mu.Lock()
	defer rt.mu.Unlock()

	return rt.eachLink(func(*Route) bool { return true }, routeLink.refresh)
}

// eachLink вызывает fn по разу для каждой привязки маршрутов, выбранных match.
func (rt *Router) eachLink(match func(*Route) bool, fn func(routeLink) error) error {
	seen := make(map[routeLink]struct{})
	var errs []error
	for _, route := range rt.all() {
		if _, ok := seen[route.link]; ok || !match(route) {
			continue
		}
		seen[route.link] = struct{}{}
		if err := fn(route.link); err != nil {
			errs = append(errs, fmt.Errorf("route %s: %w", route.spec.Name, err))
		}
	}
	return errors.Join(errs...)
}

// all возвращает все поднятые маршруты: и действующие, и подготовленные.
func (rt *Router) all() []*Route {
	list := slices.Clone(rt.active)
	for _, route := range rt.prepared {
		list = append(list, route)
	}
	return list
}

func (rt *Router) activeByName() map[string]*Route {
	byName := make(map[string]*Route, len(rt.active))
	for _, route := range rt.active {
		byName[route.spec.Name] = route
	}
	return byName
}

// release снимает все маршруты, кроме keep. Привязку к интерфейсу, общую с
// маршрутом из keep, оставляет. Удаление цепочек iptables коммитится один раз
// для всей пачки до уничтожения ipset'ов (ядро не даст удалить ipset, пока на
// него ссылается цепочка).
func (rt *Router) release(keep []*Route) {
	kept := make(map[*Route]struct{}, len(keep))
	done := make(map[routeLink]struct{}, len(keep))
	for _, route := range keep {
		kept[route] = struct{}{}
		done[route.link] = struct{}{}
	}

	var toDestroy []*Route
	unlinked := false
	for _, route := range rt.all() {
		if _, ok := kept[route]; ok {
			continue
		}
		toDestroy = append(toDestroy, route)
		if _, ok := done[route.link]; !ok {
			done[route.link] = struct{}{}
			unlinked = true
			if err := route.link.disable(); err != nil {
				log.Error().Err(err).Str("route", route.spec.Name).Int("slot", route.slot).Msg("failed to unlink route from interface")
			}
		}
	}
	if unlinked {
		if err := rt.commitIPTables(); err != nil {
			log.Error().Err(err).Msg("failed to commit iptables deletions for released routes")
		}
	}
	for _, route := range toDestroy {
		if err := route.disable(); err != nil {
			log.Error().Err(err).Str("route", route.spec.Name).Int("slot", route.slot).Msg("failed to destroy route ipset")
		}
	}
}

func (rt *Router) commitIPTables() error {
	var errs []error
	for _, ipt := range rt.nh.Enabled() {
		if err := ipt.Commit(); err != nil {
			errs = append(errs, fmt.Errorf("failed to commit iptables rules: %w", err))
		}
	}
	return errors.Join(errs...)
}

func routesHaveDSCP(routes []*Route) bool {
	for _, route := range routes {
		if route.spec.DSCPMask&^1 != 0 {
			return true
		}
	}
	return false
}

// dispatch переписывает диспетчерские цепочки так, чтобы они вызывали
// цепочки routes в заданном порядке с учётом активной политики Keenetic.
func (rt *Router) dispatch(routes []*Route) error {
	chains := make([]string, len(routes))
	for i, route := range routes {
		chains[i] = route.link.chainName()
	}
	anyDSCP := routesHaveDSCP(routes)
	if rt.dispatchedValid && rt.dispatchedPolicy == rt.policy && rt.dispatchedHasDSCP == anyDSCP && slices.Equal(chains, rt.dispatched) {
		return nil
	}

	rt.dispatchedValid = false
	var localByProto [2][]string
	var errs []error
	for _, ipt := range rt.nh.Enabled() {
		cidrs, err := rt.dispatchTo(ipt, routes, chains, anyDSCP)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		localByProto[ipt.Proto()] = cidrs
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	rt.dispatched, rt.dispatchedPolicy, rt.dispatchedHasDSCP, rt.dispatchedLocalAddrs, rt.dispatchedValid = chains, rt.policy, anyDSCP, localByProto, true
	return nil
}

func (rt *Router) dispatchTo(ipt *iptables.IPTables, routes []*Route, chains []string, anyDSCP bool) ([]string, error) {
	jumps := make([][]string, len(chains))
	for i, chain := range chains {
		jumps[i] = []string{"-j", chain}
	}

	hasRawOut := rt.nh.HasRawOut(ipt.Proto())
	var localCIDRs []string
	if rt.policy.Mode != PolicyTrafficNone && (rt.policy.Active() || hasRawOut || anyDSCP) {
		var err error
		localCIDRs, err = localAddrCIDRs(ipt.Proto(), rt.localAddrs)
		if err != nil {
			return nil, err
		}
	}

	var mangleRules [][]string
	if rt.policy.Mode == PolicyTrafficNone {
		mangleRules = [][]string{{"-j", "RETURN"}}
	} else if rt.policy.Active() {
		mangleRules = make([][]string, 0, 2+len(localCIDRs)+len(jumps))
		mangleRules = append(mangleRules, []string{"-m", "conntrack", "--ctdir", "REPLY", "-j", "RETURN"})
		// Preserve original Keenetic policy mark on router-bound traffic (e.g. DNS) so nat PREROUTING sees it.
		for _, cidr := range localCIDRs {
			mangleRules = append(mangleRules, []string{"-d", cidr, "-j", "RETURN"})
		}
		if guard, ok := policyMarkRule(rt.policy, false); ok {
			mangleRules = append(mangleRules, guard)
		}
		mangleRules = append(mangleRules, jumps...)
	} else if anyDSCP {
		mangleRules = make([][]string, 0, 1+len(localCIDRs)+len(jumps))
		mangleRules = append(mangleRules, []string{"-m", "conntrack", "--ctdir", "REPLY", "-j", "RETURN"})
		// Do not mark traffic addressed to the router itself when a group matches by DSCP.
		for _, cidr := range localCIDRs {
			mangleRules = append(mangleRules, []string{"-d", cidr, "-j", "RETURN"})
		}
		mangleRules = append(mangleRules, jumps...)
	} else {
		mangleRules = jumps
	}

	otherRules := jumps
	if rt.policy.Mode == PolicyTrafficNone {
		otherRules = [][]string{{"-j", "RETURN"}}
	}

	// Диспетчер — одна цепочка на весь трафик, поэтому содержимое меняется
	// атомарно: параллельный Commit (например, из хука netfilter.d) не должен
	// увидеть её пустой.
	for _, hook := range routerHooks {
		rules := otherRules
		if hook.table == "mangle" {
			rules = mangleRules
		}
		if err := ipt.SetChain(hook.table, rt.chainName, rules); err != nil {
			return nil, fmt.Errorf("failed to set chain: %w", err)
		}
	}
	if hasRawOut {
		rawOutRules := buildRawOutRules(ipt.Proto(), routes, rt.policy, localCIDRs, rt.nh.FakeIP)
		if err := ipt.SetChain("raw_out", rt.chainName, rawOutRules); err != nil {
			return nil, fmt.Errorf("failed to set raw_out chain: %w", err)
		}
	}
	hasMSS := !rt.mssDisabled[ipt.Proto()] && ipt.HasChain("mangle", "FORWARD")
	var mssRules [][]string
	if hasMSS {
		if rt.policy.Mode != PolicyTrafficNone {
			mssRules = buildMSSRules(routes)
		}
		if err := ipt.SetChain("mangle", rt.mssChainName(), mssRules); err != nil {
			return nil, fmt.Errorf("failed to set MSS chain: %w", err)
		}
	}
	if err := ipt.Commit(); err != nil {
		if hasMSS && len(mssRules) > 0 {
			// Ядро без xt_TCPMSS: отключаем MSS clamping для этого семейства, чтобы не сломать маршрутизацию.
			log.Warn().Err(err).Int("proto", int(ipt.Proto())).Msg("TCPMSS clamping failed, continuing without it")
			_ = ipt.Delete("mangle", "FORWARD", "-j", rt.mssChainName())
			_ = ipt.RegisterChainDelete("mangle", rt.mssChainName())
			if retryErr := ipt.Commit(); retryErr == nil {
				rt.mssDisabled[ipt.Proto()] = true
				return localCIDRs, nil
			}
			// Повторный Commit тоже не удался: возвращаем staged-состояние MSS, чтобы следующий dispatch не потерял переход.
			_ = ipt.SetChain("mangle", rt.mssChainName(), mssRules)
			_ = ipt.Insert("mangle", "FORWARD", 1, "-j", rt.mssChainName())
		}
		return nil, fmt.Errorf("failed to commit iptables rules: %w", err)
	}
	return localCIDRs, nil
}

func (rt *Router) mssChainName() string {
	return rt.nh.ChainPrefix + "MSS"
}

func buildMSSRules(routes []*Route) [][]string {
	var ifaces []string
	for _, route := range routes {
		iface := route.link.routeIface()
		if iface == "" || iface == Blackhole {
			continue
		}
		ifaces = append(ifaces, iface)
	}
	if len(ifaces) == 0 {
		return nil
	}
	slices.Sort(ifaces)
	ifaces = slices.Compact(ifaces)
	rules := make([][]string, len(ifaces))
	for i, iface := range ifaces {
		rules[i] = []string{"-o", iface, "-p", "tcp", "-m", "tcp", "--tcp-flags", "SYN,RST", "SYN", "-j", "TCPMSS", "--clamp-mss-to-pmtu"}
	}
	return rules
}

// buildRawOutRules builds the egress leak-guard chain for Keenetic's raw_out POSTROUTING table,
// which survives NDM rebuilds of filter/mangle/nat. Routes are checked from highest priority
// (last in slice) to lowest so the winning group decides whether the packet may leave.
func buildRawOutRules(proto iptables.Protocol, routes []*Route, policy PolicyScope, localCIDRs []string, fakeIP bool) [][]string {
	if policy.Mode == PolicyTrafficNone || len(routes) == 0 {
		return [][]string{{"-j", "RETURN"}}
	}

	rules := make([][]string, 0, 2+len(localCIDRs)+len(routes)*4)
	rules = append(rules, []string{"-m", "conntrack", "--ctdir", "REPLY", "-j", "RETURN"})
	// Skip all router-originated traffic (including kernel WireGuard/IPsec/OpenVPN outer packets
	// where xt_owner has no socket): ctorigsrc preserves the pre-SNAT source address.
	for _, cidr := range localCIDRs {
		rules = append(rules, []string{"-m", "conntrack", "--ctorigsrc", cidr, "-j", "RETURN"})
	}

	var policyMarkExpr string
	if policy.Mode == PolicyTrafficInclude || policy.Mode == PolicyTrafficExclude {
		policyMarkExpr = fmt.Sprintf("0x%x/0x%x", policy.Mark&PolicyMarkMask, PolicyMarkMask)
	}
	if policy.Mode == PolicyTrafficExclude {
		rules = append(rules, []string{"-m", "mark", "--mark", policyMarkExpr, "-j", "RETURN"})
	}

	if routesHaveDSCP(routes) {
		for _, cidr := range dscpNonRoutableCIDRs(proto) {
			rules = append(rules, []string{"-d", cidr, "-j", "RETURN"})
		}
	}

	for i := len(routes) - 1; i >= 0; i-- {
		link := routes[i].link
		iface := link.routeIface()
		setName := link.routeIPSet(proto)
		markHex := fmt.Sprintf("0x%x", link.routeMark())
		dscps := dscpValues(routes[i].spec.DSCPMask)

		if iface != Blackhole {
			if fakeIP || len(dscps) > 0 {
				rules = append(rules, []string{"-o", iface, "-m", "mark", "--mark", markHex, "-j", "RETURN"})
			}
			rules = append(rules, []string{"-m", "set", "--match-set", setName, "dst", "-o", iface, "-m", "mark", "--mark", markHex, "-j", "RETURN"})
		}

		if policy.Mode == PolicyTrafficInclude {
			// In include mode, only guard included clients (carrying policyMark during mangle wipe,
			// or route mark if ip rule was lost); excluded clients carry neither and pass through.
			rules = append(rules,
				[]string{"-m", "set", "--match-set", setName, "dst", "-m", "mark", "--mark", policyMarkExpr, "-j", "DROP"},
				[]string{"-m", "set", "--match-set", setName, "dst", "-m", "mark", "--mark", markHex, "-j", "DROP"},
			)
		} else {
			rules = append(rules, []string{"-m", "set", "--match-set", setName, "dst", "-j", "DROP"})
		}

		for _, dscp := range dscps {
			dscpStr := strconv.Itoa(int(dscp))
			if policy.Mode == PolicyTrafficInclude {
				rules = append(rules,
					[]string{"-m", "dscp", "--dscp", dscpStr, "-m", "mark", "--mark", policyMarkExpr, "-j", "DROP"},
					[]string{"-m", "dscp", "--dscp", dscpStr, "-m", "mark", "--mark", markHex, "-j", "DROP"},
				)
			} else {
				rules = append(rules, []string{"-m", "dscp", "--dscp", dscpStr, "-j", "DROP"})
			}
		}
	}
	return rules
}

func (rt *Router) hook(ipt *iptables.IPTables) error {
	for _, hook := range routerHooks {
		if err := ipt.RegisterChainOverride(hook.table, rt.chainName); err != nil {
			return fmt.Errorf("failed to create chain: %w", err)
		}
		args := append(slices.Clone(hook.args), "-j", rt.chainName)
		if err := ipt.Append(hook.table, hook.chain, args...); err != nil {
			return fmt.Errorf("failed to link chain to %s %s: %w", hook.table, hook.chain, err)
		}
	}
	if rt.nh.HasRawOut(ipt.Proto()) {
		if err := ipt.RegisterChainOverride("raw_out", rt.chainName); err != nil {
			return fmt.Errorf("failed to create raw_out chain: %w", err)
		}
		if err := ipt.Append("raw_out", "POSTROUTING", "!", "-o", "lo", "-j", rt.chainName); err != nil {
			return fmt.Errorf("failed to link chain to raw_out POSTROUTING: %w", err)
		}
	}
	rt.mssDisabled[ipt.Proto()] = false
	if ipt.HasChain("mangle", "FORWARD") {
		if err := ipt.RegisterChainOverride("mangle", rt.mssChainName()); err != nil {
			return fmt.Errorf("failed to create MSS chain: %w", err)
		}
		if err := ipt.Insert("mangle", "FORWARD", 1, "-j", rt.mssChainName()); err != nil {
			return fmt.Errorf("failed to link chain to mangle FORWARD: %w", err)
		}
	}
	if err := ipt.Commit(); err != nil {
		return fmt.Errorf("failed to commit iptables rules: %w", err)
	}
	return nil
}

func (rt *Router) unhook(ipt *iptables.IPTables) error {
	var errs []error
	for _, hook := range routerHooks {
		args := append(slices.Clone(hook.args), "-j", rt.chainName)
		if err := ipt.Delete(hook.table, hook.chain, args...); err != nil {
			errs = append(errs, fmt.Errorf("failed to unlink chain from %s %s: %w", hook.table, hook.chain, err))
		}
		if err := ipt.RegisterChainDelete(hook.table, rt.chainName); err != nil {
			errs = append(errs, fmt.Errorf("failed to delete chain: %w", err))
		}
	}
	if rt.nh.HasRawOut(ipt.Proto()) {
		if err := ipt.Delete("raw_out", "POSTROUTING", "!", "-o", "lo", "-j", rt.chainName); err != nil {
			errs = append(errs, fmt.Errorf("failed to unlink chain from raw_out POSTROUTING: %w", err))
		}
		if err := ipt.RegisterChainDelete("raw_out", rt.chainName); err != nil {
			errs = append(errs, fmt.Errorf("failed to delete raw_out chain: %w", err))
		}
	}
	if !rt.mssDisabled[ipt.Proto()] && ipt.HasChain("mangle", "FORWARD") {
		if err := ipt.Delete("mangle", "FORWARD", "-j", rt.mssChainName()); err != nil {
			errs = append(errs, fmt.Errorf("failed to unlink chain from mangle FORWARD: %w", err))
		}
		if err := ipt.RegisterChainDelete("mangle", rt.mssChainName()); err != nil {
			errs = append(errs, fmt.Errorf("failed to delete MSS chain: %w", err))
		}
	}
	if err := ipt.Commit(); err != nil {
		errs = append(errs, fmt.Errorf("failed to commit iptables rules: %w", err))
	}
	return errors.Join(errs...)
}
