// Package dnsJournal хранит последние DNS-ответы для просмотра в WebUI.
//
// Записи лежат в кольцевом буфере фиксированного размера. Подписчики не
// получают записи через собственные очереди: им приходит только сигнал, а
// записи они сами забирают из буфера через Since. Поэтому медленный
// подписчик не задерживает DNS и не копит память — он лишь пропускает
// записи, вытесненные из буфера, пока он их не забрал.
package dnsJournal

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"
)

// ErrTooManySubscribers — достигнут предел одновременных подписчиков.
var ErrTooManySubscribers = errors.New("too many dns journal subscribers")

// defaultIdleGrace — сколько журнал продолжает писать после ухода последнего
// подписчика, чтобы переключение вкладки не теряло запросы.
const defaultIdleGrace = 60 * time.Second

// Answer — запись из ответа, который получил клиент.
type Answer struct {
	Name  string
	Type  string
	Value string
	TTL   uint32
}

// Match — набор правил, под который подпал ответ.
type Match struct {
	Subscription bool
	ID           string
	Name         string
	RuleID       string
	RuleType     string
	Rule         string
	// Domain — имя или IP-адрес из ответа, подпавшие под правило.
	Domain string
}

// Entry — один DNS-ответ. После Add не изменяется.
type Entry struct {
	ID          uint64
	Time        time.Time
	Client      string
	Network     string
	Name        string
	Type        string
	Rcode       string
	Answers     []Answer
	DroppedAAAA bool
	// Names — имена, по которым ответ сопоставляется с правилами: вопрос и вся цепочка ответа.
	Names []string
	// Addrs — реальные IP-адреса ответа для сопоставления с правилами подсетей.
	Addrs []netip.Addr
	// Matches — совпавшие наборы в порядке применения: действует последний.
	Matches []Match
}

type Journal struct {
	epoch          string
	maxSubscribers int
	idleGrace      time.Duration
	size           atomic.Int32
	recording      atomic.Bool

	mu        sync.Mutex
	entries   []Entry // кольцо: start — самая старая запись
	start     int
	count     int
	nextID    uint64
	subs      map[chan struct{}]struct{}
	idleTimer *time.Timer
	idleGen   uint64
}

// New создаёт журнал на size записей; size 0 — журнал выключен.
func New(size, maxSubscribers int) *Journal {
	var epoch [4]byte
	_, _ = rand.Read(epoch[:])
	j := &Journal{
		epoch:          hex.EncodeToString(epoch[:]),
		maxSubscribers: maxSubscribers,
		idleGrace:      defaultIdleGrace,
		entries:        make([]Entry, size),
		nextID:         1,
		subs:           make(map[chan struct{}]struct{}),
	}
	j.size.Store(int32(size))
	return j
}

// Epoch отличает этот журнал от журнала прежнего запуска: ID записей
// начинаются заново, и сравнивать их между запусками нельзя.
func (j *Journal) Epoch() string {
	if j == nil {
		return ""
	}
	return j.epoch
}

// Size — сколько записей хранит журнал.
func (j *Journal) Size() int {
	if j == nil {
		return 0
	}
	return int(j.size.Load())
}

// Enabled сообщает, включён ли журнал в настройках.
func (j *Journal) Enabled() bool {
	return j.Size() > 0
}

// Recording сообщает, стоит ли собирать записи: журнал включён и активен
// (есть подписчик или идёт grace-окно после его отключения).
func (j *Journal) Recording() bool {
	return j != nil && j.size.Load() > 0 && j.recording.Load()
}

// Resize меняет размер журнала, сохраняя самые новые записи.
func (j *Journal) Resize(size int) {
	if j == nil {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if size == len(j.entries) {
		return
	}
	kept := j.sinceLocked(0)
	if len(kept) > size {
		kept = kept[len(kept)-size:]
	}
	j.entries = make([]Entry, size)
	copy(j.entries, kept)
	j.start, j.count = 0, len(kept)
	j.size.Store(int32(size))
}

// Add присваивает записи ID, кладёт её в журнал и будит подписчиков.
func (j *Journal) Add(entry Entry) {
	if j == nil {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if len(j.entries) == 0 {
		return
	}
	j.addLocked(entry)
}

// AddIfRecording кладёт запись в журнал, только если он сейчас записывает.
func (j *Journal) AddIfRecording(entry Entry) {
	if j == nil {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if len(j.entries) == 0 || !j.recording.Load() {
		return
	}
	j.addLocked(entry)
}

func (j *Journal) addLocked(entry Entry) {
	entry.ID = j.nextID
	j.nextID++
	if j.count < len(j.entries) {
		j.entries[(j.start+j.count)%len(j.entries)] = entry
		j.count++
	} else {
		j.entries[j.start] = entry
		j.start = (j.start + 1) % len(j.entries)
	}

	for notify := range j.subs {
		select {
		case notify <- struct{}{}:
		default:
		}
	}
}

// Since возвращает записи с ID больше id, от старых к новым.
func (j *Journal) Since(id uint64) []Entry {
	if j == nil {
		return nil
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.sinceLocked(id)
}

func (j *Journal) sinceLocked(id uint64) []Entry {
	var result []Entry
	for i := 0; i < j.count; i++ {
		entry := j.entries[(j.start+i)%len(j.entries)]
		if entry.ID > id {
			if result == nil {
				result = make([]Entry, 0, j.count-i)
			}
			result = append(result, entry)
		}
	}
	return result
}

// Known сообщает, что id выдан этим журналом: продолжать с него можно,
// не теряя порядка (хотя записи до самой старой уже могли вытесниться).
func (j *Journal) Known(epoch string, id uint64) bool {
	if j == nil {
		return false
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	return epoch == j.epoch && id < j.nextID
}

// Subscribe возвращает канал, в который приходит сигнал после каждого Add
// (несколько Add подряд сливаются в один сигнал), и функцию отписки.
func (j *Journal) Subscribe() (<-chan struct{}, func(), error) {
	if j == nil {
		return nil, nil, errors.New("dns journal is not available")
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.maxSubscribers > 0 && len(j.subs) >= j.maxSubscribers {
		return nil, nil, ErrTooManySubscribers
	}
	notify := make(chan struct{}, 1)
	j.subs[notify] = struct{}{}
	j.idleGen++
	if j.idleTimer != nil {
		j.idleTimer.Stop()
		j.idleTimer = nil
	}
	j.recording.Store(true)
	var once sync.Once
	return notify, func() {
		once.Do(func() {
			j.mu.Lock()
			defer j.mu.Unlock()
			delete(j.subs, notify)
			if len(j.subs) == 0 {
				if j.idleGrace <= 0 {
					j.stopRecordingLocked()
					return
				}
				j.idleGen++
				gen := j.idleGen
				j.idleTimer = time.AfterFunc(j.idleGrace, func() {
					j.onIdleTimeout(gen)
				})
			}
		})
	}, nil
}

func (j *Journal) onIdleTimeout(gen uint64) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if gen != j.idleGen || len(j.subs) > 0 {
		return
	}
	j.idleTimer = nil
	j.stopRecordingLocked()
}

func (j *Journal) stopRecordingLocked() {
	clear(j.entries)
	j.start, j.count = 0, 0
	j.recording.Store(false)
}
