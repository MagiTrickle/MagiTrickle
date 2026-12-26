package dnsJournal

import (
	"errors"
	"math"
	"net/netip"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestJournalBudget(t *testing.T) {
	j := New(0)
	off := j.Stats()
	if off.Enabled || off.MemoryUsed >= MemoryLimit || j.data != nil {
		t.Fatalf("unexpected allocation while off: %+v", off)
	}
	on := j.SetRecording(true)
	if on.MemoryUsed != 1<<20 || on.Capacity <= 1000 || encode(nil, 0, &Entry{}) != minFrameBytes {
		t.Fatalf("unexpected budget: %+v", on)
	}
	for range on.Capacity + 5 {
		j.Add(on.Epoch, Entry{})
	}
	full := j.Stats()
	if full.Count != on.Capacity || full.RetainedFrom != 6 || full.Dropped != 0 || full.MemoryUsed != on.MemoryUsed {
		t.Fatalf("minimal records: %+v", full)
	}

	large := Entry{Name: strings.Repeat("a", 5000)}
	for range 500 {
		j.Add(on.Epoch, large)
	}
	state := j.Stats()
	want := bufferBytes / encode(nil, 0, &large)
	if state.Count != want || state.Dropped != 0 || state.MemoryUsed != MemoryLimit || state.RetainedFrom != state.Through-uint64(want)+1 {
		t.Fatalf("after repeated wraps: %+v, want %d rows", state, want)
	}
	cursor := Cursor{Epoch: on.Epoch, ID: full.Through}
	first := true
	var count int
	for cursor.ID < state.Through {
		snapshot, resumed, rows := j.Read(&cursor)
		if snapshot != state || resumed == first || len(rows) == 0 || len(rows) > 32 {
			t.Fatalf("bad batch: %+v, resumed=%v, len=%d", snapshot, resumed, len(rows))
		}
		first = false
		for _, e := range rows {
			if e.ID != state.RetainedFrom+uint64(count) || e.Name != large.Name {
				t.Fatalf("bad record after wrap: %d", e.ID)
			}
			count++
		}
	}
	if count != want {
		t.Fatalf("replayed %d rows, want %d", count, want)
	}
	_, resumed, rows := j.Read(&Cursor{Epoch: on.Epoch, ID: state.Through - 1})
	if !resumed || len(rows) != 1 || rows[0].ID != state.Through {
		t.Fatal("resume near tail failed")
	}
}

func TestJournalOversizedAnswer(t *testing.T) {
	j := New(0)
	on := j.SetRecording(true)
	j.Add(on.Epoch, Entry{Name: "kept.example"})
	notify, cancel, err := j.Subscribe()
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	j.Add(on.Epoch, Entry{Answers: []Answer{{Value: strings.Repeat("a", MemoryLimit)}}})
	select {
	case <-notify:
	default:
		t.Fatal("missing notification on dropped record")
	}
	state, _, rows := j.Read(&Cursor{})
	if state.Dropped != 1 || state.Count != 1 || state.Through != 1 || len(rows) != 1 || rows[0].Name != "kept.example" {
		t.Fatalf("oversized entry changed history: %+v", state)
	}
	if cleared := j.Clear(); cleared.Dropped != 0 || cleared.Count != 0 || cleared.MemoryUsed != MemoryLimit {
		t.Fatalf("clear: %+v", cleared)
	}
}

// Начало следующей записи оказывается за 1–4 байта до конца кольца.
// Проверяем и разрыв заголовка, и запись ровно на размер кольца.
func TestJournalSplitHeader(t *testing.T) {
	for tail := 0; tail <= headerBytes; tail++ {
		j := New(0)
		epoch := j.SetRecording(true).Epoch
		name := strings.Repeat("z", bufferBytes-minFrameBytes-2-tail)
		j.Add(epoch, Entry{Name: name})
		c := Cursor{}
		_, _, rows := j.Read(&c)
		if len(rows) != 1 || rows[0].Name != name || j.used != bufferBytes-tail {
			t.Fatalf("full record, tail=%d", tail)
		}
		j.Add(epoch, Entry{Name: "next"})
		state, resumed, rows := j.Read(&c)
		if !resumed || state.Count != 1 || len(rows) != 1 || rows[0].Name != "next" {
			t.Fatalf("split header, tail=%d: %+v", tail, state)
		}
		j.Add(epoch, Entry{Name: name})
		if j.Stats().Count != 1 {
			t.Fatalf("failed to evict split record, tail=%d", tail)
		}
	}
}

func TestJournalOwnsEntries(t *testing.T) {
	j := New(0)
	epoch := j.SetRecording(true).Epoch
	entry := func() Entry {
		return Entry{
			Time: time.Unix(1700000000, 123456789), Client: "::1", Network: "tcp", Name: "a.test", Type: "AAAA", Rcode: "NOERROR", DroppedAAAA: true,
			Answers: []Answer{{"a.test", "CNAME", "b.test", math.MaxUint32}, {"b.test", "AAAA", "::1", 60}},
			Names:   []string{"a.test", "b.test"},
			Addrs:   []netip.Addr{netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("fe80::1%eth1")},
			Matches: []Match{{true, "a", "Имя", "123", "namespace", "*.test", "b.test"}},
		}
	}
	mutate := func(e Entry) {
		e.Answers[1].TTL = 0
		e.Names[0] = "other"
		e.Addrs[1] = netip.Addr{}
		e.Matches[0].Name = "other"
	}
	e := entry()
	j.Add(epoch, e)
	mutate(e)
	want := entry()
	want.ID = 1
	for range 2 {
		_, _, rows := j.Read(&Cursor{})
		if len(rows) != 1 || !reflect.DeepEqual(rows[0], want) {
			t.Fatalf("bad round trip: %+v", rows)
		}
		mutate(rows[0])
	}
	if n := testing.AllocsPerRun(100, func() { j.Add(epoch, want) }); n != 0 {
		t.Fatalf("journal append: %g allocations", n)
	}
}

func TestJournalDisabled(t *testing.T) {
	var nilJournal *Journal
	nilJournal.Add("", Entry{})
	if nilJournal.State().Enabled {
		t.Fatal("nil journal must be a no-op")
	}
	if _, _, err := nilJournal.Subscribe(); err == nil {
		t.Fatal("nil journal must refuse subscribers")
	}
}

func TestJournalResume(t *testing.T) {
	j := New(0)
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
		_, resumed, entries := j.Read(&Cursor{Epoch: tc.epoch, ID: tc.id})
		if resumed != tc.resumed || len(entries) != tc.count {
			t.Errorf("Resume(%q, %d) = %v, %d entries", tc.epoch, tc.id, resumed, len(entries))
		}
	}
}

