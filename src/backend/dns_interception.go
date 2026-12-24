package magitrickle

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"magitrickle/models"
	"magitrickle/utils/dnsNFQueue"
	"magitrickle/utils/netfilterTools"

	"github.com/rs/zerolog/log"
	"github.com/vishvananda/netlink"
)

type dnsInterceptionRun struct {
	mode      string
	upstream  string
	intercept netfilterTools.DNSIntercept
	stop      func() error
}

type dnsInterceptionControl struct {
	mu      sync.Mutex
	ctx     context.Context
	errChan chan error
	addrs   []netlink.Addr
	run     *dnsInterceptionRun
	ready   bool
	// Test seam for lifecycle failures without real kernel netfilter sockets.
	launch func(context.Context, chan error, models.AppConfig, []netlink.Addr) (*dnsInterceptionRun, error)
}

func dnsInterceptionMode(cfg models.AppConfigDNSProxy) string {
	mode := cmp.Or(cfg.Mode, models.DNSModeAuto)
	if mode == models.DNSModeAuto && (cfg.DisableRemap53 || cfg.InterceptAll) {
		// Manual forwarding and intercept-all both explicitly require the proxy.
		mode = models.DNSModeProxy
	}
	return mode
}

func (a *App) startDNSInterception(ctx context.Context, errChan chan error, interfaceAddrs []netlink.Addr) (func(), error) {
	d := &a.dnsControl
	d.mu.Lock()
	defer d.mu.Unlock()
	d.ctx, d.errChan, d.addrs = ctx, errChan, slices.Clone(interfaceAddrs)
	run, err := a.launchDNS(ctx, errChan, *a.cfg(), interfaceAddrs)
	if err != nil {
		d.ctx = nil
		return nil, err
	}
	d.run = run
	return func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.ready, d.ctx = false, nil
		if d.run != nil {
			if err := d.run.stop(); err != nil {
				log.Error().Err(err).Msg("failed to remove DNS interception rules")
			}
			d.run = nil
		}
	}, nil
}

func (a *App) launchDNS(ctx context.Context, errChan chan error, cfg models.AppConfig, addrs []netlink.Addr) (*dnsInterceptionRun, error) {
	if launch := a.dnsControl.launch; launch != nil {
		return launch(ctx, errChan, cfg, addrs)
	}
	return a.launchDNSInterception(ctx, errChan, cfg, addrs)
}

func (a *App) launchDNSInterception(parent context.Context, errChan chan error, cfg models.AppConfig, addrs []netlink.Addr) (*dnsInterceptionRun, error) {
	ctx, cancel := context.WithCancel(parent)
	mode := dnsInterceptionMode(cfg.DNSProxy)
	if mode != models.DNSModeProxy {
		run, err := a.startDNSQueue(ctx, errChan, cfg.DNSProxy)
		if err == nil {
			if a.router != nil {
				if err := a.router.SetDNSInterception(netfilterTools.DNSIntercept{}); err != nil {
					cancel()
					return nil, errors.Join(err, run.stop())
				}
			}
			stop := run.stop
			run.stop = func() error { err := stop(); cancel(); return err }
			log.Info().Uint16("queue", cfg.DNSProxy.NFQueue.QueueNum).Msg("intercepting DNS responses with NFQUEUE")
			return run, nil
		}
		if mode == models.DNSModeNFQueue {
			cancel()
			return nil, fmt.Errorf("failed to start NFQUEUE DNS interception: %w", err)
		}
		log.Warn().Err(err).Msg("NFQUEUE is not available, falling back to the DNS proxy")
	}
	run, err := a.startDNSProxy(ctx, errChan, cfg, addrs)
	if err != nil {
		cancel()
		return nil, err
	}
	stop := run.stop
	run.stop = func() error { err := stop(); cancel(); return err }
	log.Info().Bool("interceptAll", models.DNSProxyInterceptActive(cfg.DNSProxy)).Msg("intercepting DNS with the DNS proxy")
	return run, nil
}

