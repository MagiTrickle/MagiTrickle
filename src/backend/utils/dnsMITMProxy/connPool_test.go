package dnsMITMProxy

import (
	"context"
	"errors"
	"net"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type poolTrackedConn struct {
	net.Conn
	closed atomic.Bool
}

func newPoolTrackedConn() *poolTrackedConn {
	conn, peer := net.Pipe()
	_ = peer.Close()
	return &poolTrackedConn{Conn: conn}
}

func (c *poolTrackedConn) Close() error {
	c.closed.Store(true)
	return c.Conn.Close()
}

func TestConnPoolConcurrentCloseGetPut(t *testing.T) {
	for range 32 {
		pool := newConnPool("unused", "unused", 8)
		var mu sync.Mutex
		var created []*poolTrackedConn
		newConn := func() net.Conn {
			conn := newPoolTrackedConn()
			mu.Lock()
			created = append(created, conn)
			mu.Unlock()
			return conn
		}
		pool.dialContext = func(context.Context, string, string) (net.Conn, error) { return newConn(), nil }
		for range 8 {
			pool.Put(newConn())
		}
		start := make(chan struct{})
		var workers sync.WaitGroup
		for range 8 {
			workers.Add(1)
			go func() {
				defer workers.Done()
				<-start
				for range 32 {
					conn, err := pool.Get(context.Background())
					if errors.Is(err, errPoolClosed) {
						return
					}
					if err != nil || conn == nil {
						t.Errorf("Get returned connection=%v error=%v", conn, err)
						return
					}
					runtime.Gosched()
					pool.Put(conn)
				}
			}()
		}
		workers.Add(2)
		for range 2 {
			go func() {
				defer workers.Done()
				<-start
				runtime.Gosched()
				pool.Close()
			}()
		}
		close(start)
		workers.Wait()
		pool.Close()
		if conn, err := pool.Get(context.Background()); conn != nil || !errors.Is(err, errPoolClosed) {
			t.Fatalf("Get after Close = %v, %v", conn, err)
		}
		for _, conn := range created {
			if !conn.closed.Load() {
				t.Fatal("connection was leaked during concurrent pool shutdown")
			}
		}
	}
}

func TestConnPoolClosesDialCompletedAfterShutdown(t *testing.T) {
	pool := newConnPool("unused", "unused", 1)
	entered, release := make(chan struct{}), make(chan struct{})
	conn := newPoolTrackedConn()
	pool.dialContext = func(context.Context, string, string) (net.Conn, error) {
		close(entered)
		<-release
		return conn, nil
	}
	type result struct {
		conn net.Conn
		err  error
	}
	resultCh := make(chan result, 1)
	go func() {
		conn, err := pool.Get(context.Background())
		resultCh <- result{conn, err}
	}()
	<-entered
	closed := make(chan struct{})
	go func() { pool.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("Close waited for network dial while holding the pool lock")
	}
	close(release)
	got := <-resultCh
	if got.conn != nil || !errors.Is(got.err, errPoolClosed) || !conn.closed.Load() {
		t.Fatalf("late dial = %+v; connection closed=%v", got, conn.closed.Load())
	}
}
