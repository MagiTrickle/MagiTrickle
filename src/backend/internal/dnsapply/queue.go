package dnsapply

import (
	"context"
	"time"
)

const (
	defaultQueueSize  = 2048
	defaultFlushDelay = 100 * time.Millisecond
	defaultBatchSize  = 256
)

type Task struct {
	Key   string
	TTL   uint32
	Apply func(uint32) error
}

type Queue struct {
	queue       chan Task
	flushDelay  time.Duration
	flushMaxNum int
	done        chan struct{}
	onDepth     func(int)
	onApplyErr  func()
}

func New(queueSize uint, flushDelay time.Duration, onDepth func(int), onApplyErr func()) *Queue {
	if queueSize == 0 {
		queueSize = defaultQueueSize
	}
	if flushDelay <= 0 {
		flushDelay = defaultFlushDelay
	}

	return &Queue{
		queue:       make(chan Task, queueSize),
		flushDelay:  flushDelay,
		flushMaxNum: defaultBatchSize,
		done:        make(chan struct{}),
		onDepth:     onDepth,
		onApplyErr:  onApplyErr,
	}
}

func (q *Queue) Enqueue(task Task) bool {
	if task.TTL == 0 || task.Key == "" || task.Apply == nil {
		return false
	}

	select {
	case q.queue <- task:
		if q.onDepth != nil {
			q.onDepth(len(q.queue))
		}
		return true
	case <-q.done:
		return false
	}
}

func (q *Queue) Start(ctx context.Context) {
	go func() {
		defer close(q.done)

		ticker := time.NewTicker(q.flushDelay)
		defer ticker.Stop()

		pending := make(map[string]Task)

		flush := func(limit int) {
			count := 0
			for key, task := range pending {
				if err := task.Apply(task.TTL); err != nil && q.onApplyErr != nil {
					q.onApplyErr()
				}
				delete(pending, key)
				count++
				if count >= limit {
					break
				}
			}
		}

		for {
			select {
			case task := <-q.queue:
				if q.onDepth != nil {
					q.onDepth(len(q.queue))
				}
				existing, ok := pending[task.Key]
				if !ok || task.TTL > existing.TTL {
					pending[task.Key] = task
				}
				if len(pending) >= q.flushMaxNum {
					flush(q.flushMaxNum)
				}
			case <-ticker.C:
				if len(pending) == 0 {
					continue
				}
				flush(q.flushMaxNum)
			case <-ctx.Done():
				if q.onDepth != nil {
					q.onDepth(0)
				}
				for len(pending) > 0 {
					flush(q.flushMaxNum)
				}
				return
			}
		}
	}()
}
