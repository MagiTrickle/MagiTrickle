package dnsJournal

import (
	"errors"
	"sync"
	"testing"
)

func ids(entries []Entry) []uint64 {
	out := make([]uint64, len(entries))
	for i, e := range entries {
		out[i] = e.ID
	}
	return out
}

func equal(a, b []uint64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestJournalKeepsLastEntries(t *testing.T) {
	j := New(3, 0)
	for range 5 {
		j.Add(Entry{})
	}
	if got := ids(j.Since(0)); !equal(got, []uint64{3, 4, 5}) {
		t.Fatalf("Since(0) = %v, want [3 4 5]", got)
	}
	if got := ids(j.Since(4)); !equal(got, []uint64{5}) {
		t.Fatalf("Since(4) = %v, want [5]", got)
	}
	if got := j.Since(5); len(got) != 0 {
		t.Fatalf("Since(5) = %v, want nothing", ids(got))
	}
}

func TestJournalResizeKeepsNewest(t *testing.T) {
	j := New(4, 0)
	for range 6 {
		j.Add(Entry{})
	}
	j.Resize(2)
	if got := ids(j.Since(0)); !equal(got, []uint64{5, 6}) {
		t.Fatalf("after shrink = %v, want [5 6]", got)
	}
	j.Resize(5)
	j.Add(Entry{})
	if got := ids(j.Since(0)); !equal(got, []uint64{5, 6, 7}) {
		t.Fatalf("after grow = %v, want [5 6 7]", got)
	}
}

func TestJournalDisabled(t *testing.T) {
	j := New(0, 0)
	j.Add(Entry{})
	if j.Enabled() || len(j.Since(0)) != 0 {
		t.Fatal("a journal of size 0 must keep nothing")
	}

	var nilJournal *Journal
	nilJournal.Add(Entry{})
	nilJournal.Resize(10)
	if nilJournal.Enabled() || nilJournal.Since(0) != nil {
		t.Fatal("nil journal must be a no-op")
	}
	if _, _, err := nilJournal.Subscribe(); err == nil {
		t.Fatal("nil journal must refuse subscribers")
	}
}

func TestJournalKnown(t *testing.T) {
	j := New(2, 0)
	j.Add(Entry{})
	if !j.Known(j.Epoch(), 1) || !j.Known(j.Epoch(), 0) {
		t.Fatal("issued IDs must be known")
	}
	if j.Known(j.Epoch(), 2) {
		t.Fatal("an ID from the future means the server restarted")
	}
	if j.Known("other", 1) {
		t.Fatal("an ID from another epoch must not be known")
	}
}

func TestJournalSubscribers(t *testing.T) {
	j := New(10, 2)
	first, cancelFirst, err := j.Subscribe()
	if err != nil {
		t.Fatal(err)
	}
	_, cancelSecond, err := j.Subscribe()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := j.Subscribe(); !errors.Is(err, ErrTooManySubscribers) {
		t.Fatalf("third subscriber: err = %v, want ErrTooManySubscribers", err)
	}

	// Подписчик, который не читает сигналы, не блокирует Add.
	for range 100 {
		j.Add(Entry{})
	}
	select {
	case <-first:
	default:
		t.Fatal("subscriber was not notified")
	}

	cancelSecond()
	if _, cancel, err := j.Subscribe(); err != nil {
		t.Fatalf("slot was not released: %v", err)
	} else {
		cancel()
	}
	cancelFirst()
}

func TestJournalConcurrentUse(t *testing.T) {
	j := New(50, 0)
	notify, cancel, err := j.Subscribe()
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 200 {
				j.Add(Entry{})
			}
		}()
	}
	done := make(chan struct{})
	go func() {
		var last uint64
		for {
			select {
			case <-done:
				return
			case <-notify:
				for _, e := range j.Since(last) {
					if e.ID <= last {
						t.Errorf("entry %d after %d", e.ID, last)
					}
					last = e.ID
				}
			}
		}
	}()
	wg.Wait()
	close(done)
	if got := ids(j.Since(0)); len(got) != 50 || got[49] != 1600 {
		t.Fatalf("journal holds %d entries ending with %v", len(got), got[len(got)-1:])
	}
}
