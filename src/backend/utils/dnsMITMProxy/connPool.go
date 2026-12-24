package dnsMITMProxy

import (
	"context"
	"errors"
	"net"
	"sync"
)

// connPool is a simple connection pool based on a channel
type connPool struct {
	network string
	addr    string
	pool    chan net.Conn
	maxIdle uint
	mu      sync.Mutex
	closed  bool
	// Optional dialer for deterministic lifetime tests; nil uses net.Dialer.
	dialContext func(context.Context, string, string) (net.Conn, error)
}

var errPoolClosed = errors.New("pool is closed")

func newConnPool(network, addr string, maxIdle uint) *connPool {
	return &connPool{
		network: network,
		addr:    addr,
		pool:    make(chan net.Conn, maxIdle),
		maxIdle: maxIdle,
	}
}

func (p *connPool) Get(ctx context.Context) (net.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, errPoolClosed
	}

	// The closed check and channel access are one operation. Close must not
	// turn this receive into a successful nil connection.
	select {
	case conn := <-p.pool:
		p.mu.Unlock()
		return conn, nil
	default:
		p.mu.Unlock()
	}
	// Network I/O never holds the pool lock. Recheck afterwards because a DNS
	// runtime switch can close the pool while the upstream dial is in flight.
	dial := p.dialContext
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	conn, err := dial(ctx, p.network, p.addr)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	closed := p.closed
	p.mu.Unlock()
	if closed {
		_ = conn.Close()
		return nil, errPoolClosed
	}
	return conn, nil
}

func (p *connPool) Put(conn net.Conn) {
	if conn == nil {
		return
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		_ = conn.Close()
		return
	}
	select {
	case p.pool <- conn:
		p.mu.Unlock()
	default:
		p.mu.Unlock()
		_ = conn.Close()
	}
}

func (p *connPool) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	close(p.pool)
	p.mu.Unlock()

	for conn := range p.pool {
		_ = conn.Close()
	}
}
