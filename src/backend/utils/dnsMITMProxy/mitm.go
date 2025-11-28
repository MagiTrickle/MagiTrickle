package dnsMITMProxy

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/miekg/dns"
	"github.com/rs/zerolog/log"
)

type DNSMITMProxy struct {
	UpstreamDNSAddress string
	UpstreamDNSPort    uint16

	RequestHook  func(net.Addr, dns.Msg, string) (*dns.Msg, *dns.Msg, error)
	ResponseHook func(net.Addr, dns.Msg, dns.Msg, string) (*dns.Msg, error)

	udpBufPool sync.Pool
	tcpBufPool sync.Pool
	udpWorkers int
	tcpWorkers int
}

func (p *DNSMITMProxy) initPools() {
	if p.udpWorkers <= 0 {
		p.udpWorkers = 32
	}
	if p.tcpWorkers <= 0 {
		p.tcpWorkers = 32
	}
	if p.udpBufPool.New == nil {
		p.udpBufPool.New = func() any {
			return make([]byte, dns.MaxMsgSize)
		}
	}
	if p.tcpBufPool.New == nil {
		p.tcpBufPool.New = func() any {
			return make([]byte, dns.MaxMsgSize)
		}
	}
}

func (p *DNSMITMProxy) getUDPBuffer() []byte {
	p.initPools()
	return p.udpBufPool.Get().([]byte)
}

func (p *DNSMITMProxy) putUDPBuffer(buf []byte) {
	p.udpBufPool.Put(buf[:cap(buf)])
}

func (p *DNSMITMProxy) getTCPBuffer() []byte {
	p.initPools()
	return p.tcpBufPool.Get().([]byte)
}

func (p *DNSMITMProxy) putTCPBuffer(buf []byte) {
	p.tcpBufPool.Put(buf[:cap(buf)])
}

func (p *DNSMITMProxy) requestDNS(req []byte, network string) ([]byte, error) {
	upstreamConn, err := net.Dial(network, net.JoinHostPort(p.UpstreamDNSAddress, fmt.Sprintf("%d", p.UpstreamDNSPort)))
	if err != nil {
		return nil, fmt.Errorf("failed to dial DNS upstream: %w", err)
	}
	defer func() { _ = upstreamConn.Close() }()

	err = upstreamConn.SetDeadline(time.Now().Add(time.Second * 5))
	if err != nil {
		return nil, fmt.Errorf("failed to set deadline: %w", err)
	}

	if network == "tcp" {
		err = binary.Write(upstreamConn, binary.BigEndian, uint16(len(req)))
		if err != nil {
			return nil, fmt.Errorf("failed to write length: %w", err)
		}
	}

	_, err = upstreamConn.Write(req)
	if err != nil {
		return nil, fmt.Errorf("failed to write request: %w", err)
	}

	var resp []byte
	if network == "tcp" {
		var respLen uint16
		err = binary.Read(upstreamConn, binary.BigEndian, &respLen)
		if err != nil {
			return nil, fmt.Errorf("failed to read length: %w", err)
		}
		resp = make([]byte, respLen)
	} else {
		resp = make([]byte, dns.MaxMsgSize)
	}

	n, err := upstreamConn.Read(resp)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	return resp[:n], nil
}

func (p *DNSMITMProxy) processReq(clientAddr net.Addr, req []byte, network string) ([]byte, error) {
	var reqMsg dns.Msg
	if p.RequestHook != nil || p.ResponseHook != nil {
		err := reqMsg.Unpack(req)
		if err != nil {
			return nil, fmt.Errorf("failed to parse request: %w", err)
		}
	}

	if p.RequestHook != nil {
		modifiedReq, modifiedResp, err := p.RequestHook(clientAddr, reqMsg, network)
		if err != nil {
			return nil, fmt.Errorf("request hook error: %w", err)
		}
		if modifiedResp != nil {
			resp, err := modifiedResp.Pack()
			if err != nil {
				return nil, fmt.Errorf("failed to send modified response: %w", err)
			}
			return resp, nil
		}
		if modifiedReq != nil {
			reqMsg = *modifiedReq
			req, err = reqMsg.Pack()
			if err != nil {
				return nil, fmt.Errorf("failed to pack modified request: %w", err)
			}
		}
	}

	resp, err := p.requestDNS(req, network)
	if err != nil {
		return nil, fmt.Errorf("failed to send request: %w", err)
	}

	if p.ResponseHook != nil {
		var respMsg dns.Msg
		err = respMsg.Unpack(resp)
		if err != nil {
			return nil, fmt.Errorf("failed to parse response: %w", err)
		}

		modifiedResp, err := p.ResponseHook(clientAddr, reqMsg, respMsg, network)
		if err != nil {
			return nil, fmt.Errorf("response hook error: %w", err)
		}
		if modifiedResp != nil {
			resp, err = modifiedResp.Pack()
			if err != nil {
				return nil, fmt.Errorf("failed to send modified response: %w", err)
			}
			return resp, nil
		}
	}

	return resp, nil
}