func TestJournalSubscribers(t *testing.T) {
	j := New(2)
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
	j := New(0)
	off := j.Stats()
	notify, cancel, err := j.Subscribe()
	if err != nil {
		t.Fatal(err)
	}
	j.Add(off.Epoch, Entry{Name: "skipped.example"})
	if off.Enabled || j.Stats() != off || j.data != nil {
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
	if j.SetRecording(true).Epoch != on.Epoch || j.Stats().Count != 1 {
		t.Fatal("closing the last viewer and repeated start must preserve recording")
	}
	clear := j.Clear()
	if !clear.Enabled || clear.Epoch == on.Epoch || j.Stats().Count != 0 {
		t.Fatalf("clear: %+v", clear)
	}
	j.Add(on.Epoch, Entry{Name: "interrupted.example"})
	j.Add(clear.Epoch, Entry{Name: "b.example"})
	if state, resumed, rows := j.Read(&Cursor{Epoch: on.Epoch, ID: 1}); state.Epoch != clear.Epoch || resumed || len(rows) != 1 || rows[0].ID != 2 || rows[0].Name != "b.example" {
		t.Fatalf("old cursor after clear: %+v %v %+v", state, resumed, rows)
	}
	stopped := j.SetRecording(false)
	if stopped.MemoryUsed != off.MemoryUsed || stopped.Enabled || stopped.Epoch == clear.Epoch || j.data != nil || j.Stats().Count != 0 {
		t.Fatalf("stop: %+v", stopped)
	}
	j.SetRecording(true)
	j.Add(clear.Epoch, Entry{Name: "stale.example"})
	if j.Stats().Count != 0 {
		t.Fatal("a late answer from the previous recording entered the new buffer")
	}
}

func TestJournalConcurrentResets(t *testing.T) {
	j := New(0)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				state := j.State()
				j.Add(state.Epoch, Entry{Name: state.Epoch})
				current, _, entries := j.Read(&Cursor{})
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
	j := New(0)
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
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		var c Cursor
		var last uint64
		for {
			select {
			case <-done:
				return
			case <-notify:
				for {
					state, _, rows := j.Read(&c)
					for _, e := range rows {
						if e.ID != last+1 {
							t.Errorf("entry %d after %d", e.ID, last)
						}
						last = e.ID
					}
					if c.ID == state.Through {
						break
					}
				}
			}
		}
	}()
	wg.Wait()
	close(done)
	<-readerDone
	if s := j.Stats(); s.Count != 1600 || s.Through != 1600 {
		t.Fatalf("journal after concurrent use: %+v", s)
	}
}
