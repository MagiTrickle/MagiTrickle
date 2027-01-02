package magitrickle

import (
	"cmp"
	"context"
	"fmt"

	"magitrickle/models"
	"magitrickle/utils/dnsNFQueue"

	"github.com/rs/zerolog/log"
	"github.com/vishvananda/netlink"
)

// startDNSInterception включает перехват по cfg.DNSProxy.Mode; в auto пробует NFQUEUE и откатывается на прокси.
func (a *App) startDNSInterception(ctx context.Context, errChan chan error, interfaceAddrs []netlink.Addr) (stop func(), err error) {
	cfg := a.cfg().DNSProxy
	mode := cmp.Or(cfg.Mode, models.DNSModeAuto)
	if mode == models.DNSModeAuto && (cfg.DisableRemap53 || cfg.ForceRemap53) {
		// С disableRemap53 запросы в прокси шлёт DNS-сервер; с forceRemap53 внешние запросы на порт 53
		// заворачиваются в прокси (PortRemap), поэтому нужен режим proxy.
		mode = models.DNSModeProxy
	}

	if mode != models.DNSModeProxy {
		if cfg.ForceRemap53 {
			log.Warn().Msg("forceRemap53 is ignored when dnsProxy.mode is nfqueue")
		}
		stop, err := a.startDNSQueue(ctx, errChan)
		if err == nil {
			log.Info().Uint16("queue", cfg.NFQueue.QueueNum).Msg("intercepting DNS responses with NFQUEUE")
			return stop, nil
		}
		if mode == models.DNSModeNFQueue {
			return nil, fmt.Errorf("failed to start NFQUEUE DNS interception: %w", err)
		}
		log.Warn().Err(err).Msg("NFQUEUE is not available, falling back to the DNS proxy")
	}

	log.Info().Msg("intercepting DNS with the DNS proxy")
	return a.startDNSProxy(ctx, errChan, interfaceAddrs)
}

type dnsQueueInterceptor interface {
	Err() <-chan error
	Close() error
}

var openDNSQueue = func(queueNum uint16, maxConcurrent int, handler dnsNFQueue.Hook) (dnsQueueInterceptor, error) {
	return dnsNFQueue.Open(queueNum, maxConcurrent, handler)
}

// startDNSQueue слушает очередь NFQUEUE и направляет в неё DNS-ответы клиентам на всех интерфейсах.
func (a *App) startDNSQueue(ctx context.Context, errChan chan error) (stop func(), err error) {
	cfg := a.cfg()
	interceptor, err := openDNSQueue(cfg.DNSProxy.NFQueue.QueueNum, int(cfg.DNSProxy.MaxConcurrent), a.dnsQueueHook)
	if err != nil {
		return nil, err
	}
	// Очередь слушается раньше правил: с --queue-bypass первые ответы иначе прошли бы мимо.
	queue := a.nfHelper.DNSQueue("DNSQ", cfg.DNSProxy.NFQueue.QueueNum)
	_ = queue.SetPolicy(a.currentPolicyScope())
	if err := queue.Enable(); err != nil {
		_ = interceptor.Close()
		return nil, fmt.Errorf("failed to add NFQUEUE rules: %w", err)
	}
	a.setDNSQueue(queue)

	// Приём остановился — перехвата нет, Start завершается.
	go func() {
		select {
		case err := <-interceptor.Err():
			select {
			case errChan <- err:
			case <-ctx.Done():
			}
		case <-ctx.Done():
		}
	}()

	return func() {
		// Сначала правила, потом очередь: ни один пакет не ждёт в очереди без слушателя.
		a.setDNSQueue(nil)
		_ = queue.Disable()
		_ = interceptor.Close()
	}, nil
}

// startDNSProxy запускает прокси и, если не disableRemap53, перенаправляет в него порт 53; закрывает его Start.
func (a *App) startDNSProxy(ctx context.Context, errChan chan error, interfaceAddrs []netlink.Addr) (stop func(), err error) {
	a.dnsMITM = a.newDNSProxy()
	a.startDNSListeners(ctx, errChan)

	cfg := a.cfg().DNSProxy
	if cfg.DisableRemap53 {
		if cfg.ForceRemap53 {
			log.Warn().Msg("forceRemap53 is ignored when disableRemap53 is enabled")
		}
		return func() {}, nil
	}
	overrider := a.nfHelper.PortRemap("DNSOR", 53, cfg.Host.Port, interfaceAddrs)
	if cfg.ForceRemap53 {
		excludes, err := parseForceRemap53Exclude(cfg.ForceRemap53Exclude)
		if err != nil {
			return nil, fmt.Errorf("failed to parse forceRemap53Exclude: %w", err)
		}
		overrider.SetForceRemap(a.cfg().Link, excludes)
	}
	_ = overrider.SetPolicy(a.currentPolicyScope())
	if err := overrider.Enable(); err != nil {
		return nil, fmt.Errorf("failed to override DNS: %v", err)
	}
	a.setDNSOverrider(overrider)
	return func() {
		a.setDNSOverrider(nil)
		_ = overrider.Disable()
	}, nil
}