func (p *DNSMITMProxy) ListenTCP(ctx context.Context, addr *net.TCPAddr) error {
	p.initPools()
	listener, err := net.ListenTCP("tcp", addr)
	if err != nil {
		return fmt.Errorf("failed to listen tcp port: %v", err)
	}
	defer func() { _ = listener.Close() }()

	sem := make(chan struct{}, p.tcpWorkers)

	for {
		// Exit if context is done
		if ctx.Err() != nil {
			return nil
		}

		conn, err := listener.Accept()
		if err != nil {
			log.Error().Err(err).Msg("tcp connection error")
			continue
		}

		select {
		case sem <- struct{}{}:
		default:
			log.Warn().Msg("tcp worker limit reached, dropping connection")
			_ = conn.Close()
			continue
		}

		go func(clientConn net.Conn) {
			defer func() {
				<-sem
				_ = clientConn.Close()
			}()

			var respLen uint16
			if err = binary.Read(clientConn, binary.BigEndian, &respLen); err != nil {
				log.Error().Err(err).Msg("failed to read length")
				return
			}

			buf := p.getTCPBuffer()
			if int(respLen) > len(buf) {
				p.putTCPBuffer(buf)
				log.Error().Msg("tcp request length exceeds buffer")
				return
			}

			req := buf[:int(respLen)]
			if _, err = io.ReadFull(clientConn, req); err != nil {
				p.putTCPBuffer(buf)
				log.Error().Err(err).Msg("failed to read tcp request")
				return
			}

			resp, err := p.processReq(clientConn.RemoteAddr(), req, "tcp")
			p.putTCPBuffer(buf)
			if err != nil {
				var networkErr net.Error
				if errors.As(err, &networkErr) && networkErr.Timeout() {
					log.Warn().Err(err).Msg("connection deadline exceeded")
				} else {
					log.Error().Err(err).Msg("failed to process request")
				}
				return
			}

			err = binary.Write(clientConn, binary.BigEndian, uint16(len(resp)))
			if err != nil {
				log.Error().Err(err).Msg("failed to send length")
				return
			}
			_, err = clientConn.Write(resp)
			if err != nil {
				log.Error().Err(err).Msg("failed to send response")
				return
			}
		}(conn)
	}
}

func (p *DNSMITMProxy) ListenUDP(ctx context.Context, addr *net.UDPAddr) error {
	p.initPools()
	conn, err := net.ListenUDP("udp", addr)
	if err != nil {
		return fmt.Errorf("failed to listen udp port: %v", err)
	}
	defer func() { _ = conn.Close() }()

	type udpJob struct {
		buffer []byte
		data   []byte
		addr   *net.UDPAddr
	}

	jobs := make(chan udpJob, p.udpWorkers*2)
	for i := 0; i < p.udpWorkers; i++ {
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case job := <-jobs:
					if job.buffer == nil {
						continue
					}
					resp, err := p.processReq(job.addr, job.data, "udp")
					p.putUDPBuffer(job.buffer)
					if err != nil {
						var networkErr net.Error
						if errors.As(err, &networkErr) && networkErr.Timeout() {
							log.Warn().Err(err).Msg("connection deadline exceeded")
						} else {
							log.Error().Err(err).Msg("failed to process request")
						}
						continue
					}

					if _, err = conn.WriteToUDP(resp, job.addr); err != nil {
						log.Error().Err(err).Msg("failed to send response")
					}
				}
			}
		}()
	}

	for {
		// Exit if context is done
		if ctx.Err() != nil {
			return nil
		}

		buf := p.getUDPBuffer()
		n, clientAddr, err := conn.ReadFromUDP(buf)
		if err != nil {
			p.putUDPBuffer(buf)
			log.Error().Err(err).Msg("failed to read udp request")
			continue
		}

		job := udpJob{
			buffer: buf,
			data:   buf[:n],
			addr:   clientAddr,
		}

		select {
		case jobs <- job:
		default:
			p.putUDPBuffer(buf)
			log.Warn().Msg("udp worker backlog full, dropping packet")
		}
	}
}
