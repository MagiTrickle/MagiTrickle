// Package dnsJournal хранит последние DNS-ответы для просмотра в WebUI.
//
// Записи лежат в кольцевом буфере фиксированного размера. Подписчики не
// получают записи через собственные очереди: им приходит только сигнал, а
// записи они сами забирают из буфера через Resume. Поэтому медленный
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

// State — согласованный снимок состояния для одного поколения журнала.
// Epoch меняется при сбросе или смене ёмкости, в том числе без переподключения.
type State struct {
	Epoch    string
	Capacity int
	Enabled  bool
}

type Journal struct {
	maxSubscribers int
	state          atomic.Pointer[State] // после публикации не изменяется

	mu      sync.Mutex
	entries []Entry // кольцо: start — самая старая запись
	start   int
	count   int
	nextID  uint64
	subs    map[chan struct{}]struct{}
}

// New задаёт ёмкость. До явного включения журнал не выделяет память под записи.
func New(size, maxSubscribers int) *Journal {
	j := &Journal{
		maxSubscribers: maxSubscribers,
		nextID:         1,
		subs:           make(map[chan struct{}]struct{}),
	}
	j.publishLocked(State{Capacity: size})
	return j
}

// State не берёт мьютекс: проверка вызывается для каждого DNS-ответа.
func (j *Journal) State() State {
	if j == nil {
		return State{}
	}
	return *j.state.Load()
}

func (j *Journal) publishLocked(state State) State {
	var epoch [8]byte
	_, _ = rand.Read(epoch[:])
	state.Epoch = hex.EncodeToString(epoch[:])
	j.state.Store(&state)
	j.notifyLocked()
	return state
}

// SetRecording меняет состояние для всех клиентов. Повторная команда
// не сбрасывает буфер. При нулевой ёмкости включить запись нельзя.
func (j *Journal) SetRecording(enabled bool) State {
	j.mu.Lock()
	defer j.mu.Unlock()
	state := j.State()
	if state.Enabled == enabled || state.Capacity == 0 {
		return state
	}
	state.Enabled = enabled
	if enabled {
		j.entries = make([]Entry, state.Capacity)
	} else {
		j.entries = nil
	}
	j.start, j.count = 0, 0
	return j.publishLocked(state)
}

// Clear удаляет историю и аннулирует курсоры, сохраняя режим записи.
func (j *Journal) Clear() State {
	j.mu.Lock()
	defer j.mu.Unlock()
	clear(j.entries)
	j.start, j.count = 0, 0
	return j.publishLocked(j.State())
}

// Resize сохраняет самые новые записи. Изменение настроек само по себе
// не включает сбор, а при нулевой ёмкости останавливает его.
func (j *Journal) Resize(size int) {
	if j == nil {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	state := j.State()
	if state.Capacity == size {
		return
	}
	state.Capacity = size
	if size == 0 {
		state.Enabled = false
		j.entries = nil
		j.start, j.count = 0, 0
	} else if state.Enabled {
		entries := make([]Entry, size)
		keep := min(j.count, size)
		for i := range keep {
			entries[i] = j.entries[(j.start+j.count-keep+i)%len(j.entries)]
		}
		j.entries = entries
		j.start, j.count = 0, keep
	}
	j.publishLocked(state)
}

// Add принимает только записи, начатые в текущем поколении. Запрос, который
// обрабатывался во время остановки или очистки, не попадёт в новую историю.
func (j *Journal) Add(epoch string, entry Entry) {
	if j == nil {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if state := j.State(); !state.Enabled || state.Epoch != epoch {
		return
	}
	entry.ID = j.nextID
	j.nextID++
	if j.count < len(j.entries) {
		j.entries[(j.start+j.count)%len(j.entries)] = entry
		j.count++
	} else {
		j.entries[j.start] = entry
		j.start = (j.start + 1) % len(j.entries)
	}
	j.notifyLocked()
}

func (j *Journal) notifyLocked() {
	for notify := range j.subs {
		select {
		case notify <- struct{}{}:
		default:
		}
	}
}

// Resume проверяет курсор и читает состояние и записи под одним мьютексом.
// После сброса старая позиция недействительна: отдаём новую историю целиком.
func (j *Journal) Resume(epoch string, id uint64) (State, bool, []Entry) {
	j.mu.Lock()
	defer j.mu.Unlock()
	state := j.State()
	resumed := epoch == state.Epoch && id < j.nextID
	if !resumed {
		id = 0
	}
	return state, resumed, j.sinceLocked(id)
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

// Subscribe возвращает канал, в который приходит сигнал после изменения журнала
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
	return notify, func() {
		j.mu.Lock()
		defer j.mu.Unlock()
		delete(j.subs, notify)
	}, nil
}
