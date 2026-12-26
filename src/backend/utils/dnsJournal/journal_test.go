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
	epoch := j.SetRecording(true).Epoch
	for range 5 {
		j.Add(epoch, Entry{})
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
	epoch := j.SetRecording(true).Epoch
	for range 6 {
		j.Add(epoch, Entry{})
	}
	j.Resize(2)
	if got := ids(j.Since(0)); !equal(got, []uint64{5, 6}) {
		t.Fatalf("after shrink = %v, want [5 6]", got)
	}
	j.Resize(5)
	epoch = j.State().Epoch
	j.Add(epoch, Entry{})
	if got := ids(j.Since(0)); !equal(got, []uint64{5, 6, 7}) {
		t.Fatalf("after grow = %v, want [5 6 7]", got)
	}
}

func TestJournalDisabled(t *testing.T) {
	j := New(0, 0)
	state := j.SetRecording(true)
	j.Add(state.Epoch, Entry{})
	if state.Enabled || len(j.Since(0)) != 0 {
		t.Fatal("a journal of size 0 must keep nothing")
	}

	var nilJournal *Journal
	nilJournal.Add("", Entry{})
	nilJournal.Resize(10)
	if nilJournal.State().Enabled || nilJournal.Since(0) != nil {
		t.Fatal("nil journal must be a no-op")
	}
	if _, _, err := nilJournal.Subscribe(); err == nil {
		t.Fatal("nil journal must refuse subscribers")
	}
}

func TestJournalResume(t *testing.T) {
	j := New(2, 0)
	epoch := j.SetRecording(true).Epoch
	j.Add(epoch, Entry{})
	for _, tc := range []struct {
		epoch   string
		id      uint64
		resumed bool
		count   int
	}{
		{epoch, 0, true, 1},
		{epoch, 1, true, 0},
		{epoch, 2, false, 1},
		{"other", 1, false, 1},
	} {
		_, resumed, entries := j.Resume(tc.epoch, tc.id)
		if resumed != tc.resumed || len(entries) != tc.count {
			t.Errorf("Resume(%q, %d) = %v, %d entries", tc.epoch, tc.id, resumed, len(entries))
		}
	}
}

func TestJournalSubscribers(t *testing.T) {
	j := New(10, 2)
	epoch := j.SetRecording(true).Epoch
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
		j.Add(epoch, Entry{})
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

func TestJournalCaptureLifecycle(t *testing.T) {
	j := New(4, 0)
	off := j.State()
	notify, cancel, err := j.Subscribe()
	if err != nil {
		t.Fatal(err)
	}
	j.Add(off.Epoch, Entry{Name: "skipped.example"})
	if off.Enabled || j.State() != off || j.entries != nil {
		t.Fatal("opening the journal must not start recording or allocate the ring")
	}

	on := j.SetRecording(true)
	if !on.Enabled || on.Epoch == off.Epoch {
		t.Fatalf("start: %+v", on)
	}
	select {
	case <-notify:
	default:
		t.Fatal("subscriber missed start")
	}
	cancel()
	cancel()
	j.Add(on.Epoch, Entry{Name: "a.example"})
	if j.SetRecording(true) != on || len(j.Since(0)) != 1 {
		t.Fatal("closing the last viewer and repeated start must preserve recording")
	}
	clear := j.Clear()
	if !clear.Enabled || clear.Epoch == on.Epoch || len(j.Since(0)) != 0 {
		t.Fatalf("clear: %+v", clear)
	}
	j.Add(on.Epoch, Entry{Name: "interrupted.example"})
	j.Add(clear.Epoch, Entry{Name: "b.example"})
	if state, resumed, rows := j.Resume(on.Epoch, 1); state != clear || resumed || len(rows) != 1 || rows[0].Name != "b.example" {
		t.Fatalf("old cursor after clear: %+v %v %+v", state, resumed, rows)
	}
	stopped := j.SetRecording(false)
	if stopped.Enabled || stopped.Epoch == clear.Epoch || j.entries != nil || len(j.Since(0)) != 0 {
		t.Fatalf("stop: %+v", stopped)
	}
	j.SetRecording(true)
	j.Add(clear.Epoch, Entry{Name: "stale.example"})
	if len(j.Since(0)) != 0 {
		t.Fatal("a late answer from the previous recording entered the new buffer")
	}
	j.Resize(0)
	j.Resize(4)
	if j.State().Enabled || j.entries != nil {
		t.Fatal("reconfiguring the capacity must not reactivate recording")
	}
}

func TestJournalConcurrentResets(t *testing.T) {
	j := New(20, 0)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				state := j.State()
				j.Add(state.Epoch, Entry{Name: state.Epoch})
				current, _, entries := j.Resume("", 0)
				if len(entries) > current.Capacity || (!current.Enabled && len(entries) > 0) {
					t.Errorf("invalid snapshot %+v with %d entries", current, len(entries))
				}
				for _, e := range entries {
					if e.Name != current.Epoch {
						t.Errorf("entry from %q in epoch %q", e.Name, current.Epoch)
					}
				}
			}
		}()
	}
	for range 100 {
		j.SetRecording(true)
		j.Clear()
		j.SetRecording(false)
	}
	wg.Wait()
}

func TestJournalConcurrentUse(t *testing.T) {
	j := New(50, 0)
	epoch := j.SetRecording(true).Epoch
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
				j.Add(epoch, Entry{})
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
