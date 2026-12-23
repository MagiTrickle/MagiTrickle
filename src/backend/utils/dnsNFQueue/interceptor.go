// Package dnsNFQueue перехватывает DNS-ответы через NFQUEUE; какие пакеты попадают в очередь, решают правила
// iptables (netfilterTools.DNSQueue), а здесь очередь только слушается.
package dnsNFQueue

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	nfqueue "github.com/florianl/go-nfqueue/v2"
	"github.com/mdlayher/netlink"
	"github.com/miekg/dns"
	"github.com/rs/zerolog/log"
	"golang.org/x/sys/unix"
)

const defaultMaxConcurrent = 64

// Hook получает DNS-ответ msg для клиента client и возвращает замену или nil (ответ уходит как есть).
// При canModify == false (TCP) ответ менять нельзя. Пакет ждёт возврата hook.
type Hook func(client net.Addr, msg *dns.Msg, network string, canModify bool) *dns.Msg

// Interceptor слушает одну очередь NFQUEUE и обрабатывает пакеты в ограниченном пуле горутин,
// чтобы чтение сокета и батчинг FakeIP не блокировались на одном ответе.
type Interceptor struct {
	nf        *nfqueue.Nfqueue
	hook      Hook
	ctx       context.Context
	cancel    context.CancelFunc
	errs      chan error
	sem       chan struct{}
	wg        sync.WaitGroup
	verdictMu sync.Mutex
	closed    bool
	verdictFn func(id uint32, modified []byte) error
}

// Open привязывается к очереди queueNum; ошибка — очередь недоступна (нет модуля, занята, нет прав).
// maxConcurrent ограничивает число одновременно обрабатываемых пакетов (<= 0 — defaultMaxConcurrent).
func Open(queueNum uint16, maxConcurrent int, hook Hook) (*Interceptor, error) {
	nf, err := nfqueue.Open(&nfqueue.Config{
		NfQueue:      queueNum,
		MaxPacketLen: 0xffff,
		Copymode:     nfqueue.NfQnlCopyPacket,
		// Переполненная очередь пропускает пакеты, а не теряет их.
		Flags:        nfqueue.NfQaCfgFlagFailOpen,
		WriteTimeout: time.Second,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to open nfqueue: %w", err)
	}
	// Без этого переполненный буфер сокета обрывал бы приём ошибкой ENOBUFS.
	_ = nf.SetOption(netlink.NoENOBUFS, true)

	if maxConcurrent <= 0 {
		maxConcurrent = defaultMaxConcurrent
	}
	ctx, cancel := context.WithCancel(context.Background())
	i := &Interceptor{
		nf:     nf,
		hook:   hook,
		ctx:    ctx,
		cancel: cancel,
		errs:   make(chan error, 1),
		sem:    make(chan struct{}, maxConcurrent),
	}
	i.verdictFn = i.nfVerdict
	if err := nf.RegisterWithErrorFunc(ctx, i.handle, i.onError(ctx)); err != nil {
		cancel()
		_ = nf.Close()
		return nil, fmt.Errorf("failed to bind nfqueue %d: %w", queueNum, err)
	}
	return i, nil
}

// Err отдаёт ошибку, на которой приём остановился; дальше пакеты идут мимо очереди.
func (i *Interceptor) Err() <-chan error {
	return i.errs
}

// Close отвязывается от очереди и ждёт окончания приёма и всех запущенных обработчиков.
func (i *Interceptor) Close() error {
	i.cancel()
	i.verdictMu.Lock()
	i.closed = true
	i.verdictMu.Unlock()
	var err error
	if i.nf != nil {
		err = i.nf.Close()
	}
	i.wg.Wait()
	return err
}

func (i *Interceptor) handle(a nfqueue.Attribute) int {
	if a.PacketID == nil {
		return 0
	}
	id := *a.PacketID
	var payload []byte
	if a.Payload != nil {
		payload = *a.Payload
	}

	select {
	case i.sem <- struct{}{}:
	case <-i.ctx.Done():
		return 1
	}
	i.wg.Add(1)
	go func() {
		defer i.wg.Done()
		defer func() { <-i.sem }()
		i.handlePacket(id, payload)
	}()
	return 0
}

func (i *Interceptor) handlePacket(id uint32, payload []byte) {
	var modified []byte
	if payload != nil {
		modified = i.process(payload)
	}
	i.sendVerdict(id, modified)
}

func (i *Interceptor) sendVerdict(id uint32, modified []byte) {
	// go-nfqueue's setVerdict calls Con.SetWriteDeadline + Con.Send without locking.
	i.verdictMu.Lock()
	defer i.verdictMu.Unlock()
	if i.closed {
		return
	}
	if err := i.verdictFn(id, modified); err != nil {
		log.Error().Err(err).Uint32("packetId", id).Msg("failed to set nfqueue verdict")
	}
}

func (i *Interceptor) nfVerdict(id uint32, modified []byte) error {
	if modified != nil {
		return i.nf.SetVerdictModPacket(id, nfqueue.NfAccept, modified)
	}
	return i.nf.SetVerdict(id, nfqueue.NfAccept)
}

// process не даёт панике в hook остановить приём: пакет тогда уходит как есть.
func (i *Interceptor) process(packet []byte) (modified []byte) {
	defer func() {
		if r := recover(); r != nil {
			log.Error().Interface("panic", r).Msg("DNS packet processing panicked, passing the packet unchanged")
			modified = nil
		}
	}()
	return processPacket(packet, i.hook)
}

func (i *Interceptor) onError(ctx context.Context) nfqueue.ErrorFunc {
	return func(err error) int {
		if ctx.Err() != nil {
			return 1
		}
		var opErr *netlink.OpError
		if errors.As(err, &opErr) && (opErr.Timeout() || opErr.Temporary()) {
			return 0
		}
		if errors.Is(err, unix.ENOBUFS) {
			log.Warn().Err(err).Msg("nfqueue socket overflow, some DNS responses were not intercepted")
			return 0
		}
		select {
		case i.errs <- fmt.Errorf("nfqueue receive failed: %w", err):
		default:
		}
		return 1
	}
}
