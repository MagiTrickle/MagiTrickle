// Package dnsJournal хранит последние DNS-ответы для просмотра в WebUI.
//
// Записи лежат в кольцевом буфере фиксированного размера. Подписчики не
// получают записи через собственные очереди: им приходит только сигнал, а
// записи они сами забирают из буфера через Read. Поэтому медленный
// подписчик не задерживает DNS и не копит память — он лишь пропускает
// записи, вытесненные из буфера, пока он их не забрал.
package dnsJournal

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"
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

// Entry — один DNS-ответ. Add сохраняет собственную копию полей.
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

// Recording читается на пути DNS без блокировки. После публикации не меняется.
type Recording struct {
	Epoch   string
	Enabled bool
}

// State — согласованный снимок истории. Capacity — верхняя граница для
// проверки протокола. Число сохранённых записей зависит от их размера.
type State struct {
	Recording
	Capacity, Count, MemoryUsed    int
	RetainedFrom, Through, Dropped uint64
}

type Journal struct {
	recording         atomic.Pointer[Recording]
	mu                sync.Mutex
	data              []byte
	head, used, count int
	through, dropped  uint64
	maxSubscribers    int
	subs              map[chan struct{}]struct{}
}

const (
	MemoryLimit = 1 << 20
	// Как и в mt-c, учитываем зарезервированную память журнала вместе
	// с управляющей структурой. Соединения SSE живут отдельно.
	controlBytes = int(unsafe.Sizeof(Journal{})+unsafe.Sizeof(Recording{})) + epochBytes*2
	epochBytes   = 8
	bufferBytes  = MemoryLimit - controlBytes
)

// New оставляет запись выключенной и ничего не выделяет под историю.
func New(maxSubscribers int) *Journal {
	j := &Journal{maxSubscribers: maxSubscribers, subs: make(map[chan struct{}]struct{})}
	j.resetLocked(false)
	return j
}

func (j *Journal) State() Recording {
	if j == nil {
		return Recording{}
	}
	return *j.recording.Load()
}

func (j *Journal) Stats() State {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.statsLocked()
}

func (j *Journal) statsLocked() State {
	return State{
		Recording: j.State(), Capacity: bufferBytes / minFrameBytes,
		Count: j.count, MemoryUsed: controlBytes + len(j.data),
		RetainedFrom: j.through - uint64(j.count) + 1, Through: j.through, Dropped: j.dropped,
	}
}

func (j *Journal) resetLocked(enabled bool) State {
	var epoch [epochBytes]byte
	_, _ = rand.Read(epoch[:])
	j.head, j.used, j.count, j.dropped = 0, 0, 0, 0
	j.recording.Store(&Recording{Epoch: hex.EncodeToString(epoch[:]), Enabled: enabled})
	j.notifyLocked()
	return j.statsLocked()
}

// SetRecording меняет состояние для всех клиентов. Повторная команда
// сохраняет историю, остановка освобождает весь буфер.
func (j *Journal) SetRecording(enabled bool) State {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.State().Enabled == enabled {
		return j.statsLocked()
	}
	if enabled {
		j.data = make([]byte, bufferBytes)
	} else {
		j.data = nil
	}
	return j.resetLocked(enabled)
}

func (j *Journal) Clear() State {
	j.mu.Lock()
	defer j.mu.Unlock()
	clear(j.data)
	return j.resetLocked(j.State().Enabled)
}

// Add принимает только ответы, начатые в текущем поколении. Сначала
// измеряем запись, чтобы слишком большой ответ не вытеснил всю историю.
func (j *Journal) Add(epoch string, entry Entry) {
	if j == nil {
		return
	}
	size := encode(nil, 0, &entry)
	j.mu.Lock()
	defer j.mu.Unlock()
	if state := j.State(); !state.Enabled || state.Epoch != epoch {
		return
	}
	if size > len(j.data) {
		j.dropped++
		j.notifyLocked()
		return
	}
	for j.used+size > len(j.data) {
		old := j.frameSize(j.head)
		j.head = (j.head + old) % bufferBytes
		j.used -= old
		j.count--
	}
	encode(j.data, (j.head+j.used)%bufferBytes, &entry)
	j.used += size
	j.count++
	j.through++
	j.notifyLocked()
}

// Cursor принадлежит одному читателю. По Last-Event-ID ищем начальную
// позицию один раз, дальше читаем прямо со следующего байта кольца.
type Cursor struct {
	Epoch  string
	ID     uint64
	offset int
	ready  bool
}

// Read возвращает очередную порцию и сдвигает курсор. После очистки или
// вытеснения непрочитанных записей начинаем заново с самой старой.
// Копируем только порцию, чтобы медленный клиент не удерживал весь журнал
// и не блокировал запись на время декодирования и отправки.
func (j *Journal) Read(c *Cursor) (State, bool, []Entry) {
	j.mu.Lock()
	state := j.statsLocked()
	resumed := state.Epoch == c.Epoch && c.ID <= state.Through && c.ID+1 >= state.RetainedFrom
	if !resumed {
		*c = Cursor{Epoch: state.Epoch, ID: state.RetainedFrom - 1}
	}
	if !c.ready {
		c.offset = j.head
		if c.ID == state.Through {
			c.offset = (j.head + j.used) % bufferBytes
		} else {
			for id := state.RetainedFrom; id <= c.ID; id++ {
				c.offset = (c.offset + j.frameSize(c.offset)) % bufferBytes
			}
		}
		c.ready = true
	}

	const maxEntries, maxBytes = 32, 32 << 10
	start, firstID := c.offset, c.ID+1
	n, total := 0, 0
	for c.ID < state.Through && n < maxEntries {
		size := j.frameSize(c.offset)
		if total != 0 && total+size > maxBytes {
			break
		}
		total += size
		c.offset = (c.offset + size) % bufferBytes
		c.ID++
		n++
	}
	if n == 0 {
		j.mu.Unlock()
		return state, resumed, nil
	}
	buf := make([]byte, total)
	j.copyOut(buf, start)
	j.mu.Unlock()

	entries := make([]Entry, n)
	for i := range entries {
		size := int(binary.LittleEndian.Uint32(buf))
		entries[i] = decode(buf[headerBytes:size])
		entries[i].ID = firstID + uint64(i)
		buf = buf[size:]
	}
	return state, resumed, entries
}

func (j *Journal) copyOut(dst []byte, off int) {
	n := copy(dst, j.data[off:])
	copy(dst[n:], j.data)
}

func (j *Journal) frameSize(offset int) int {
	var b [headerBytes]byte
	j.copyOut(b[:], offset)
	return int(binary.LittleEndian.Uint32(b[:]))
}

func (j *Journal) notifyLocked() {
	for notify := range j.subs {
		select {
		case notify <- struct{}{}:
		default:
		}
	}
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
