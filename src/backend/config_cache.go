package magitrickle

import (
	"bufio"
	"compress/flate"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"os"

	"magitrickle/models"

	"github.com/rs/zerolog/log"
	"golang.org/x/sys/unix"
)

const (
	subCacheExt        = ".bin"
	subCacheHeaderSize = 48
	subCacheChunkRules = 512

	// Минимальный и максимальный запас свободного места (10% ФС в этих границах),
	// ниже которого запись временного кэша подписок пропускается, чтобы не забить /tmp.
	subCacheReserveMin uint64 = 4 * 1024 * 1024
	subCacheReserveMax uint64 = 16 * 1024 * 1024

	// Ограничения на чтении защищают от OOM на битом заголовке в /tmp.
	maxSubCacheRules         = 4_000_000
	maxSubCacheRuleBytes     = 256 * 1024 * 1024
	maxSubCacheCustomTypeLen = 1024

	ruleTypeCodeEmpty     byte = 0
	ruleTypeCodeNamespace byte = 1
	ruleTypeCodeDomain    byte = 2
	ruleTypeCodeWildcard  byte = 3
	ruleTypeCodeRegEx     byte = 4
	ruleTypeCodeSubnet    byte = 5
	ruleTypeCodeSubnet6   byte = 6
	ruleTypeCodeDSCP      byte = 7
	ruleTypeCodeCustom    byte = 0x7f
)

var subCacheMagic = [4]byte{'M', 'T', 0, 1}

// Формат файла кэша подписки (BinCol + flate.BestSpeed):
//   - Заголовок (48 байт): magic "MT\x00\x01" (4) | LastUpdate uint32 LE (4) | Count uint32 LE (4) | TotalRuleBytes uint32 LE (4) | BodyHash [32]byte (32)
//   - Колонка 1 (несжатая): Count * 4 байт сырых ID правил (случайные ID не сжимаются и не засоряют LZ77-словарь)
//   - Поток flate (BestSpeed):
//       Колонка 2: Count байт флагов (bit 7 = Enable, bits 0..6 = код типа; если 0x7f, следом идут uvarint+bytes кастомных типов)
//       Колонка 3: Count uvarint-длин строк Rule
//       Колонка 4: TotalRuleBytes байт строк Rule подряд
//   - Хвост (4 байта): IEEE CRC32 LE от логического несжатого потока (заголовок + ID + тело до сжатия)

func encodeCacheRuleType(t string) byte {
	switch t {
	case "":
		return ruleTypeCodeEmpty
	case models.RuleTypeNamespace:
		return ruleTypeCodeNamespace
	case models.RuleTypeDomain:
		return ruleTypeCodeDomain
	case models.RuleTypeWildcard:
		return ruleTypeCodeWildcard
	case models.RuleTypeRegEx:
		return ruleTypeCodeRegEx
	case models.RuleTypeSubnet:
		return ruleTypeCodeSubnet
	case models.RuleTypeSubnet6:
		return ruleTypeCodeSubnet6
	case models.RuleTypeDSCP:
		return ruleTypeCodeDSCP
	default:
		return ruleTypeCodeCustom
	}
}

func decodeCacheRuleType(code byte) (string, bool) {
	switch code {
	case ruleTypeCodeEmpty:
		return "", true
	case ruleTypeCodeNamespace:
		return models.RuleTypeNamespace, true
	case ruleTypeCodeDomain:
		return models.RuleTypeDomain, true
	case ruleTypeCodeWildcard:
		return models.RuleTypeWildcard, true
	case ruleTypeCodeRegEx:
		return models.RuleTypeRegEx, true
	case ruleTypeCodeSubnet:
		return models.RuleTypeSubnet, true
	case ruleTypeCodeSubnet6:
		return models.RuleTypeSubnet6, true
	case ruleTypeCodeDSCP:
		return models.RuleTypeDSCP, true
	default:
		return "", false
	}
}