func (a *App) startDNSQueue(ctx context.Context, errChan chan error, cfg models.AppConfigDNSProxy) (*dnsInterceptionRun, error) {
	interceptor, err := dnsNFQueue.Open(cfg.NFQueue.QueueNum, int(cfg.MaxConcurrent), a.dnsQueueHook)
	if err != nil {
		return nil, err
	}
	queue := a.nfHelper.DNSQueue("DNSQ", cfg.NFQueue.QueueNum)
	if a.router != nil {
		_ = queue.SetRouteMarks(a.router.ActiveMarks())
	}
	_ = queue.SetPolicy(a.currentPolicyScope())
	if err := queue.Enable(); err != nil {
		_ = interceptor.Close()
		return nil, fmt.Errorf("failed to add NFQUEUE rules: %w", err)
	}
	a.setDNSQueue(queue)
	go func() {
		select {
		case err := <-interceptor.Err():
			if err == nil {
				return
			}
			select {
			case errChan <- err:
			case <-ctx.Done():
			}
		case <-ctx.Done():
		}
	}()
	return &dnsInterceptionRun{mode: models.DNSModeNFQueue, stop: func() error {
		a.setDNSQueue(nil)
		// Remove rules before closing the listener. --queue-bypass keeps a
		// failed removal fail-open, and restart still reports that failure.
		return errors.Join(queue.Disable(), interceptor.Close())
	}}, nil
}

// dnsInterceptOptions pins a hostname upstream to the same numeric address that
// is exempted from interception, so later DNS resolution cannot create a loop.
func dnsInterceptOptions(ctx context.Context, cfg models.AppConfig) (netfilterTools.DNSIntercept, models.AppConfigDNSProxy, error) {
	proxy := cfg.DNSProxy
	if !models.DNSProxyInterceptActive(proxy) {
		return netfilterTools.DNSIntercept{}, proxy, nil
	}
	intercept := netfilterTools.DNSIntercept{Links: slices.Clone(cfg.Link), Sources: slices.Clone(proxy.InterceptExclude)}
	upstream := strings.TrimSuffix(strings.TrimPrefix(proxy.Upstream.Address, "["), "]")
	addr, err := netip.ParseAddr(upstream)
	if err != nil {
		resolveCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		addrs, err := net.DefaultResolver.LookupNetIP(resolveCtx, "ip", upstream)
		if err != nil {
			return intercept, proxy, fmt.Errorf("resolve DNS upstream before intercepting: %w", err)
		}
		for _, candidate := range addrs {
			candidate = candidate.Unmap()
			if !addr.IsValid() || candidate.Is4() {
				addr = candidate
			}
			if candidate.Is4() {
				break
			}
		}
		if !addr.IsValid() {
			return intercept, proxy, fmt.Errorf("DNS upstream has no numeric address")
		}
	}
	// A mapped IPv6 literal uses an IPv4 socket; exempt the actual on-wire source.
	addr = addr.Unmap()
	proxy.Upstream.Address = addr.String()
	if !addr.IsLoopback() {
		intercept.Sources = append(intercept.Sources, addr.WithZone("").String())
	}
	slices.Sort(intercept.Links)
	intercept.Links = slices.Compact(intercept.Links)
	slices.Sort(intercept.Sources)
	intercept.Sources = slices.Compact(intercept.Sources)
	return intercept, proxy, nil
}

func (a *App) startDNSProxy(ctx context.Context, errChan chan error, cfg models.AppConfig, addrs []netlink.Addr) (*dnsInterceptionRun, error) {
	intercept, proxyConfig, err := dnsInterceptOptions(ctx, cfg)
	if err != nil {
		return nil, err
	}
	proxy := a.newDNSProxyFor(proxyConfig)
	stopListeners, err := startDNSListeners(ctx, errChan, proxy, proxyConfig.Host, models.DNSProxyInterceptActive(cfg.DNSProxy) && !cfg.Netfilter.DisableIPv6)
	if err != nil {
		_ = proxy.Close()
		return nil, err
	}
	if a.router != nil {
		if err := a.router.SetDNSInterception(intercept); err != nil {
			stopListeners()
			return nil, fmt.Errorf("failed to preserve DNS routing policy: %w", err)
		}
	}
	if cfg.DNSProxy.DisableRemap53 {
		return &dnsInterceptionRun{mode: models.DNSModeProxy, upstream: proxyConfig.Upstream.Address, stop: func() error { stopListeners(); return nil }}, nil
	}
	overrider := a.nfHelper.PortRemap("DNSOR", 53, cfg.DNSProxy.Host.Port, addrs)
	_ = overrider.SetPolicy(a.currentPolicyScope())
	_ = overrider.SetInterception(intercept)
	if err := overrider.Enable(); err != nil {
		stopListeners()
		return nil, fmt.Errorf("failed to override DNS: %w", err)
	}
	a.setDNSOverrider(overrider)
	return &dnsInterceptionRun{mode: models.DNSModeProxy, upstream: proxyConfig.Upstream.Address, intercept: intercept, stop: func() error {
		a.setDNSOverrider(nil)
		err := overrider.Disable()
		stopListeners()
		return err
	}}, nil
}
