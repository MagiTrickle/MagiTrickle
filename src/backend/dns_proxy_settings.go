package magitrickle

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"magitrickle/app"
	"magitrickle/models"
)

func dnsProxyRevision(cfg models.AppConfig) string {
	// Include the immutable context as well: a form based on another upstream,
	// address family or interface list must be reloaded before it can apply.
	body, _ := json.Marshal(struct {
		Proxy      models.AppConfigDNSProxy
		Link       []string
		IPv4, IPv6 bool
	}{cfg.DNSProxy, cfg.Link, cfg.Netfilter.DisableIPv4, cfg.Netfilter.DisableIPv6})
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// dnsProxyStatusLocked requires dnsControl.mu and never returns mutable config slices.
func (a *App) dnsProxyStatusLocked() models.DNSProxyStatus {
	c := a.cfg()
	excluded := append([]string{}, c.DNSProxy.InterceptExclude...)
	mode := "stopped"
	if a.dnsControl.run != nil {
		mode = a.dnsControl.run.mode
	}
	return models.DNSProxyStatus{
		Settings: models.DNSProxyInterceptionSettings{InterceptAll: c.DNSProxy.InterceptAll, InterceptExclude: excluded},
		Revision: dnsProxyRevision(*c),
		Context: models.DNSProxyContext{
			Mode: cmp.Or(c.DNSProxy.Mode, models.DNSModeAuto), DisableRemap53: c.DNSProxy.DisableRemap53,
			Link:     append([]string{}, c.Link...),
			Host:     models.DNSProxyEndpoint{Address: c.DNSProxy.Host.Address, Port: c.DNSProxy.Host.Port},
			Upstream: models.DNSProxyEndpoint{Address: c.DNSProxy.Upstream.Address, Port: c.DNSProxy.Upstream.Port},
		},
		Runtime: models.DNSProxyRuntime{Mode: mode},
	}
}

func (a *App) DNSProxyStatus() models.DNSProxyStatus {
	a.dnsControl.mu.Lock()
	defer a.dnsControl.mu.Unlock()
	return a.dnsProxyStatusLocked()
}

func (a *App) SetDNSProxySettings(ctx context.Context, desired models.DNSProxyInterceptionSettings, revision string) (models.DNSProxyStatus, error) {
	normalized, err := models.NormalizeDNSProxyInterception(desired)
	if err != nil {
		return a.DNSProxyStatus(), fmt.Errorf("%w: %v", app.ErrDNSProxyInvalid, err)
	}
	d := &a.dnsControl
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return a.dnsProxyStatusLocked(), err
	}
	if a.enabled.Load() && !d.ready {
		return a.dnsProxyStatusLocked(), app.ErrDNSProxyBusy
	}
	// Freeze the context until the new interception is ready. Other settings and
	// group updates cannot be saved with a transient DNS configuration.
	a.stateMu.Lock()
	previous := *a.cfg()
	if revision == "" || revision != dnsProxyRevision(previous) {
		a.stateMu.Unlock()
		return a.dnsProxyStatusLocked(), app.ErrDNSProxyRevision
	}
	next := previous
	next.DNSProxy.InterceptAll = normalized.InterceptAll
	next.DNSProxy.InterceptExclude = normalized.InterceptExclude
	if err := validateAppConfig(&next); err != nil {
		a.stateMu.Unlock()
		return a.dnsProxyStatusLocked(), fmt.Errorf("%w: %v", app.ErrDNSProxyInvalid, err)
	}
	changed := previous.DNSProxy.InterceptAll != next.DNSProxy.InterceptAll || !slices.Equal(previous.DNSProxy.InterceptExclude, next.DNSProxy.InterceptExclude)
	runtimeChange := changed && (models.DNSProxyInterceptActive(previous.DNSProxy) || models.DNSProxyInterceptActive(next.DNSProxy))
	if runtimeChange && d.run != nil {
		// Resolve a hostname before disturbing live DNS. Keep the configured name
		// in the saved snapshot, but use this same numeric upstream for the new
		// proxy and its exemption throughout the runtime.
		launchConfig := next
		_, proxyConfig, preflightErr := dnsInterceptOptions(ctx, next)
		if preflightErr != nil {
			a.stateMu.Unlock()
			return a.dnsProxyStatusLocked(), &app.DNSProxyApplyError{Code: "APPLY_FAILED", Err: preflightErr}
		}
		launchConfig.DNSProxy = proxyConfig
		oldRun := d.run
		stopErr := oldRun.stop()
		d.run = nil
		var startErr error
		if stopErr == nil {
			d.run, startErr = a.launchDNS(d.ctx, d.errChan, launchConfig, d.addrs)
		}
		if err := errors.Join(stopErr, startErr); err != nil {
			// No new config has been published. Recreate the previous listeners,
			// bypass dispatcher and NAT/queue rules before rejecting the change.
			restoreConfig := previous
			restoreConfig.DNSProxy.Mode = oldRun.mode
			if oldRun.upstream != "" {
				restoreConfig.DNSProxy.Upstream.Address = oldRun.upstream
			}
			restored, restoreErr := a.launchDNS(d.ctx, d.errChan, restoreConfig, d.addrs)
			d.run = restored
			a.stateMu.Unlock()
			code := "APPLY_FAILED"
			if restoreErr != nil {
				code = "ROLLBACK_FAILED"
				d.ready = false
				select {
				case d.errChan <- fmt.Errorf("DNS interception rollback failed: %w", restoreErr):
				default:
				}
			}
			return a.dnsProxyStatusLocked(), &app.DNSProxyApplyError{Code: code, Err: errors.Join(err, restoreErr)}
		}
	}
	a.config.Store(&next)
	a.stateMu.Unlock()
	if err := a.SaveConfig(); err != nil {
		return a.dnsProxyStatusLocked(), &app.DNSProxyApplyError{Code: "PERSISTENCE_FAILED", Applied: true, Err: err}
	}
	return a.dnsProxyStatusLocked(), nil
}
