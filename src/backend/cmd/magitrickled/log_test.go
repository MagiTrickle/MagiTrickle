package main

import (
	"bytes"
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/rs/zerolog"
)

func TestPlainLogWriterFormat(t *testing.T) {
	var buf bytes.Buffer
	logger := zerolog.New(&plainLogWriter{out: &buf}).With().Timestamp().Logger()

	logger.Info().Str("version", "1.0").Msg("starting MagiTrickle daemon")
	logger.Debug().
		Str("id", "00ff").
		Str("name", "log.dns.test.").
		Int("qtype", 1).
		Str("clientAddr", "192.168.1.2:54321").
		Str("network", "udp").
		Msg("requested record")
	logger.Warn().
		Err(errors.New("dial tcp: timeout")).
		Strs("pool", []string{"198.19.0.0/16", "2001:2::/112"}).
		Msg("fallback")
	logger.Trace().Msg("trace line")

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("got %d lines, want 4:\n%s", len(lines), buf.String())
	}
	if !strings.Contains(lines[0], " INF starting MagiTrickle daemon version=1.0") {
		t.Errorf("line 0 = %q", lines[0])
	}
	// E2E tests rely on " DBG " / " INF " / " TRC " tags and sorted field order (clientAddr before name before network).
	re := regexp.MustCompile(` DBG requested record clientAddr=192\.168\.1\.2:54321 id=00ff name=log\.dns\.test\. network=udp qtype=1$`)
	if !re.MatchString(lines[1]) {
		t.Errorf("line 1 = %q, did not match %s", lines[1], re)
	}
	if !strings.Contains(lines[2], ` WRN fallback error="dial tcp: timeout" pool=["198.19.0.0/16","2001:2::/112"]`) {
		t.Errorf("line 2 = %q", lines[2])
	}
	if !strings.Contains(lines[3], " TRC trace line") {
		t.Errorf("line 3 = %q", lines[3])
	}
}

func TestPlainLogWriterPassesThroughNonJSON(t *testing.T) {
	var buf bytes.Buffer
	w := &plainLogWriter{out: &buf}
	raw := []byte("plain line\n")
	n, err := w.Write(raw)
	if err != nil || n != len(raw) || buf.String() != "plain line\n" {
		t.Fatalf("Write = (%d, %v, %q)", n, err, buf.String())
	}
}