func scanSubCacheStats(rules []*models.SubscriptionRule) (count, totalRuleBytes uint32, hasCustomTypes bool, err error) {
	var totalBytes uint64
	var totalCount uint64
	for _, r := range rules {
		if r == nil {
			continue
		}
		totalCount++
		totalBytes += uint64(len(r.Rule))
		if !hasCustomTypes && encodeCacheRuleType(r.Type) == ruleTypeCodeCustom {
			hasCustomTypes = true
		}
	}
	if totalCount > math.MaxUint32 || totalBytes > math.MaxUint32 {
		return 0, 0, false, fmt.Errorf("subscription cache exceeds uint32 bounds: rules=%d bytes=%d", totalCount, totalBytes)
	}
	return uint32(totalCount), uint32(totalBytes), hasCustomTypes, nil
}

func encodeSubCacheHeader(lastUpdate, count, totalRuleBytes uint32, bodyHash [32]byte) [subCacheHeaderSize]byte {
	var hdr [subCacheHeaderSize]byte
	copy(hdr[0:4], subCacheMagic[:])
	binary.LittleEndian.PutUint32(hdr[4:8], lastUpdate)
	binary.LittleEndian.PutUint32(hdr[8:12], count)
	binary.LittleEndian.PutUint32(hdr[12:16], totalRuleBytes)
	copy(hdr[16:48], bodyHash[:])
	return hdr
}

func writeSubCacheBody(bw *bufio.Writer, rules []*models.SubscriptionRule, hasCustomTypes bool) error {
	for _, r := range rules {
		if r == nil {
			continue
		}
		flag := encodeCacheRuleType(r.Type)
		if r.Enable {
			flag |= 0x80
		}
		if err := bw.WriteByte(flag); err != nil {
			return err
		}
	}

	var tmp [binary.MaxVarintLen64]byte
	if hasCustomTypes {
		for _, r := range rules {
			if r == nil || encodeCacheRuleType(r.Type) != ruleTypeCodeCustom {
				continue
			}
			n := binary.PutUvarint(tmp[:], uint64(len(r.Type)))
			if _, err := bw.Write(tmp[:n]); err != nil {
				return err
			}
			if _, err := bw.WriteString(r.Type); err != nil {
				return err
			}
		}
	}

	for _, r := range rules {
		if r == nil {
			continue
		}
		n := binary.PutUvarint(tmp[:], uint64(len(r.Rule)))
		if _, err := bw.Write(tmp[:n]); err != nil {
			return err
		}
	}

	for _, r := range rules {
		if r == nil {
			continue
		}
		if _, err := bw.WriteString(r.Rule); err != nil {
			return err
		}
	}
	return nil
}

func hashSubscriptionCache(sub *models.Subscription) ([32]byte, error) {
	h := sha256.New()
	if err := writeSubscriptionCacheRaw(h, sub.LastUpdate, sub.BodyHash, sub.Rules); err != nil {
		return [32]byte{}, err
	}
	var sum [32]byte
	h.Sum(sum[:0])
	return sum, nil
}

func writeSubscriptionCacheRaw(w io.Writer, lastUpdate uint32, bodyHash [32]byte, rules []*models.SubscriptionRule) error {
	count, totalRuleBytes, hasCustomTypes, err := scanSubCacheStats(rules)
	if err != nil {
		return err
	}
	bw := bufio.NewWriterSize(w, 32*1024)
	hdr := encodeSubCacheHeader(lastUpdate, count, totalRuleBytes, bodyHash)
	if _, err := bw.Write(hdr[:]); err != nil {
		return err
	}
	for _, r := range rules {
		if r == nil {
			continue
		}
		if _, err := bw.Write(r.ID[:]); err != nil {
			return err
		}
	}
	if err := writeSubCacheBody(bw, rules, hasCustomTypes); err != nil {
		return err
	}
	return bw.Flush()
}

