package main

import (
	"bytes"
	"io"
	"os"
	"strconv"
	"sync"

	"github.com/rs/zerolog"
)

func newLogWriter(out *os.File) io.Writer {
	if isTerminal(out) {
		return zerolog.ConsoleWriter{Out: out}
	}
	return &plainLogWriter{out: out}
}

func isTerminal(f *os.File) bool {
	if f == nil {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// plainLogWriter formats zerolog's flat JSON lines into ConsoleWriter-compatible
// plain text without json.Unmarshal or map[string]any allocations.
type plainLogWriter struct {
	mu  sync.Mutex
	out io.Writer
}

type logField struct {
	key      []byte
	val      []byte
	isString bool
}

var logBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 0, 256)
		return &b
	},
}

func (w *plainLogWriter) Write(p []byte) (int, error) {
	trimmed := bytes.TrimSpace(p)
	if len(trimmed) < 2 || trimmed[0] != '{' || trimmed[len(trimmed)-1] != '}' {
		w.mu.Lock()
		_, err := w.out.Write(p)
		w.mu.Unlock()
		return len(p), err
	}

	var timeVal, levelVal, msgVal []byte
	var msgIsString bool
	var fieldsBuf [16]logField
	fields := fieldsBuf[:0]

	pos := 1
	end := len(trimmed) - 1
	ok := true
	for pos < end {
		for pos < end && (trimmed[pos] == ' ' || trimmed[pos] == ',') {
			pos++
		}
		if pos >= end {
			break
		}
		key, next, valid := scanJSONString(trimmed, pos, end)
		if !valid || next >= end || trimmed[next] != ':' {
			ok = false
			break
		}
		pos = next + 1
		val, isStr, next, valid := scanJSONValue(trimmed, pos, end)
		if !valid {
			ok = false
			break
		}
		pos = next

		switch string(key) {
		case zerolog.TimestampFieldName:
			timeVal = val
		case zerolog.LevelFieldName:
			levelVal = val
		case zerolog.MessageFieldName:
			msgVal = val
			msgIsString = isStr
		default:
			fields = append(fields, logField{key: key, val: val, isString: isStr})
		}
	}
	if !ok {
		w.mu.Lock()
		_, err := w.out.Write(p)
		w.mu.Unlock()
		return len(p), err
	}

	// Sort fields alphabetically (insertion sort: 0 allocs, typically <10 fields)
	// to match zerolog.ConsoleWriter output order.
	for i := 1; i < len(fields); i++ {
		cur := fields[i]
		j := i - 1
		for j >= 0 && bytes.Compare(fields[j].key, cur.key) > 0 {
			fields[j+1] = fields[j]
			j--
		}
		fields[j+1] = cur
	}

	bufPtr := logBufPool.Get().(*[]byte)
	buf := (*bufPtr)[:0]
	defer func() {
		if cap(buf) <= 8*1024 {
			*bufPtr = buf
			logBufPool.Put(bufPtr)
		}
	}()

	if len(timeVal) > 0 {
		buf = appendLogTime(buf, timeVal)
	}
	if len(levelVal) > 0 {
		if len(buf) > 0 {
			buf = append(buf, ' ')
		}
		buf = append(buf, shortLevel(levelVal)...)
	}
	if len(msgVal) > 0 {
		if len(buf) > 0 {
			buf = append(buf, ' ')
		}
		buf = appendLogText(buf, msgVal, msgIsString, false)
	}
	for _, f := range fields {
		if len(buf) > 0 {
			buf = append(buf, ' ')
		}
		buf = append(buf, f.key...)
		buf = append(buf, '=')
		buf = appendLogText(buf, f.val, f.isString, true)
	}
	buf = append(buf, '\n')

	w.mu.Lock()
	_, err := w.out.Write(buf)
	w.mu.Unlock()
	if err != nil {
		return 0, err
	}
	return len(p), nil
}

func scanJSONString(b []byte, pos, end int) (inner []byte, next int, ok bool) {
	if pos >= end || b[pos] != '"' {
		return nil, pos, false
	}
	start := pos + 1
	for i := start; i < end; i++ {
		if b[i] == '\\' {
			i++
			continue
		}
		if b[i] == '"' {
			return b[start:i], i + 1, true
		}
	}
	return nil, pos, false
}

func scanJSONValue(b []byte, pos, end int) (val []byte, isString bool, next int, ok bool) {
	if pos >= end {
		return nil, false, pos, false
	}
	switch b[pos] {
	case '"':
		inner, next, ok := scanJSONString(b, pos, end)
		return inner, true, next, ok
	case '[', '{':
		depth := 0
		inStr := false
		for i := pos; i < end; i++ {
			if inStr {
				if b[i] == '\\' {
					i++
				} else if b[i] == '"' {
					inStr = false
				}
				continue
			}
			switch b[i] {
			case '"':
				inStr = true
			case '[', '{':
				depth++
			case ']', '}':
				depth--
				if depth == 0 {
					return b[pos : i+1], false, i + 1, true
				}
			}
		}
		return nil, false, pos, false
	default:
		i := pos
		for i < end && b[i] != ',' && b[i] != '}' && b[i] != ' ' {
			i++
		}
		if i == pos {
			return nil, false, pos, false
		}
		return b[pos:i], false, i, true
	}
}

func shortLevel(level []byte) string {
	switch string(level) {
	case zerolog.LevelTraceValue:
		return "TRC"
	case zerolog.LevelDebugValue:
		return "DBG"
	case zerolog.LevelInfoValue:
		return "INF"
	case zerolog.LevelWarnValue:
		return "WRN"
	case zerolog.LevelErrorValue:
		return "ERR"
	case zerolog.LevelFatalValue:
		return "FTL"
	case zerolog.LevelPanicValue:
		return "PNC"
	default:
		return "???"
	}
}

// appendLogTime extracts HH:MM:SS from RFC3339 timestamps (zerolog's default) or writes the raw value.
func appendLogTime(dst, val []byte) []byte {
	if tIdx := bytes.IndexByte(val, 'T'); tIdx >= 0 && tIdx+9 <= len(val) {
		return append(dst, val[tIdx+1:tIdx+9]...)
	}
	return append(dst, val...)
}

func appendLogText(dst, val []byte, isString, quoteIfSpaces bool) []byte {
	if !isString {
		return append(dst, val...)
	}
	hasEscape := bytes.IndexByte(val, '\\') >= 0
	if !hasEscape {
		if quoteIfSpaces && needsQuotes(val) {
			dst = append(dst, '"')
			dst = append(dst, val...)
			return append(dst, '"')
		}
		return append(dst, val...)
	}
	unquoted, err := strconv.Unquote(`"` + string(val) + `"`)
	if err != nil {
		return append(dst, val...)
	}
	if quoteIfSpaces && needsQuotes([]byte(unquoted)) {
		return strconv.AppendQuote(dst, unquoted)
	}
	return append(dst, unquoted...)
}

func needsQuotes(b []byte) bool {
	if len(b) == 0 {
		return true
	}
	for _, c := range b {
		if c <= ' ' || c == '"' || c == '=' {
			return true
		}
	}
	return false
}
