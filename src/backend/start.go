package magitrickle

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"sync"
	"time"

	"magitrickle/api"
	"magitrickle/routing"
	"magitrickle/utils/dnsMITMProxy"
	"magitrickle/utils/iptables"
	"magitrickle/utils/netfilterTools"
	"magitrickle/utils/recordsCache"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netlink/nl"
)

var (
	newNetfilterHelper     = netfilterTools.New
	subscribeLinkUpdatesFn = subscribeLinkUpdates
	subscribeAddrUpdatesFn = subscribeAddrUpdates
	setupHTTPFn            = api.SetupHTTP
	setupUnixSocketFn      = api.SetupUnixSocket
	linkAddrsFn            = linkAddrs
	dnsCachePath           = filepath.Join(os.TempDir(), "magitrickle", "dns-cache.gob")
)

// Start запускает приложение (ядро)
func (a *App) Start(ctx context.Context) (err error) {
	if !a.enabled.CompareAndSwap(false, true) {
		return ErrAlreadyRunning
	}
	defer a.enabled.Store(false)

	if !a.configLoaded.Load() {
		// Без конфига маршрутизация молча работала бы без групп и подписок,
		// а сохранить исправления через API всё равно нельзя.
		if loadErr := a.configErr.Load(); loadErr != nil {
			return fmt.Errorf("%w: %w", ErrConfigNotLoaded, *loadErr)
		}
		return ErrConfigNotLoaded
	}

	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "panic: %v\n%s\n", r, debug.Stack())
			err = errors.New(fmt.Sprintf("panic: %v", r))
		}
	}()

	a.setupLogging()
	if a.updater != nil {
		a.updater.CleanupStale()
	}

	// Прокси создаётся в startDNSInterception, только если перехватывает им.
	a.dnsMITM = nil
	defer func() {
		if a.dnsMITM != nil {
			_ = a.dnsMITM.Close()
		}
	}()

	a.recordsCache = recordsCache.New()
	cachePath := dnsCachePath
	if n, err := a.recordsCache.LoadFile(cachePath); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Warn().Err(err).Str("path", cachePath).Msg("failed to load cached DNS records")
		}
	} else if n > 0 {
		log.Info().Int("records", n).Str("path", cachePath).Msg("restored cached DNS records")
	}
	defer func() {
		if err := os.MkdirAll(filepath.Dir(cachePath), 0700); err != nil {
			log.Warn().Err(err).Str("path", cachePath).Msg("failed to create DNS records cache directory")
			return
		}
		if err := a.recordsCache.SaveFile(cachePath); err != nil {
			log.Warn().Err(err).Str("path", cachePath).Msg("failed to save DNS records cache")
		}
	}()
	a.recordsCache.StartCleanup(ctx, 30*time.Second)

	nfh, err := newNetfilterHelper(a.cfg().Netfilter.IPTables.ChainPrefix, a.cfg().Netfilter.IPSet.TablePrefix, a.cfg().Netfilter.DisableIPv4, a.cfg().Netfilter.DisableIPv6, a.cfg().Netfilter.StartMarkTableIndex)
	if err != nil {
		return fmt.Errorf("netfilter helper init fail: %w", err)
	}
	nfh.MaxElements = a.cfg().Netfilter.IPSet.MaxElements
	defer nfh.Close()
	a.nfHelper = nfh

	for _, ipt := range []*iptables.IPTables{a.nfHelper.IPTables4, a.nfHelper.IPTables6} {
		if ipt == nil {
			continue
		}
		ipt.RegisterChainPatch("filter", "FORWARD")
		ipt.RegisterChainPatch("mangle", "PREROUTING")
		ipt.RegisterChainPatch("mangle", "POSTROUTING")
		ipt.RegisterChainPatch("nat", "PREROUTING")
		ipt.RegisterChainPatch("nat", "POSTROUTING")
		if a.nfHelper.HasRawOut(ipt.Proto()) {
			ipt.RegisterChainPatch("raw_out", "POSTROUTING")
		}
	}

	if err := a.nfHelper.CleanIPTables(); err != nil {
		return fmt.Errorf("failed to clear iptables: %w", err)
	}
	if err := a.nfHelper.CleanIPSets(); err != nil {
		// Not fatal: groups recreate their own sets, a stale one is only clutter.
		log.Warn().Err(err).Msg("failed to clear stale ipsets")
	}
	if err := a.nfHelper.CleanIPRules(); err != nil {
		// Not fatal either: new groups skip the indexes that are still taken, a leftover rule is only clutter.
		log.Warn().Err(err).Msg("failed to clear stale ip rules")
	}

	newCtx, cancel := context.WithCancel(ctx)
	var watchers sync.WaitGroup
	defer func() {
		cancel()
		watchers.Wait()
	}()

	// События netlink читаются с самого начала и в своих горутинах: запуск и применение маршрутов могут занять время, а
	// непрочитанные события переполнили бы сокет. Здесь они только копятся, Router'у их передаёт горутина ниже.
	events := newInterfaceEvents()
	retryRequests := make(chan struct{}, 1)
	requestRetry := func() {
		select {
		case retryRequests <- struct{}{}:
		default:
		}
	}
	linkUpdates, linkDone, err := subscribeLinkUpdatesFn()
	if err != nil {
		return err
	}
	watchers.Add(1)
	go func() {
		defer watchers.Done()
		watchUpdates(newCtx, linkUpdates, linkDone, subscribeLinkUpdatesFn,
			func(event netlink.LinkUpdate) { a.handleLink(events, event) }, requestRetry)
	}()
	addrUpdates, addrDone, err := subscribeAddrUpdatesFn()
	if err != nil {
		return err
	}
	watchers.Add(1)
	go func() {
		defer watchers.Done()
		watchUpdates(newCtx, addrUpdates, addrDone, subscribeAddrUpdatesFn,
			func(event netlink.AddrUpdate) { a.handleAddr(events, event, requestRetry) }, requestRetry)
	}()

	a.requestRetry.Store(&requestRetry)
	defer a.requestRetry.Store(nil)
	a.initKeeneticPolicyForStart(requestRetry)

	// Buffer so background listeners (HTTP, Unix socket, UDP/TCP DNS, NFQUEUE) never block on send if Start exits early or multiple fail at once.
	errChan := make(chan error, 8)

	apiCtx, stopAPI := context.WithCancel(newCtx)
	httpServer, err := setupHTTPFn(apiCtx, a, errChan)
	if err != nil {
		stopAPI()
		return fmt.Errorf("setup http fail: %w", err)
	}

	unixServer, err := setupUnixSocketFn(apiCtx, a, errChan)
	if err != nil {
		stopAPI()
		if httpServer != nil {
			_ = httpServer.Close()
		}
		return fmt.Errorf("setup unix socket fail: %w", err)
	}

	var stopAPIServersOnce sync.Once
	stopAPIServers := func() {
		stopAPIServersOnce.Do(func() {
			stopAPI()
			shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer shutdownCancel()
			if httpServer != nil {
				if err := httpServer.Shutdown(shutdownCtx); err != nil {
					_ = httpServer.Close()
				}
			}
			if unixServer != nil {
				if err := unixServer.Shutdown(shutdownCtx); err != nil {
					_ = unixServer.Close()
				}
			}
		})
	}
	defer stopAPIServers()

	// Отсутствующий интерфейс из Link — ошибка запуска при любом режиме.
	interfaceAddrs, err := linkAddrsFn(a.cfg().Link)
	if err != nil {
		return err
	}
	stopFakeIP, err := a.startFakeIP(newCtx)
	if err != nil {
		return err
	}
	defer stopFakeIP()

	stopDNS, err := a.startDNSInterception(newCtx, errChan, interfaceAddrs)
	if err != nil {
		return err
	}
	defer stopDNS()

	router := a.nfHelper.Router("ROUTING")
	_ = router.SetPolicy(a.currentPolicyScope())
	if err := router.Enable(); err != nil {
		return fmt.Errorf("failed to enable router: %w", err)
	}
	a.setRouter(router)
	defer func() {
		a.setRouter(nil)
		_ = router.Disable()
	}()

	a.stateMu.Lock()
	a.routing.Store(routing.New(routing.FromNetfilter(a.router), a.recordsCache))
	commitErr := a.commitLocked(nil)
	a.stateMu.Unlock()
	defer func() {
		a.stateMu.Lock()
		a.routing.Store(nil)
		a.stateMu.Unlock()
	}()
	if commitErr != nil {
		// Сломанный набор не должен мешать остальным: они применены, а он
		// будет повторён при следующем изменении групп или подписок. Но если
		// маршрутизация не применилась целиком, работать дальше нельзя.
		var applyErr *routing.ApplyError
		if !errors.As(commitErr, &applyErr) || applyErr.Fatal != nil {
			return fmt.Errorf("failed to apply routing: %w", commitErr)
		}
		log.Error().Err(commitErr).Msg("some rule sets failed to apply")
	}

	workersCtx, stopWorkers := context.WithCancel(newCtx)
	var workers sync.WaitGroup
	workers.Add(3)
	go func() {
		defer workers.Done()
		a.StartSubscriptionAutoUpdate(workersCtx)
	}()
	go func() {
		defer workers.Done()
		for {
			select {
			case <-workersCtx.Done():
				return
			case <-events.ready:
				if a.applyInterfaceEvents(events) {
					a.refreshPolicyLocalAddrs()
				}
				// Интерфейс поднялся или сменил адрес — неподнявшиеся маршруты могли ожить.
				requestRetry()
			}
		}
	}()
	go func() {
		defer workers.Done()
		a.syncKeeneticPolicy(workersCtx, true)
		retryLoop(workersCtx, retryRequests, routingRetryInterval, retryRoutingDebounce, func() {
			a.refreshLinks()
			a.refreshPolicyLocalAddrs()
			a.syncKeeneticPolicy(workersCtx, false)
			a.retryRouting()
		})
	}()
	// Останавливаем API, фоновые воркеры и watcher'ы netlink раньше, чем снимется маршрутизация и закроется netlink.
	// cancel() здесь нужен для выхода по ошибке из errChan: при отмене родительского ctx newCtx уже отменён.
	defer func() {
		stopAPIServers()
		if a.updater != nil {
			a.updater.Shutdown()
		}
		stopWorkers()
		workers.Wait()
		cancel()
		watchers.Wait()
	}()
	log.Info().Msg("service started")

	select {
	case err := <-errChan:
		return err
	case <-ctx.Done():
		return nil
	}
}

