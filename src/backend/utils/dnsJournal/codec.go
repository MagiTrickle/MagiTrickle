package dnsJournal

import (
	"encoding/binary"
	"net/netip"
	"time"
)

// Внутренний формат кольца: размер записи (включая заголовок), время,
// флаги, пять строк и четыре списка. ID подряд, поэтому храним только
// последний ID журнала. Все поля копируются, ссылок на DNS-пакет,
// конфигурацию и срезы вызывающего кода в кольце не остаётся.
const (
	headerBytes   = 4
	timeBytes     = 12
	minFrameBytes = headerBytes + timeBytes + 1 + 5 + 4
)

// Одна и та же последовательность полей задаёт размер и запись в кольцо.
// При data == nil считаем байты без выделения промежуточного буфера.
type encoder struct {
	data        []byte
	start, size int
}

func (w *encoder) bytes(b []byte) {
	if w.size > bufferBytes {
		return
	}
	if w.data != nil {
		writeAt(w.data, (w.start+w.size)%bufferBytes, b)
	}
	w.size += len(b)
}

func writeAt(data []byte, pos int, b []byte) {
	n := copy(data[pos:], b)
	copy(data, b[n:])
}

func (w *encoder) number(n uint64) {
	var b [binary.MaxVarintLen64]byte
	size := binary.PutUvarint(b[:], n)
	w.bytes(b[:size])
}

func (w *encoder) text(s string) {
	w.number(uint64(len(s)))
	w.bytes([]byte(s))
}

func (w *encoder) flag(enabled bool) {
	if enabled {
		w.number(1)
	} else {
		w.number(0)
	}
}

func encode(data []byte, start int, e *Entry) int {
	w := encoder{data: data, start: start, size: headerBytes}
	var stamp [timeBytes]byte
	binary.LittleEndian.PutUint64(stamp[:], uint64(e.Time.Unix()))
	binary.LittleEndian.PutUint32(stamp[8:], uint32(e.Time.Nanosecond()))
	w.bytes(stamp[:])
	w.flag(e.DroppedAAAA)
	w.text(e.Client)
	w.text(e.Network)
	w.text(e.Name)
	w.text(e.Type)
	w.text(e.Rcode)
	w.number(uint64(len(e.Answers)))
	for _, a := range e.Answers {
		w.text(a.Name)
		w.text(a.Type)
		w.text(a.Value)
		w.number(uint64(a.TTL))
	}
	w.number(uint64(len(e.Names)))
	for _, name := range e.Names {
		w.text(name)
	}
	w.number(uint64(len(e.Addrs)))
	for _, addr := range e.Addrs {
		b := addr.AsSlice()
		w.number(uint64(len(b)))
		w.bytes(b)
		w.text(addr.Zone())
	}
	w.number(uint64(len(e.Matches)))
	for _, m := range e.Matches {
		w.flag(m.Subscription)
		w.text(m.ID)
		w.text(m.Name)
		w.text(m.RuleID)
		w.text(m.RuleType)
		w.text(m.Rule)
		w.text(m.Domain)
	}
	if data != nil {
		var h [headerBytes]byte
		binary.LittleEndian.PutUint32(h[:], uint32(w.size))
		writeAt(data, start, h[:])
	}
	return w.size
}

// Декодер получает только целые записи, записанные encode в этом процессе.
type decoder []byte

func (r *decoder) number() uint64 {
	n, size := binary.Uvarint(*r)
	*r = (*r)[size:]
	return n
}

func (r *decoder) bytes() []byte {
	n := r.number()
	b := (*r)[:n]
	*r = (*r)[n:]
	return b
}

func (r *decoder) text() string {
	return string(r.bytes())
}

func decode(b []byte) Entry {
	sec := int64(binary.LittleEndian.Uint64(b))
	ns := int64(binary.LittleEndian.Uint32(b[8:]))
	r := decoder(b[timeBytes:])
	e := Entry{Time: time.Unix(sec, ns), DroppedAAAA: r.number() != 0,
		Client: r.text(), Network: r.text(), Name: r.text(), Type: r.text(), Rcode: r.text()}
	if n := r.number(); n != 0 {
		e.Answers = make([]Answer, n)
		for i := range e.Answers {
			e.Answers[i] = Answer{Name: r.text(), Type: r.text(), Value: r.text(), TTL: uint32(r.number())}
		}
	}
	if n := r.number(); n != 0 {
		e.Names = make([]string, n)
		for i := range e.Names {
			e.Names[i] = r.text()
		}
	}
	if n := r.number(); n != 0 {
		e.Addrs = make([]netip.Addr, n)
		for i := range e.Addrs {
			addr, _ := netip.AddrFromSlice(r.bytes())
			e.Addrs[i] = addr.WithZone(r.text())
		}
	}
	if n := r.number(); n != 0 {
		e.Matches = make([]Match, n)
		for i := range e.Matches {
			e.Matches[i] = Match{Subscription: r.number() != 0, ID: r.text(), Name: r.text(),
				RuleID: r.text(), RuleType: r.text(), Rule: r.text(), Domain: r.text()}
		}
	}
	return e
}
