package magitrickle

import (
	"bufio"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"magitrickle/models"
	"magitrickle/utils/intID"

	"go.yaml.in/yaml/v2"
)

// writeAppConfigYAML пишет только системные флаги приложения (config.yaml).
func writeAppConfigYAML(w io.Writer, cfgVersion string, appCfg *models.AppConfig) error {
	header, err := yaml.Marshal(struct {
		ConfigVersion string            `yaml:"configVersion"`
		App           *models.AppConfig `yaml:"app"`
	}{
		ConfigVersion: cfgVersion,
		App:           appCfg,
	})
	if err != nil {
		return fmt.Errorf("failed to marshal config header: %w", err)
	}
	if _, err := w.Write(header); err != nil {
		return err
	}
	if len(header) > 0 && header[len(header)-1] != '\n' {
		if _, err := w.Write([]byte{'\n'}); err != nil {
			return err
		}
	}
	return nil
}

// writeRulesYAML пишет пользовательские группы и метаданные подписок (rules.yaml) потоково:
// yaml/v2 в yaml_emitter_emit не сбрасывает срез events, из-за чего yaml.Marshal раздувает кучу
// на сотни МБ при большом числе правил.
func writeRulesYAML(w io.Writer, cfgVersion string, groups []*models.Group, subs []*models.Subscription) error {
	yw := yamlWriter{bw: bufio.NewWriterSize(w, 64*1024)}
	yw.writeString("configVersion: ")
	yw.writeScalar(cfgVersion)
	yw.writeByte('\n')
	yw.writeGroups(groups)
	yw.writeSubscriptions(subs)
	if yw.err != nil {
		return yw.err
	}
	return yw.bw.Flush()
}

type yamlWriter struct {
	bw     *bufio.Writer
	err    error
	numBuf [20]byte
	idBuf  [8]byte
}

func (w *yamlWriter) writeString(s string) {
	if w.err != nil {
		return
	}
	_, w.err = w.bw.WriteString(s)
}

func (w *yamlWriter) writeBytes(b []byte) {
	if w.err != nil {
		return
	}
	_, w.err = w.bw.Write(b)
}

func (w *yamlWriter) writeByte(b byte) {
	if w.err != nil {
		return
	}
	w.err = w.bw.WriteByte(b)
}

func (w *yamlWriter) writeID(id intID.ID) {
	if w.err != nil {
		return
	}
	hex.Encode(w.idBuf[:], id[:])
	w.writeByte('"')
	w.writeBytes(w.idBuf[:])
	w.writeByte('"')
}

func (w *yamlWriter) writeBool(v bool) {
	if v {
		w.writeString("true")
	} else {
		w.writeString("false")
	}
}

func (w *yamlWriter) writeUint32(v uint32) {
	if w.err != nil {
		return
	}
	w.writeBytes(strconv.AppendUint(w.numBuf[:0], uint64(v), 10))
}

func (w *yamlWriter) writeInt(v int) {
	if w.err != nil {
		return
	}
	w.writeBytes(strconv.AppendInt(w.numBuf[:0], int64(v), 10))
}