// retryRoutingDebounce — сколько ждать после события netlink перед
// повтором: при переподключении интерфейса события идут пачкой.
var retryRoutingDebounce = 2 * time.Second

// retryLoop вызывает retry раз в interval и по запросам из requests, пока
// не отменён ctx. После запроса ждёт debounce; запросы, пришедшие за это
// время или во время retry, сливаются в один следующий вызов.
func retryLoop(ctx context.Context, requests <-chan struct{}, interval, debounce time.Duration, retry func()) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-requests:
			select {
			case <-ctx.Done():
				return
			case <-time.After(debounce):
			}
			select {
			case <-requests:
			default:
			}
		}
		retry()
	}
}

func (a *App) ForceCommitIPTables(nfType, table string) error {
	if a.nfHelper == nil {
		return nil
	}

	var targets []*iptables.IPTables
	switch nfType {
	case "iptables":
		if a.nfHelper.IPTables4 != nil {
			targets = []*iptables.IPTables{a.nfHelper.IPTables4}
		}
	case "ip6tables":
		if a.nfHelper.IPTables6 != nil {
			targets = []*iptables.IPTables{a.nfHelper.IPTables6}
		}
	default:
		targets = a.nfHelper.Enabled()
	}

	// Commit families sequentially so iptables-restore and ip6tables-restore never contend on xtables.lock.
	var (
		errs      []error
		committed bool
	)
	for _, ipt := range targets {
		if table != "" && !ipt.HasTable(table) {
			continue
		}
		committed = true
		if err := ipt.Commit(); err != nil {
			errs = append(errs, fmt.Errorf("failed to commit iptables rules: %w", err))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}

	if table == "" || table == "mangle" {
		a.requestKeeneticPolicySync()
	}
	if committed {
		if trigger := a.requestRetry.Load(); trigger != nil && *trigger != nil {
			(*trigger)()
		}
	}
	return nil
}

func (a *App) setupLogging() {
	switch a.cfg().LogLevel {
	case "trace":
		zerolog.SetGlobalLevel(zerolog.TraceLevel)
	case "debug":
		zerolog.SetGlobalLevel(zerolog.DebugLevel)
	case "info":
		zerolog.SetGlobalLevel(zerolog.InfoLevel)
	case "warn":
		zerolog.SetGlobalLevel(zerolog.WarnLevel)
	case "error":
		zerolog.SetGlobalLevel(zerolog.ErrorLevel)
	case "fatal":
		zerolog.SetGlobalLevel(zerolog.FatalLevel)
	case "panic":
		zerolog.SetGlobalLevel(zerolog.PanicLevel)
	case "nolevel":
		zerolog.SetGlobalLevel(zerolog.NoLevel)
	case "disabled":
		zerolog.SetGlobalLevel(zerolog.Disabled)
	default:
		zerolog.SetGlobalLevel(zerolog.InfoLevel)
	}
}

func (a *App) newDNSProxy() *dnsMITMProxy.DNSMITMProxy {
	cfg := a.cfg().DNSProxy
	proxy := dnsMITMProxy.NewDNSMITMProxy(
		net.JoinHostPort(cfg.Upstream.Address, strconv.Itoa(int(cfg.Upstream.Port))),
		cfg.MaxIdleConns,
		cfg.MaxConcurrent,
		cfg.Timeout,
	)
	proxy.RequestHook = a.dnsRequestHook
	return proxy
}

// linkAddrs возвращает адреса интерфейсов с именами names.
func linkAddrs(names []string) ([]netlink.Addr, error) {
	var addrs []netlink.Addr
	for _, name := range names {
		link, err := netlink.LinkByName(name)
		if err != nil {
			return nil, fmt.Errorf("failed to find link %s: %w", name, err)
		}
		list, err := netlink.AddrList(link, nl.FAMILY_ALL)
		if err != nil {
			return nil, fmt.Errorf("failed to list address of interface %s: %w", name, err)
		}
		addrs = append(addrs, list...)
	}
	return addrs, nil
}