func writeSubscriptionCache(w io.Writer, sub *models.Subscription) error {
	count, totalRuleBytes, hasCustomTypes, err := scanSubCacheStats(sub.Rules)
	if err != nil {
		return err
	}

	bw := bufio.NewWriterSize(w, 32*1024)
	crc := crc32.NewIEEE()

	hdr := encodeSubCacheHeader(sub.LastUpdate, count, totalRuleBytes, sub.BodyHash)
	_, _ = crc.Write(hdr[:])
	if _, err := bw.Write(hdr[:]); err != nil {
		return err
	}

	for _, r := range sub.Rules {
		if r == nil {
			continue
		}
		_, _ = crc.Write(r.ID[:])
		if _, err := bw.Write(r.ID[:]); err != nil {
			return err
		}
	}

	fw, err := flate.NewWriter(bw, flate.BestSpeed)
	if err != nil {
		return err
	}
	fbw := bufio.NewWriterSize(io.MultiWriter(fw, crc), 32*1024)
	if err := writeSubCacheBody(fbw, sub.Rules, hasCustomTypes); err != nil {
		_ = fw.Close()
		return err
	}
	if err := fbw.Flush(); err != nil {
		_ = fw.Close()
		return err
	}
	if err := fw.Close(); err != nil {
		return err
	}

	var trailer [4]byte
	binary.LittleEndian.PutUint32(trailer[:], crc.Sum32())
	if _, err := bw.Write(trailer[:]); err != nil {
		return err
	}
	return bw.Flush()
}

