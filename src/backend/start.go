package magitrickle

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"runtime/debug"
	"strconv"
	"time"

	"magitrickle/api"
	"magitrickle/internal/dnsapply"
	"magitrickle/internal/observability"
	"magitrickle/utils/dnsMITMProxy"
	"magitrickle/utils/iptables"
	"magitrickle/utils/netfilterTools"
	"magitrickle/utils/recordsCache"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netlink/nl"
)

// Start запускает приложение (ядро)
func (a *App) Start(ctx context.Context) (err error) {
	if !a.enabled.CompareAndSwap(false, true) {
		return ErrAlreadyRunning
	}
	defer a.enabled.Store(false)
	newCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "panic: %v\n%s\n", r, debug.Stack())
			err = errors.New(fmt.Sprintf("panic: %v", r))
		}
	}()

	a.setupLogging()
	cfg := a.Config()

	a.dnsMITM = dnsMITMProxy.NewDNSMITMProxy(
		net.JoinHostPort(cfg.DNSProxy.Upstream.Address, strconv.Itoa(int(cfg.DNSProxy.Upstream.Port))),
		cfg.DNSProxy.MaxIdleConns,
		cfg.DNSProxy.MaxConcurrent,
		cfg.DNSProxy.Timeout,
	)
	a.dnsMITM.RequestHook = a.dnsRequestHook
	a.dnsMITM.ResponseHook = a.dnsResponseHook
	defer func() {
		if a.dnsMITM != nil {
			_ = a.dnsMITM.Close()
		}
	}()

	a.recordsCache = recordsCache.NewWithLimits(
		cfg.Cache.MaxDomains,
		cfg.Cache.MaxAddressesPerDomain,
		cfg.Cache.MaxAliasDepth,
	)
	a.recordsCache.StartCleanup(ctx, 30*time.Second)
	a.dnsApplyQueue = dnsapply.New(
		cfg.DNSProxy.ApplyQueueSize,
		cfg.DNSProxy.ApplyFlushDelay,
		observability.SetDNSApplyQueueDepth,
		observability.IncIPSetApplyErrors,
	)
	a.dnsApplyQueue.Start(newCtx)

	nfh, err := netfilterTools.New(cfg.Netfilter.IPTables.ChainPrefix, cfg.Netfilter.IPSet.TablePrefix, cfg.Netfilter.DisableIPv4, cfg.Netfilter.DisableIPv6, cfg.Netfilter.StartMarkTableIndex)
	if err != nil {
		return fmt.Errorf("netfilter helper init fail: %w", err)
	}
	a.nfHelper = nfh

	for _, ipt := range []*iptables.IPTables{a.nfHelper.IPTables4, a.nfHelper.IPTables6} {
		if ipt == nil {
			continue
		}
		ipt.RegisterChainPatch("filter", "FORWARD")
		ipt.RegisterChainPatch("mangle", "PREROUTING")
		ipt.RegisterChainPatch("nat", "PREROUTING")
		ipt.RegisterChainPatch("nat", "POSTROUTING")
	}

	if err := a.nfHelper.CleanIPTables(); err != nil {
		return fmt.Errorf("failed to clear iptables: %w", err)
	}

	errChan := make(chan error, 8)

	httpServer, err := api.SetupHTTP(a, errChan)
	if err != nil {
		return fmt.Errorf("setup http fail: %w", err)
	}
	if httpServer != nil {
		defer httpServer.Close()
	}

	unixServer, err := api.SetupUnixSocket(a, errChan)
	if err != nil {
		return fmt.Errorf("setup unix socket fail: %w", err)
	}
	if unixServer != nil {
		defer unixServer.Close()
	}

	a.startDNSListeners(newCtx, errChan)

	interfaceAddrs, _ := a.getInterfaceAddresses()

	if !cfg.DNSProxy.DisableRemap53 {
		overrider := a.nfHelper.PortRemap("DNSOR", 53, cfg.DNSProxy.Host.Port, interfaceAddrs)
		if err := overrider.Enable(); err != nil {
			return fmt.Errorf("failed to override DNS: %v", err)
		}
		a.locker.Lock()
		a.dnsOverrider = overrider
		a.locker.Unlock()
		defer func() {
			a.locker.RLock()
			dnsOverrider := a.dnsOverrider
			a.locker.RUnlock()
			if dnsOverrider != nil {
				_ = dnsOverrider.Disable()
			}
		}()
	}

	for _, group := range a.groupSnapshot() {
		if err := group.Enable(); err != nil {
			return fmt.Errorf("failed to enable group: %w", err)
		}
		if err := group.Sync(); err != nil {
			return fmt.Errorf("failed to sync group: %w", err)
		}
	}
	defer func() {
		for _, group := range a.groupSnapshot() {
			_ = group.Disable()
		}
	}()

	linkUpdateChannel, linkUpdateDone, err := subscribeLinkUpdates()
	if err != nil {
		return err
	}
	defer close(linkUpdateDone)

	for {
		select {
		case event := <-linkUpdateChannel:
			a.handleLink(event)
		case err := <-errChan:
			return err
		case <-ctx.Done():
			return nil
		}
	}
}

func (a *App) ForceCommitIPTables() error {
	if a.nfHelper == nil {
		return nil
	}

	if a.nfHelper.IPTables4 != nil {
		err := a.nfHelper.IPTables4.Commit()
		if err != nil {
			return fmt.Errorf("failed to commit iptables rules: %w", err)
		}
	}

	if a.nfHelper.IPTables6 != nil {
		err := a.nfHelper.IPTables6.Commit()
		if err != nil {
			return fmt.Errorf("failed to commit iptables rules: %w", err)
		}
	}

	return nil
}

func (a *App) setupLogging() {
	switch a.Config().LogLevel {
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

func (a *App) getInterfaceAddresses() ([]netlink.Addr, error) {
	a.locker.RLock()
	links := append([]string(nil), a.config.Link...)
	a.locker.RUnlock()

	var addrList []netlink.Addr
	for _, linkName := range links {
		link, err := netlink.LinkByName(linkName)
		if err != nil {
			log.Warn().Err(err).Str("iface", linkName).Msg("failed to find interface for DNS remap, skipping")
			continue
		}
		linkAddrList, err := netlink.AddrList(link, nl.FAMILY_ALL)
		if err != nil {
			log.Warn().Err(err).Str("iface", linkName).Msg("failed to list interface addresses for DNS remap, skipping")
			continue
		}
		addrList = append(addrList, linkAddrList...)
	}
	return addrList, nil
}

func (a *App) refreshDNSOverrider() {
	a.locker.RLock()
	disableRemap := a.config.DNSProxy.DisableRemap53
	dnsPort := a.config.DNSProxy.Host.Port
	a.locker.RUnlock()

	if disableRemap || a.nfHelper == nil {
		return
	}

	interfaceAddrs, _ := a.getInterfaceAddresses()

	a.locker.RLock()
	overrider := a.dnsOverrider
	a.locker.RUnlock()
	if overrider == nil {
		overrider = a.nfHelper.PortRemap("DNSOR", 53, dnsPort, interfaceAddrs)
		if err := overrider.Enable(); err != nil {
			log.Error().Err(err).Msg("failed to initialize DNS remap after link update")
			return
		}
		a.locker.Lock()
		a.dnsOverrider = overrider
		a.locker.Unlock()
		return
	}

	if err := overrider.Reconfigure(interfaceAddrs); err != nil {
		log.Error().Err(err).Msg("failed to reconfigure DNS remap after link update")
	}
}
