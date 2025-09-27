package app

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"syscall"
	"time"

	dnsMitmProxy "magitrickle/dns-mitm-proxy"
	netfilterHelper "magitrickle/netfilter-helper"
	"magitrickle/records"

	"github.com/miekg/dns"
	"github.com/rs/zerolog/log"
)

func (a *App) initDNSMITM() {
	a.dnsMITM = &dnsMitmProxy.DNSMITMProxy{
		UpstreamDNSAddress: a.config.DNSProxy.Upstream.Address,
		UpstreamDNSPort:    a.config.DNSProxy.Upstream.Port,
		RequestHook:        a.dnsRequestHook,
		ResponseHook:       a.dnsResponseHook,
	}
	a.records = records.New()
}

func (a *App) startDNSListeners(ctx context.Context, errChan chan error) {
	listenAddrs := a.dnsListenAddresses()

	for _, addrStr := range listenAddrs {
		addrStr := addrStr
		go func() {
			addr, err := net.ResolveUDPAddr("udp", addrStr)
			if err != nil {
				errChan <- fmt.Errorf("failed to resolve udp address %s: %w", addrStr, err)
				return
			}
			if err = a.dnsMITM.ListenUDP(ctx, addr); err != nil {
				if a.shouldSuppressListenErr(addrStr, err) {
					log.Debug().Err(err).Str("address", addrStr).Msg("skip duplicate UDP listener")
					return
				}
				errChan <- fmt.Errorf("failed to serve DNS UDP proxy on %s: %w", addrStr, err)
			}
		}()
	}

	for _, addrStr := range listenAddrs {
		addrStr := addrStr
		go func() {
			addr, err := net.ResolveTCPAddr("tcp", addrStr)
			if err != nil {
				errChan <- fmt.Errorf("failed to resolve tcp address %s: %w", addrStr, err)
				return
			}
			if err = a.dnsMITM.ListenTCP(ctx, addr); err != nil {
				if a.shouldSuppressListenErr(addrStr, err) {
					log.Debug().Err(err).Str("address", addrStr).Msg("skip duplicate TCP listener")
					return
				}
				errChan <- fmt.Errorf("failed to serve DNS TCP proxy on %s: %w", addrStr, err)
			}
		}()
	}
}

func (a *App) dnsListenAddresses() []string {
	portStr := strconv.Itoa(int(a.config.DNSProxy.Host.Port))
	host := strings.TrimSpace(a.config.DNSProxy.Host.Address)
	host = strings.Trim(host, "[]")
	if host == "" {
		host = "::"
	}

	var addrs []string
	if ip, err := netip.ParseAddr(host); err == nil {
		addrs = append(addrs, net.JoinHostPort(ip.String(), portStr))
		if ip.Is6() && ip.IsUnspecified() {
			addrs = append(addrs, net.JoinHostPort("0.0.0.0", portStr))
		}
	} else {
		if host == "::" {
			addrs = append(addrs, net.JoinHostPort("::", portStr))
			addrs = append(addrs, net.JoinHostPort("0.0.0.0", portStr))
		} else {
			addrs = append(addrs, net.JoinHostPort(host, portStr))
		}
	}

	unique := make(map[string]struct{})
	result := make([]string, 0, len(addrs))
	for _, addr := range addrs {
		if _, ok := unique[addr]; ok {
			continue
		}
		unique[addr] = struct{}{}
		result = append(result, addr)
	}
	return result
}

func (a *App) shouldSuppressListenErr(addr string, err error) bool {
	switch {
	case errors.Is(err, syscall.EADDRINUSE):
		return strings.HasPrefix(addr, "0.0.0.0:") || strings.HasPrefix(addr, "[::]:")
	case errors.Is(err, syscall.EADDRNOTAVAIL), errors.Is(err, syscall.EAFNOSUPPORT):
		return strings.HasPrefix(addr, "[::]:")
	default:
		return false
	}
}

// dnsRequestHook обрабатывает входящие DNS-запросы
func (a *App) dnsRequestHook(clientAddr net.Addr, reqMsg dns.Msg, network string) (*dns.Msg, *dns.Msg, error) {
	var clientAddrStr string
	if clientAddr != nil {
		clientAddrStr = clientAddr.String()
	}
	idStr := fmt.Sprintf("%04x", reqMsg.Id)

	log.Debug().
		Str("id", idStr).
		Str("clientAddr", clientAddrStr).
		Str("network", network).
		Msg("request received")

	for _, q := range reqMsg.Question {
		log.Info().
			Str("id", idStr).
			Str("name", q.Name).
			Int("qtype", int(q.Qtype)).
			Int("qclass", int(q.Qclass)).
			Str("clientAddr", clientAddrStr).
			Str("network", network).
			Msg("requested record")
	}

	if a.config.DNSProxy.DisableFakePTR {
		return nil, nil, nil
	}

	if len(reqMsg.Question) == 1 && reqMsg.Question[0].Qtype == dns.TypePTR {
		respMsg := &dns.Msg{
			MsgHdr: dns.MsgHdr{
				Id:                 reqMsg.Id,
				Response:           true,
				RecursionAvailable: true,
				Rcode:              dns.RcodeNameError,
			},
			Question: reqMsg.Question,
		}
		return nil, respMsg, nil
	}

	return nil, nil, nil
}

