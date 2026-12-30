package magitrickle

import (
	"bufio"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"magitrickle/models"
	"magitrickle/utils/intID"
)

const (
	subCacheHeader = "magitrickle-sub-cache-v1"
	subCacheExt    = ".gz"
)

func hashSubscriptionCache(sub *models.Subscription) ([32]byte, error) {
	h := sha256.New()
	if err := writeSubscriptionCacheRaw(h, sub.LastUpdate, sub.Rules); err != nil {
		return [32]byte{}, err
	}
	var sum [32]byte
	h.Sum(sum[:0])
	return sum, nil
}

func writeSubscriptionCacheGzip(w io.Writer, sub *models.Subscription) error {
	gz := gzip.NewWriter(w)
	if err := writeSubscriptionCacheRaw(gz, sub.LastUpdate, sub.Rules); err != nil {
		_ = gz.Close()
		return err
	}
	return gz.Close()
}

func writeSubscriptionCacheRaw(w io.Writer, lastUpdate uint32, rules []*models.SubscriptionRule) error {
	bw := bufio.NewWriterSize(w, 32*1024)
	var numBuf [20]byte
	var idBuf [8]byte

	if _, err := bw.WriteString(subCacheHeader); err != nil {
		return err
	}
	if err := bw.WriteByte(' '); err != nil {
		return err
	}
	if _, err := bw.Write(strconv.AppendUint(numBuf[:0], uint64(lastUpdate), 10)); err != nil {
		return err
	}
	if err := bw.WriteByte('\n'); err != nil {
		return err
	}

	for _, rule := range rules {
		if rule == nil {
			continue
		}
		hex.Encode(idBuf[:], rule.ID[:])
		if _, err := bw.Write(idBuf[:]); err != nil {
			return err
		}
		if rule.Enable {
			if _, err := bw.WriteString("\t1\t"); err != nil {
				return err
			}
		} else {
			if _, err := bw.WriteString("\t0\t"); err != nil {
				return err
			}
		}
		if err := writeCacheField(bw, rule.Type); err != nil {
			return err
		}
		if err := bw.WriteByte('\t'); err != nil {
			return err
		}
		if err := writeCacheField(bw, rule.Rule); err != nil {
			return err
		}
		if err := bw.WriteByte('\n'); err != nil {
			return err
		}
	}
	return bw.Flush()
}

func writeCacheField(bw *bufio.Writer, s string) error {
	if !needsCacheQuote(s) {
		_, err := bw.WriteString(s)
		return err
	}
	_, err := bw.WriteString(strconv.Quote(s))
	return err
}

func needsCacheQuote(s string) bool {
	if s == "" || s[0] == '"' {
		return true
	}
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\t', '\n', '\r', '\\', 0:
			return true
		}
	}
	return false
}

func decodeCacheField(s string) (string, error) {
	if len(s) > 0 && s[0] == '"' {
		return strconv.Unquote(s)
	}
	return s, nil
}

func readSubscriptionCache(path string) (lastUpdate uint32, rules []*models.SubscriptionRule, rawHash [32]byte, err error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, nil, [32]byte{}, err
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return 0, nil, [32]byte{}, fmt.Errorf("failed to open gzip cache: %w", err)
	}
	defer gz.Close()

	h := sha256.New()
	br := bufio.NewReaderSize(io.TeeReader(gz, h), 32*1024)

	headerLine, err := br.ReadString('\n')
	if err != nil {
		return 0, nil, [32]byte{}, fmt.Errorf("failed to read cache header: %w", err)
	}
	header := strings.TrimSuffix(headerLine, "\n")
	prefix, tsStr, ok := strings.Cut(header, " ")
	if !ok || prefix != subCacheHeader {
		return 0, nil, [32]byte{}, fmt.Errorf("unsupported subscription cache header %q", header)
	}
	ts, err := strconv.ParseUint(tsStr, 10, 32)
	if err != nil {
		return 0, nil, [32]byte{}, fmt.Errorf("invalid subscription cache timestamp %q: %w", tsStr, err)
	}
	lastUpdate = uint32(ts)

	for {
		line, readErr := br.ReadString('\n')
		if readErr != nil {
			if errors.Is(readErr, io.EOF) && line == "" {
				break
			}
			if errors.Is(readErr, io.EOF) {
				return 0, nil, [32]byte{}, io.ErrUnexpectedEOF
			}
			return 0, nil, [32]byte{}, fmt.Errorf("failed to read cache line: %w", readErr)
		}
		line = strings.TrimSuffix(line, "\n")
		idHex, rest, ok1 := strings.Cut(line, "\t")
		enStr, rest, ok2 := strings.Cut(rest, "\t")
		typeRaw, ruleRaw, ok3 := strings.Cut(rest, "\t")
		if !ok1 || !ok2 || !ok3 {
			return 0, nil, [32]byte{}, fmt.Errorf("malformed cache line")
		}
		id, err := intID.ParseID(idHex)
		if err != nil {
			return 0, nil, [32]byte{}, fmt.Errorf("invalid rule id %q: %w", idHex, err)
		}
		var enable bool
		switch enStr {
		case "1":
			enable = true
		case "0":
			enable = false
		default:
			return 0, nil, [32]byte{}, fmt.Errorf("invalid rule enable flag %q", enStr)
		}
		ruleType, err := decodeCacheField(typeRaw)
		if err != nil {
			return 0, nil, [32]byte{}, fmt.Errorf("invalid rule type: %w", err)
		}
		rulePattern, err := decodeCacheField(ruleRaw)
		if err != nil {
			return 0, nil, [32]byte{}, fmt.Errorf("invalid rule pattern: %w", err)
		}
		rules = append(rules, &models.SubscriptionRule{
			ID:     id,
			Type:   ruleType,
			Rule:   rulePattern,
			Enable: enable,
		})
	}

	if err := gz.Close(); err != nil {
		return 0, nil, [32]byte{}, fmt.Errorf("corrupted gzip cache: %w", err)
	}
	h.Sum(rawHash[:0])
	return lastUpdate, rules, rawHash, nil
}
