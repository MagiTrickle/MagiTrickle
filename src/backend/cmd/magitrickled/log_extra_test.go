package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLogWriterAndPIDErrorEdgeCases(t *testing.T) {
	// isTerminal(nil) == false; regular file uses plainLogWriter.
	if isTerminal(nil) {
		t.Error("isTerminal(nil) = true")
	}
	f, err := os.CreateTemp(t.TempDir(), "log")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, ok := newLogWriter(f).(*plainLogWriter); !ok {
		t.Fatal("regular file did not get *plainLogWriter")
	}

	var out bytes.Buffer
	w := &plainLogWriter{out: &out}

	// Non-JSON & malformed JSON fall back to raw write.
	for _, raw := range []string{
		"plain text\n",
		"{malformed\n",
		`{"key":}`,
		`{"key":"unterminated}`,
		`{"arr":[1,2}`,
		`{"noColon" "v"}`,
	} {
		out.Reset()
		n, err := w.Write([]byte(raw))
		if err != nil || n != len(raw) || out.String() != raw {
			t.Errorf("fallback %q = (%d, %v, %q)", raw, n, err, out.String())
		}
	}

	// All log levels + arrays + nested objects + escaped quotes + non-RFC3339 time + empty/special fields.
	levels := map[string]string{
		"trace": "TRC", "debug": "DBG", "info": "INF", "warn": "WRN",
		"error": "ERR", "fatal": "FTL", "panic": "PNC", "custom": "???",
	}
	for lvl, want := range levels {
		out.Reset()
		line := `{"time":"12345","level":"` + lvl + `","message":"hi \"there\"\n","arr":["a\"b",1],"obj":{"k":"v"},"empty":"","eq":"a=b"}` + "\n"
		if _, err := w.Write([]byte(line)); err != nil {
			t.Fatalf("Write(%s): %v", lvl, err)
		}
		got := out.String()
		if !strings.Contains(got, want) || !strings.Contains(got, `arr=["a\"b",1]`) || !strings.Contains(got, `obj={"k":"v"}`) || !strings.Contains(got, `empty=""`) || !strings.Contains(got, `eq="a=b"`) {
			t.Errorf("level %s output = %q", lvl, got)
		}
	}

	// alreadyRunningError formatting with and without PID.
	if got := (&alreadyRunningError{}).Error(); got != "another process is already running" {
		t.Errorf("empty pid err = %q", got)
	}
	if got := (&alreadyRunningError{pid: "42"}).Error(); got != "process 42 is already running" {
		t.Errorf("pid 42 err = %q", got)
	}

	// acquirePIDFile error on missing parent directory.
	if _, err := acquirePIDFile(filepath.Join(t.TempDir(), "no-dir", "mt.pid")); err == nil {
		t.Error("acquirePIDFile in missing dir succeeded")
	}

	// Trailing space before '}', bad escape sequence, escaped string with space, empty unquoted value,
	// scanJSONString non-quote, and underlying writer error.
	out.Reset()
	if _, err := w.Write([]byte(`{"level":"info","bad":"\x","sp":"a\nb" }` + "\n")); err != nil {
		t.Fatalf("Write escaped/trailing: %v", err)
	}
	if !strings.Contains(out.String(), `sp="a\nb"`) {
		t.Errorf("escaped space field not quoted: %q", out.String())
	}
	out.Reset()
	if _, err := w.Write([]byte(`{"k":,}` + "\n")); err != nil {
		t.Fatalf("Write empty unquoted value: %v", err)
	}
	if _, _, ok := scanJSONString([]byte("abc"), 0, 3); ok {
		t.Error("scanJSONString accepted non-quote")
	}
	errW := &plainLogWriter{out: errLogOut{}}
	if _, err := errW.Write([]byte(`{"level":"info","message":"hi"}` + "\n")); err == nil {
		t.Error("expected underlying writer error")
	}

	// pidfile error paths: lockPIDFile on closed fd, Stat error on path with NUL, writePID Truncate error on read-only file.
	roPath := filepath.Join(t.TempDir(), "ro.pid")
	if err := os.WriteFile(roPath, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	roFile, err := os.Open(roPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := writePID(roFile); err == nil {
		t.Error("writePID on read-only file succeeded")
	}
	if _, err := lockPIDFile(roFile, "bad\x00path"); err == nil {
		t.Error("lockPIDFile with invalid path succeeded")
	}
	_ = roFile.Close()
	if _, err := lockPIDFile(roFile, roPath); err == nil {
		t.Error("lockPIDFile on closed fd succeeded")
	}
}

type errLogOut struct{}

func (errLogOut) Write([]byte) (int, error) { return 0, os.ErrClosed }