// dnsResponseHook обрабатывает ответы DNS
func (a *App) dnsResponseHook(clientAddr net.Addr, reqMsg dns.Msg, respMsg dns.Msg, network string) (*dns.Msg, error) {
	defer a.handleMessage(respMsg, clientAddr, network)

	if a.config.DNSProxy.DisableDropAAAA {
		return nil, nil
	}

	// фильтрация записей AAAA
	var filteredAnswers []dns.RR
	for _, answer := range respMsg.Answer {
		if answer.Header().Rrtype != dns.TypeAAAA {
			filteredAnswers = append(filteredAnswers, answer)
		}
	}
	respMsg.Answer = filteredAnswers

	return &respMsg, nil
}

// handleMessage обрабатывает полученное DNS-сообщение
func (a *App) handleMessage(msg dns.Msg, clientAddr net.Addr, network string) {
	if msg.Rcode != dns.RcodeSuccess {
		var clientAddrStr string
		if clientAddr != nil {
			clientAddrStr = clientAddr.String()
		}
		log.Warn().
			Str("id", fmt.Sprintf("%04x", msg.Id)).
			Str("clientAddr", clientAddrStr).
			Str("network", network).
			Msg("unprocessable response")

		return
	}

	for _, rr := range msg.Answer {
		if rr == nil {
			continue
		}

		switch v := rr.(type) {
		case *dns.A:
			a.processARecord(*v, msg.Id, clientAddr, network)
		case *dns.AAAA:
			a.processAAAARecord(*v, msg.Id, clientAddr, network)
		case *dns.CNAME:
			a.processCNameRecord(*v, msg.Id, clientAddr, network)
		}
	}
}

func (a *App) processARecord(aRecord dns.A, id uint16, clientAddr net.Addr, network string) {
	var clientAddrStr string
	if clientAddr != nil {
		clientAddrStr = clientAddr.String()
	}
	idStr := fmt.Sprintf("%04x", id)

	if len(aRecord.A) != 4 {
		log.Warn().
			Str("id", idStr).
			Str("name", aRecord.Hdr.Name).
			Str("address", aRecord.A.String()).
			Int("ttl", int(aRecord.Hdr.Ttl)).
			Str("clientAddr", clientAddrStr).
			Str("network", network).
			Msg("unprocessable A response")
		return
	}

	log.Debug().
		Str("id", idStr).
		Str("name", aRecord.Hdr.Name).
		Str("address", aRecord.A.String()).
		Int("ttl", int(aRecord.Hdr.Ttl)).
		Str("clientAddr", clientAddrStr).
		Str("network", network).
		Msg("processing A record")

	ttlDuration := aRecord.Hdr.Ttl + a.config.Netfilter.IPSet.AdditionalTTL

	a.records.AddAddress(aRecord.Hdr.Name[:len(aRecord.Hdr.Name)-1], aRecord.A, ttlDuration)

	names := a.records.GetAliases(aRecord.Hdr.Name[:len(aRecord.Hdr.Name)-1])
	for _, group := range a.groups {
	Rule:
		for _, domain := range group.Rules {
			if !domain.IsEnabled() {
				continue
			}
			for _, name := range names {
				if !domain.IsMatch(name) {
					continue
				}

				// TODO: Check already existed
				subnet := netfilterHelper.IPv4Subnet{Address: [4]byte(aRecord.A)}
				if err := group.AddIPv4Subnet(subnet, &ttlDuration); err != nil {
					log.Error().
						Err(err).
						Str("subnet", subnet.String()).
						Str("aRecordDomain", aRecord.Hdr.Name).
						Str("cNameDomain", name).
						Msg("failed to add subnet")
				} else {
					log.Debug().
						Str("subnet", subnet.String()).
						Str("aRecordDomain", aRecord.Hdr.Name).
						Str("cNameDomain", name).
						Msg("added subnet")
				}

				log.Info().
					Str("name", aRecord.Hdr.Name).
					Str("address", aRecord.A.String()).
					Str("group", group.Name).
					Str("groupId", group.ID.String()).
					Msg("added to routing")

				break Rule
			}
		}
	}
}