func (w *yamlWriter) writeScalar(s string) {
	if w.err != nil {
		return
	}
	if isPlainYAMLScalar(s) {
		w.writeString(s)
		return
	}
	if !utf8.ValidString(s) {
		w.writeString(`!!binary "`)
		w.writeString(base64.StdEncoding.EncodeToString([]byte(s)))
		w.writeByte('"')
		return
	}
	const hexDigits = "0123456789abcdef"
	w.writeByte('"')
	for i := 0; i < len(s); {
		b := s[i]
		if b < utf8.RuneSelf {
			switch b {
			case '"':
				w.writeString(`\"`)
			case '\\':
				w.writeString(`\\`)
			case '\x00':
				w.writeString(`\0`)
			case '\a':
				w.writeString(`\a`)
			case '\b':
				w.writeString(`\b`)
			case '\t':
				w.writeString(`\t`)
			case '\n':
				w.writeString(`\n`)
			case '\v':
				w.writeString(`\v`)
			case '\f':
				w.writeString(`\f`)
			case '\r':
				w.writeString(`\r`)
			case '\x1b':
				w.writeString(`\e`)
			default:
				if b < 0x20 || b == 0x7f {
					w.writeString(`\x`)
					w.writeByte(hexDigits[b>>4])
					w.writeByte(hexDigits[b&0x0f])
				} else {
					w.writeByte(b)
				}
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if (r >= 0x80 && r <= 0x9f) || r == '\u2028' || r == '\u2029' || r == '\ufeff' || r == '\ufffe' || r == '\uffff' {
			w.writeString(`\u`)
			w.writeByte(hexDigits[(r>>12)&0x0f])
			w.writeByte(hexDigits[(r>>8)&0x0f])
			w.writeByte(hexDigits[(r>>4)&0x0f])
			w.writeByte(hexDigits[r&0x0f])
		} else {
			w.writeString(s[i : i+size])
		}
		i += size
	}
	w.writeByte('"')
}

func isPlainYAMLScalar(s string) bool {
	if len(s) == 0 {
		return false
	}
	c0 := s[0]
	if !((c0 >= 'a' && c0 <= 'z') || (c0 >= 'A' && c0 <= 'Z')) {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-' || c == '/') {
			return false
		}
	}
	if len(s) <= 5 {
		switch strings.ToLower(s) {
		case "y", "yes", "true", "on", "n", "no", "false", "off", "null":
			return false
		}
	}
	return true
}

func (w *yamlWriter) writeGroups(groups []*models.Group) {
	if len(groups) == 0 {
		w.writeString("groups: []\n")
		return
	}
	w.writeString("groups:\n")
	for _, group := range groups {
		if group == nil {
			w.writeString("- null\n")
			continue
		}
		w.writeString("- id: ")
		w.writeID(group.ID)
		w.writeString("\n  name: ")
		w.writeScalar(group.Name)
		w.writeString("\n  color: ")
		w.writeScalar(group.Color)
		w.writeString("\n  interface: ")
		w.writeScalar(group.Interface)
		w.writeString("\n  enable: ")
		w.writeBool(group.Enable)
		w.writeString("\n  priority: ")
		w.writeInt(group.Priority)
		if len(group.Rules) == 0 {
			w.writeString("\n  rules: []\n")
			continue
		}
		w.writeString("\n  rules:\n")
		for _, rule := range group.Rules {
			if rule == nil {
				w.writeString("  - null\n")
				continue
			}
			w.writeString("  - id: ")
			w.writeID(rule.ID)
			w.writeString("\n    type: ")
			w.writeScalar(rule.Type)
			w.writeString("\n    rule: ")
			w.writeScalar(rule.Rule)
			w.writeString("\n    enable: ")
			w.writeBool(rule.Enable)
			w.writeByte('\n')
		}
	}
}

func (w *yamlWriter) writeSubscriptions(subs []*models.Subscription) {
	if len(subs) == 0 {
		w.writeString("subscriptions: []\n")
		return
	}
	w.writeString("subscriptions:\n")
	for _, sub := range subs {
		if sub == nil {
			w.writeString("- null\n")
			continue
		}
		w.writeString("- id: ")
		w.writeID(sub.ID)
		w.writeString("\n  name: ")
		w.writeScalar(sub.Name)
		w.writeString("\n  interface: ")
		w.writeScalar(sub.Interface)
		if sub.FetchInterface != "" {
			w.writeString("\n  fetch_interface: ")
			w.writeScalar(sub.FetchInterface)
		}
		w.writeString("\n  enable: ")
		w.writeBool(sub.Enable)
		w.writeString("\n  priority: ")
		w.writeInt(sub.Priority)
		w.writeString("\n  url: ")
		w.writeScalar(sub.URL)
		w.writeString("\n  interval: ")
		w.writeUint32(sub.Interval)
		if len(sub.Overrides) == 0 {
			w.writeByte('\n')
			continue
		}
		w.writeString("\n  overrides:\n")
		for _, ov := range sub.Overrides {
			w.writeString("  - rule: ")
			w.writeScalar(ov.Rule)
			if ov.Type != "" {
				w.writeString("\n    type: ")
				w.writeScalar(ov.Type)
			}
			if ov.Enable != nil {
				w.writeString("\n    enable: ")
				w.writeBool(*ov.Enable)
			}
			w.writeByte('\n')
		}
	}
}