func readSubscriptionCache(path string) (lastUpdate uint32, bodyHash [32]byte, rules []*models.SubscriptionRule, rawHash [32]byte, err error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, [32]byte{}, nil, [32]byte{}, err
	}
	defer f.Close()

	fbr := bufio.NewReaderSize(f, 32*1024)
	h := sha256.New()
	crc := crc32.NewIEEE()
	both := io.MultiWriter(h, crc)

	var hdr [subCacheHeaderSize]byte
	if _, err := io.ReadFull(fbr, hdr[:]); err != nil {
		return 0, [32]byte{}, nil, [32]byte{}, fmt.Errorf("failed to read cache header: %w", err)
	}
	if [4]byte(hdr[0:4]) != subCacheMagic {
		return 0, [32]byte{}, nil, [32]byte{}, fmt.Errorf("unsupported subscription cache magic %x", hdr[0:4])
	}
	_, _ = both.Write(hdr[:])

	lastUpdate = binary.LittleEndian.Uint32(hdr[4:8])
	count := binary.LittleEndian.Uint32(hdr[8:12])
	totalRuleBytes := binary.LittleEndian.Uint32(hdr[12:16])
	copy(bodyHash[:], hdr[16:48])
	if count > maxSubCacheRules || totalRuleBytes > maxSubCacheRuleBytes {
		return 0, [32]byte{}, nil, [32]byte{}, fmt.Errorf("subscription cache bounds exceeded: rules=%d bytes=%d", count, totalRuleBytes)
	}

	var slab []models.SubscriptionRule
	if count > 0 {
		slab = make([]models.SubscriptionRule, count)
		rules = make([]*models.SubscriptionRule, count)
	}

	// Колонка 1: сырые ID читаем фиксированным буфером без лишних аллокаций на куче.
	var idChunk [1024 * 4]byte
	for start := uint32(0); start < count; {
		n := count - start
		if n > 1024 {
			n = 1024
		}
		buf := idChunk[:n*4]
		if _, err := io.ReadFull(fbr, buf); err != nil {
			return 0, [32]byte{}, nil, [32]byte{}, fmt.Errorf("failed to read cache ids: %w", err)
		}
		_, _ = both.Write(buf)
		for j := uint32(0); j < n; j++ {
			idx := start + j
			copy(slab[idx].ID[:], buf[j*4:j*4+4])
			rules[idx] = &slab[idx]
		}
		start += n
	}

	// Колонки 2..4: поток flate. fbr реализует io.ByteReader, поэтому flate
	// не буферизует лишние байты и оставляет 4-байтовый хвост CRC32 нетронутым.
	fr := flate.NewReader(fbr)
	defer fr.Close()
	br := bufio.NewReaderSize(io.TeeReader(fr, both), 32*1024)

	// Колонка 2: флаги (Enable + enum Type).
	var flagChunk [4096]byte
	var customIdx []uint32
	for start := uint32(0); start < count; {
		n := count - start
		if n > uint32(len(flagChunk)) {
			n = uint32(len(flagChunk))
		}
		buf := flagChunk[:n]
		if _, err := io.ReadFull(br, buf); err != nil {
			return 0, [32]byte{}, nil, [32]byte{}, fmt.Errorf("failed to read cache flags: %w", err)
		}
		for j := uint32(0); j < n; j++ {
			idx := start + j
			fl := buf[j]
			slab[idx].Enable = (fl & 0x80) != 0
			code := fl & 0x7f
			if code == ruleTypeCodeCustom {
				customIdx = append(customIdx, idx)
			} else {
				t, ok := decodeCacheRuleType(code)
				if !ok {
					return 0, [32]byte{}, nil, [32]byte{}, fmt.Errorf("invalid rule type code %d", code)
				}
				slab[idx].Type = t
			}
		}
		start += n
	}

	if len(customIdx) > 0 {
		var tmp []byte
		for _, idx := range customIdx {
			tlen, err := binary.ReadUvarint(br)
			if err != nil {
				return 0, [32]byte{}, nil, [32]byte{}, fmt.Errorf("failed to read custom rule type length: %w", err)
			}
			if tlen > maxSubCacheCustomTypeLen {
				return 0, [32]byte{}, nil, [32]byte{}, fmt.Errorf("custom rule type length %d exceeds limit", tlen)
			}
			if cap(tmp) < int(tlen) {
				tmp = make([]byte, tlen)
			}
			if _, err := io.ReadFull(br, tmp[:tlen]); err != nil {
				return 0, [32]byte{}, nil, [32]byte{}, fmt.Errorf("failed to read custom rule type: %w", err)
			}
			slab[idx].Type = string(tmp[:tlen])
		}
	}

	// Колонка 3: длины строк правил.
	var ruleLens []uint32
	if count > 0 {
		ruleLens = make([]uint32, count)
	}
	var sumLens uint64
	for i := uint32(0); i < count; i++ {
		l, err := binary.ReadUvarint(br)
		if err != nil {
			return 0, [32]byte{}, nil, [32]byte{}, fmt.Errorf("failed to read rule length: %w", err)
		}
		sumLens += l
		if sumLens > uint64(totalRuleBytes) {
			return 0, [32]byte{}, nil, [32]byte{}, fmt.Errorf("rule lengths exceed header byte count")
		}
		ruleLens[i] = uint32(l)
	}
	if sumLens != uint64(totalRuleBytes) {
		return 0, [32]byte{}, nil, [32]byte{}, fmt.Errorf("rule bytes mismatch: got %d, want %d", sumLens, totalRuleBytes)
	}

	// Колонка 4: чанкованные строковые арены (по 512 правил — минимум аллокаций
	// и ограниченное удержание буфера при частичном обновлении подписки).
	var chunkBuf []byte
	for start := uint32(0); start < count; start += subCacheChunkRules {
		end := start + subCacheChunkRules
		if end > count {
			end = count
		}
		var chunkBytes uint32
		for i := start; i < end; i++ {
			chunkBytes += ruleLens[i]
		}
		if cap(chunkBuf) < int(chunkBytes) {
			chunkBuf = make([]byte, chunkBytes)
		}
		if _, err := io.ReadFull(br, chunkBuf[:chunkBytes]); err != nil {
			return 0, [32]byte{}, nil, [32]byte{}, fmt.Errorf("failed to read rule data: %w", err)
		}
		chunkStr := string(chunkBuf[:chunkBytes])
		off := uint32(0)
		for i := start; i < end; i++ {
			l := ruleLens[i]
			slab[i].Rule = chunkStr[off : off+l]
			off += l
		}
	}

	// Дочитываем flate до EOF, чтобы убедиться в отсутствии лишних данных внутри потока.
	if n, err := br.Read(flagChunk[:1]); n != 0 || !errors.Is(err, io.EOF) {
		if err == nil {
			return 0, [32]byte{}, nil, [32]byte{}, fmt.Errorf("unexpected trailing data in compressed cache stream")
		}
		return 0, [32]byte{}, nil, [32]byte{}, fmt.Errorf("corrupted compressed cache stream: %w", err)
	}
	if err := fr.Close(); err != nil {
		return 0, [32]byte{}, nil, [32]byte{}, fmt.Errorf("corrupted compressed cache: %w", err)
	}

	var trailer [4]byte
	if _, err := io.ReadFull(fbr, trailer[:]); err != nil {
		return 0, [32]byte{}, nil, [32]byte{}, fmt.Errorf("failed to read cache crc32: %w", err)
	}
	if binary.LittleEndian.Uint32(trailer[:]) != crc.Sum32() {
		return 0, [32]byte{}, nil, [32]byte{}, fmt.Errorf("subscription cache crc32 mismatch")
	}
	if _, err := fbr.ReadByte(); !errors.Is(err, io.EOF) {
		return 0, [32]byte{}, nil, [32]byte{}, fmt.Errorf("unexpected trailing bytes after cache trailer")
	}

	h.Sum(rawHash[:0])
	return lastUpdate, bodyHash, rules, rawHash, nil
}