func (a *App) processAAAARecord(aaaaRecord dns.AAAA, id uint16, clientAddr net.Addr, network string) {
	var clientAddrStr string
	if clientAddr != nil {
		clientAddrStr = clientAddr.String()
	}
	idStr := fmt.Sprintf("%04x", id)

	if len(aaaaRecord.AAAA) != 16 {
		log.Warn().
			Str("id", idStr).
			Str("name", aaaaRecord.Hdr.Name).
			Str("address", aaaaRecord.AAAA.String()).
			Int("ttl", int(aaaaRecord.Hdr.Ttl)).
			Str("clientAddr", clientAddrStr).
			Str("network", network).
			Msg("unprocessable AAAA response")
		return
	}

	log.Debug().
		Str("id", idStr).
		Str("name", aaaaRecord.Hdr.Name).
		Str("address", aaaaRecord.AAAA.String()).
		Int("ttl", int(aaaaRecord.Hdr.Ttl)).
		Str("clientAddr", clientAddrStr).
		Str("network", network).
		Msg("processing AAAA record")

	ttlDuration := aaaaRecord.Hdr.Ttl + a.config.Netfilter.IPSet.AdditionalTTL

	a.records.AddAddress(aaaaRecord.Hdr.Name[:len(aaaaRecord.Hdr.Name)-1], aaaaRecord.AAAA, ttlDuration)

	names := a.records.GetAliases(aaaaRecord.Hdr.Name[:len(aaaaRecord.Hdr.Name)-1])
	for _, group := range a.groups {
	Rule:
		for _, domain := range group.Rules {
			if !domain.IsEnabled() {
				continue
			}
			for _, name := range names {
				if !domain.IsMatch(name) {
					continue
				}

				// TODO: Check already existed
				subnet := netfilterHelper.IPv6Subnet{Address: [16]byte(aaaaRecord.AAAA)}
				if err := group.AddIPv6Subnet(subnet, &ttlDuration); err != nil {
					log.Error().
						Err(err).
						Str("subnet", subnet.String()).
						Str("aaaaRecordDomain", aaaaRecord.Hdr.Name).
						Str("cNameDomain", name).
						Msg("failed to add subnet")
				} else {
					log.Debug().
						Str("subnet", subnet.String()).
						Str("aaaaRecordDomain", aaaaRecord.Hdr.Name).
						Str("cNameDomain", name).
						Msg("added subnet")
				}

				log.Info().
					Str("name", aaaaRecord.Hdr.Name).
					Str("address", aaaaRecord.AAAA.String()).
					Str("group", group.Name).
					Str("groupId", group.ID.String()).
					Msg("added to routing")

				break Rule
			}
		}
	}
}

func (a *App) processCNameRecord(cNameRecord dns.CNAME, id uint16, clientAddr net.Addr, network string) {
	var clientAddrStr string
	if clientAddr != nil {
		clientAddrStr = clientAddr.String()
	}
	idStr := fmt.Sprintf("%04x", id)

	log.Debug().
		Str("id", idStr).
		Str("name", cNameRecord.Hdr.Name).
		Str("cname", cNameRecord.Target).
		Int("ttl", int(cNameRecord.Hdr.Ttl)).
		Str("clientAddr", clientAddrStr).
		Str("network", network).
		Msg("processing CNAME record")

	ttlDuration := cNameRecord.Hdr.Ttl + a.config.Netfilter.IPSet.AdditionalTTL

	a.records.AddAlias(cNameRecord.Hdr.Name[:len(cNameRecord.Hdr.Name)-1],
		cNameRecord.Target[:len(cNameRecord.Target)-1],
		ttlDuration)

	now := time.Now()
	addresses := a.records.GetAddresses(cNameRecord.Hdr.Name[:len(cNameRecord.Hdr.Name)-1])
	aliases := a.records.GetAliases(cNameRecord.Hdr.Name[:len(cNameRecord.Hdr.Name)-1])
	for _, group := range a.groups {
	Rule:
		for _, domain := range group.Rules {
			if !domain.IsEnabled() {
				continue
			}
			for _, alias := range aliases {
				if !domain.IsMatch(alias) {
					continue
				}

				log.Info().
					Str("name", cNameRecord.Hdr.Name).
					Str("cname", cNameRecord.Target).
					Str("group", group.Name).
					Str("groupId", group.ID.String()).
					Msg("added alias")

				for _, address := range addresses {
					ttlDuration := address.Deadline.Sub(now).Seconds()
					if ttlDuration <= 0 {
						continue
					}
					ttl := uint32(ttlDuration)

					if len(address.Address) == net.IPv4len {
						subnet := netfilterHelper.IPv4Subnet{Address: [4]byte(address.Address)}
						if err := group.AddIPv4Subnet(subnet, &ttl); err != nil {
							log.Error().
								Err(err).
								Str("subnet", subnet.String()).
								Str("cNameDomain", alias).
								Msg("failed to add subnet")
						}
						log.Debug().
							Str("subnet", subnet.String()).
							Str("cNameDomain", alias).
							Msg("added subnet")
					} else if len(address.Address) == net.IPv6len {
						subnet := netfilterHelper.IPv6Subnet{Address: [16]byte(address.Address)}
						if err := group.AddIPv6Subnet(subnet, &ttl); err != nil {
							log.Error().
								Err(err).
								Str("subnet", subnet.String()).
								Str("cNameDomain", alias).
								Msg("failed to add subnet")
						}
						log.Debug().
							Str("subnet", subnet.String()).
							Str("cNameDomain", alias).
							Msg("added subnet")
					}
				}
				continue Rule
			}
		}
	}
}