var subCacheFSStats = func(dir string) (total, avail uint64, err error) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0, 0, err
	}
	bsize := st.Frsize
	if bsize <= 0 {
		bsize = st.Bsize
	}
	if bsize <= 0 {
		return 0, 0, nil
	}
	unit := uint64(bsize)
	return st.Blocks * unit, st.Bavail * unit, nil
}

func estimateSubCacheBytes(sub *models.Subscription) uint64 {
	var count, ruleBytes uint64
	for _, r := range sub.Rules {
		if r == nil {
			continue
		}
		count++
		ruleBytes += uint64(len(r.Rule))
	}
	// Заголовок + CRC32 + несжатые 4-байтовые ID + оценка сжатого тела (~50% сырых строк + 64 KiB запаса).
	return subCacheHeaderSize + 4 + count*4 + ruleBytes/2 + 64*1024
}

func subCacheHasRoom(dir string, need uint64) (ok bool, avail, required uint64) {
	total, avail, err := subCacheFSStats(dir)
	if err != nil || total == 0 {
		return true, 0, 0
	}
	reserve := min(max(total/10, subCacheReserveMin), subCacheReserveMax)
	if need > math.MaxUint64-reserve {
		return false, avail, math.MaxUint64
	}
	required = need + reserve
	return avail >= required, avail, required
}

// writeSubscriptionCacheFile пишет сжатый кэш подписки, если на ФС достаточно
// свободного места. При нехватке места удаляет устаревший кэш этой подписки,
// логирует предупреждение и возвращает written=false, err=nil.
func writeSubscriptionCacheFile(subCacheDir, cachePath string, sub *models.Subscription) (bool, error) {
	if ok, avail, required := subCacheHasRoom(subCacheDir, estimateSubCacheBytes(sub)); !ok {
		log.Warn().
			Str("subscription", sub.ID.String()).
			Uint64("availBytes", avail).
			Uint64("requiredBytes", required).
			Msg("skipping subscription cache write: insufficient free space")
		_ = os.Remove(cachePath)
		return false, nil
	}
	if err := writeFileAtomicStreamOpt(cachePath, 0600, false, func(w io.Writer) error {
		return writeSubscriptionCache(w, sub)
	}); err != nil {
		return false, err
	}
	return true, nil
}
