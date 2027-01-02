package iptables

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

type Protocol byte

const (
	ProtocolIPv4 Protocol = 0
	ProtocolIPv6 Protocol = 1
)

var (
	ErrChainNotInitialized = errors.New("chain not initialized")
)

type IPTables struct {
	rules      map[string]map[string]chain
	executable Executable
	// sync guards the staged rules and serializes Commit: it reads the current rules, works out the difference and
	// applies it, and two commits running at once (an API request and an ndm netfilter.d event, say) both see the
	// old state and apply the same changes twice or delete a rule the other one already deleted.
	sync sync.Mutex
}

func NewIPTables(executable Executable) *IPTables {
	return &IPTables{
		rules:      make(map[string]map[string]chain),
		executable: executable,
	}
}

func (ipt *IPTables) Proto() Protocol {
	return ipt.executable.Proto()
}

// HasTable reports whether any chain is registered in table.
func (ipt *IPTables) HasTable(table string) bool {
	ipt.sync.Lock()
	defer ipt.sync.Unlock()

	return len(ipt.rules[table]) > 0
}

// HasChain reports whether chain is registered in table.
func (ipt *IPTables) HasChain(table, chain string) bool {
	ipt.sync.Lock()
	defer ipt.sync.Unlock()

	return ipt.rules[table] != nil && ipt.rules[table][chain] != nil
}

func (ipt *IPTables) RegisterChainDelete(table, chainName string) error {
	ipt.sync.Lock()
	defer ipt.sync.Unlock()

	if _, ok := ipt.rules[table]; !ok {
		ipt.rules[table] = make(map[string]chain)
	}
	ipt.rules[table][chainName] = &chainDelete{}
	return nil
}

func (ipt *IPTables) RegisterChainPatch(table, chainName string) error {
	ipt.sync.Lock()
	defer ipt.sync.Unlock()

	if _, ok := ipt.rules[table]; !ok {
		ipt.rules[table] = make(map[string]chain)
	}
	ipt.rules[table][chainName] = &chainPatch{}
	return nil
}

func (ipt *IPTables) RegisterChainOverride(table, chainName string) error {
	ipt.sync.Lock()
	defer ipt.sync.Unlock()

	if _, ok := ipt.rules[table]; !ok {
		ipt.rules[table] = make(map[string]chain)
	}
	ipt.rules[table][chainName] = &chainOverride{}
	return nil
}

// SetChain регистрирует цепочку, содержимое которой целиком заменяется на
// rules. В отличие от RegisterChainOverride с последующими Append, замена
// атомарна: параллельный Commit не увидит цепочку пустой или заполненной
// наполовину.
func (ipt *IPTables) SetChain(table, chainName string, rules [][]string) error {
	override := &chainOverride{rules: make([]Rule, len(rules))}
	for i, args := range rules {
		override.rules[i] = ruleFromStrings(args)
	}

	ipt.sync.Lock()
	defer ipt.sync.Unlock()

	if _, ok := ipt.rules[table]; !ok {
		ipt.rules[table] = make(map[string]chain)
	}
	ipt.rules[table][chainName] = override
	return nil
}

func (ipt *IPTables) Append(table, chain string, ruleArgs ...string) error {
	ipt.sync.Lock()
	defer ipt.sync.Unlock()

	if ipt.rules[table] == nil || ipt.rules[table][chain] == nil {
		return ErrChainNotInitialized
	}

	return ipt.rules[table][chain].Append(ruleFromStrings(ruleArgs))
}

func (ipt *IPTables) Insert(table, chain string, ruleNum int, ruleArgs ...string) error {
	ipt.sync.Lock()
	defer ipt.sync.Unlock()

	if ipt.rules[table] == nil || ipt.rules[table][chain] == nil {
		return ErrChainNotInitialized
	}

	return ipt.rules[table][chain].Insert(ruleNum, ruleFromStrings(ruleArgs))
}

func (ipt *IPTables) Delete(table, chain string, ruleArgs ...string) error {
	ipt.sync.Lock()
	defer ipt.sync.Unlock()

	if ipt.rules[table] == nil || ipt.rules[table][chain] == nil {
		return ErrChainNotInitialized
	}

	return ipt.rules[table][chain].Delete(ruleFromStrings(ruleArgs))
}

func (ipt *IPTables) GetCurrentRules() (map[string]map[string][]Rule, error) {
	rules := make(map[string]map[string][]Rule)

	data, err := ipt.executable.Save()
	if err != nil {
		return nil, err
	}

	lines := bytes.Split(data, []byte("\n"))
	var currentTable string
	for _, line := range lines {
		if len(line) == 0 {
			continue
		}

		switch line[0] {
		case '*':
			currentTable = string(line[1:])
			if rules[currentTable] == nil {
				rules[currentTable] = make(map[string][]Rule)
			}

		case ':':
			// Формат: ":CHAIN POLICY [packets:bytes]"
			// Найдём первый пробел для получения имени chain
			spaceIdx := bytes.IndexByte(line[1:], ' ')
			var chainName string
			if spaceIdx == -1 {
				chainName = string(line[1:])
			} else {
				chainName = string(line[1 : 1+spaceIdx])
			}
			if chainName == "" {
				return nil, fmt.Errorf("invalid chain declaration")
			}
			if rules[currentTable][chainName] == nil {
				rules[currentTable][chainName] = []Rule{}
			}

		case '-':
			if currentTable == "" {
				return nil, fmt.Errorf("rule outside of table")
			}

			fields := splitFields(line)
			if len(fields) < 2 {
				return nil, fmt.Errorf("invalid rule: %q", line)
			}

			chainName := string(fields[1])
			if len(fields[0]) < 2 {
				return nil, fmt.Errorf("invalid rule command: %q", fields[0])
			}
			switch fields[0][1] {
			case 'A': // Append
				// fields[2:] - правило без оператора
				rules[currentTable][chainName] = append(rules[currentTable][chainName], fields[2:])

			default:
				return nil, fmt.Errorf("unknown iptables command %q", fields[0])
			}

		case '#':
			continue

		case 'C':
			currentTable = ""

		default:
			return nil, fmt.Errorf("unknown iptables input %q", line)
		}
	}

	return rules, nil
}

// splitFields разбивает строку на поля по пробелам, возвращая срезы оригинального буфера
func splitFields(data []byte) [][]byte {
	var fields [][]byte
	start := -1
	for i, b := range data {
		if b == ' ' || b == '\t' {
			if start >= 0 {
				fields = append(fields, data[start:i])
				start = -1
			}
		} else {
			if start < 0 {
				start = i
			}
		}
	}
	if start >= 0 {
		fields = append(fields, data[start:])
	}
	return fields
}

// Commit приводит iptables к зарегистрированным цепочкам. Удалённые
// цепочки после этого забываются: иначе регистрации удалённых экземпляров
// маршрутов копились бы и перебирались при каждом Commit. Регистрация во
// время Commit ждёт его окончания, так что забывается ровно то, что было
// применено.
func (ipt *IPTables) Commit() error {
	ipt.sync.Lock()
	defer ipt.sync.Unlock()

	return ipt.commitLocked()
}

func (ipt *IPTables) commitLocked() error {
	deleted, err := ipt.commitWithRetry()
	if err != nil {
		return err
	}
	for _, r := range deleted {
		delete(ipt.rules[r.table], r.chain)
	}
	return nil
}

// AppendLive дописывает правила в конец цепочки, заданной SetChain, и сразу применяет только их — без iptables-save
// и сверки, которые дороги для длинных цепочек. Если не вышло (цепочку успели снести извне), делает полный Commit.
// При ошибке правила не остаются зарегистрированными.
func (ipt *IPTables) AppendLive(table, chainName string, rules [][]string) error {
	ipt.sync.Lock()
	defer ipt.sync.Unlock()

	override, ok := ipt.rules[table][chainName].(*chainOverride)
	if !ok {
		return ErrChainNotInitialized
	}

	buf := new(bytes.Buffer)
	fmt.Fprintf(buf, "*%s\n", table)
	for _, args := range rules {
		rule := ruleFromStrings(args)
		if err := override.Append(rule); err != nil {
			return err
		}
		fmt.Fprintf(buf, "-A %s ", chainName)
		ruleWriteTo(buf, rule)
		buf.WriteByte('\n')
	}
	buf.WriteString("COMMIT\n")

	err := ipt.executable.Restore(buf.Bytes())
	if err == nil {
		return nil
	}
	log.Debug().Err(err).Str("chain", chainName).Msg("failed to append rules, committing the whole state")
	if err := ipt.commitLocked(); err != nil {
		override.truncate(len(rules))
		return err
	}
	return nil
}

// ReplaceLive целиком заменяет содержимое цепочки, заданной SetChain, без iptables-save и сверки всех таблиц.
// При ошибке откатывается на полный Commit; если и он не удался, возвращает прежнее состояние цепочки.
func (ipt *IPTables) ReplaceLive(table, chainName string, rules [][]string) error {
	ipt.sync.Lock()
	defer ipt.sync.Unlock()

	prev, ok := ipt.rules[table][chainName].(*chainOverride)
	if !ok {
		return ErrChainNotInitialized
	}

	next := &chainOverride{rules: make([]Rule, len(rules))}
	buf := new(bytes.Buffer)
	// Не пишем :<chain> - [0:0]: если цепочку снесли извне (например, NDM),
	// -F должен вернуть ошибку и запустить commitLocked для восстановления переходов.
	fmt.Fprintf(buf, "*%s\n-F %s\n", table, chainName)
	for i, args := range rules {
		rule := ruleFromStrings(args)
		next.rules[i] = rule
		fmt.Fprintf(buf, "-A %s ", chainName)
		ruleWriteTo(buf, rule)
		buf.WriteByte('\n')
	}
	buf.WriteString("COMMIT\n")

	ipt.rules[table][chainName] = next
	err := ipt.executable.Restore(buf.Bytes())
	if err == nil {
		return nil
	}
	log.Debug().Err(err).Str("chain", chainName).Msg("failed to replace chain, committing the whole state")
	if err := ipt.commitLocked(); err != nil {
		ipt.rules[table][chainName] = prev
		return err
	}
	return nil
}

const commitAttempts = 3

var commitRetryDelay = 300 * time.Millisecond

func (ipt *IPTables) commitWithRetry() (deleted []registration, err error) {
	for attempt := 1; ; attempt++ {
		deleted, err = ipt.commit()
		if err == nil || attempt >= commitAttempts {
			return deleted, err
		}
		log.Warn().Err(err).Int("attempt", attempt).Msg("iptables commit failed, retrying")
		time.Sleep(time.Duration(attempt) * commitRetryDelay)
	}
}

// registration — цепочка, зарегистрированная в IPTables.
type registration struct {
	table, chain string
}

// commit применяет зарегистрированные цепочки и возвращает удалённые.
// Вызывается под ipt.sync.
func (ipt *IPTables) commit() (deleted []registration, err error) {
	buf := new(bytes.Buffer)
	start := time.Now()
	defer func() {
		elapsed := time.Since(start)
		iptType := "iptables"
		if ipt.Proto() == ProtocolIPv6 {
			iptType = "ip6tables"
		}
		var logEvent *zerolog.Event
		if err != nil {
			logEvent = log.Error().Err(err)
		} else {
			logEvent = log.Trace()
		}
		logEvent.Dur("elapsed_ms", elapsed).Str("type", iptType).Bytes("buf", buf.Bytes()).Msg("iptables commit")
	}()

	curRules, err := ipt.GetCurrentRules()
	if err != nil {
		return nil, err
	}

	for tableName, table := range ipt.rules {
		curTable := curRules[tableName]

		var tableExists bool
		tableNameBytes := []byte(tableName)

		commandsPrioritized := make(map[int8][]command)
		for chainName, chain := range table {
			if _, ok := chain.(*chainDelete); ok {
				deleted = append(deleted, registration{table: tableName, chain: chainName})
			}
			chainNameBytes := []byte(chainName)
			var curChain []Rule
			if curTable[chainName] != nil {
				curChain = curTable[chainName]
			}
			commands, priority, err := chain.Compile(chainNameBytes, curChain)
			if err != nil {
				return nil, err
			}
			if commandsPrioritized[int8(priority)] == nil {
				commandsPrioritized[int8(priority)] = make([]command, 0)
			}
			if len(commands) > 0 {
				if !tableExists {
					buf.WriteByte('*')
					buf.Write(tableNameBytes)
					buf.WriteByte('\n')
					tableExists = true
				}
				buf.WriteByte(':')
				buf.Write(chainNameBytes)
				buf.WriteString(" - [0:0]\n")
				commandsPrioritized[int8(priority)] = append(commandsPrioritized[int8(priority)], commands...)
			}
		}

		if !tableExists {
			continue
		}

		priorities := make([]int8, 0, len(commandsPrioritized))
		for priority := range commandsPrioritized {
			priorities = append(priorities, priority)
		}
		slices.Sort(priorities)

		for _, priority := range priorities {
			for _, cmd := range commandsPrioritized[priority] {
				switch cmd.Option {
				case optionAppend:
					buf.WriteString("-A ")
					buf.Write(cmd.Chain)
					if len(cmd.Rule) > 0 {
						buf.WriteByte(' ')
						ruleWriteTo(buf, cmd.Rule)
					}
					buf.WriteByte('\n')
				case optionDelete:
					buf.WriteString("-D ")
					buf.Write(cmd.Chain)
					if len(cmd.Rule) > 0 {
						buf.WriteByte(' ')
						ruleWriteTo(buf, cmd.Rule)
					}
					buf.WriteByte('\n')
				case optionInsert:
					buf.WriteString("-I ")
					buf.Write(cmd.Chain)
					buf.WriteByte(' ')
					buf.WriteString(strconv.Itoa(cmd.RuleNum))
					if len(cmd.Rule) > 0 {
						buf.WriteByte(' ')
						ruleWriteTo(buf, cmd.Rule)
					}
					buf.WriteByte('\n')
				case optionFlush:
					buf.WriteString("-F ")
					buf.Write(cmd.Chain)
					buf.WriteByte('\n')
				case optionDeleteChain:
					buf.WriteString("-X ")
					buf.Write(cmd.Chain)
					buf.WriteByte('\n')
				}
			}
		}
		buf.WriteString("COMMIT\n")
	}

	if buf.Len() == 0 {
		return deleted, nil
	}

	return deleted, ipt.executable.Restore(buf.Bytes())
}

// Probe checks that save and restore work for all given tables without modifying rules.
func (ipt *IPTables) Probe(tables ...string) error {
	ipt.sync.Lock()
	defer ipt.sync.Unlock()

	var buf bytes.Buffer
	for _, table := range tables {
		fmt.Fprintf(&buf, "*%s\nCOMMIT\n", table)
	}

	var err error
	for attempt := 1; ; attempt++ {
		if _, err = ipt.executable.Save(); err == nil && buf.Len() > 0 {
			err = ipt.executable.Restore(buf.Bytes())
		}
		if err == nil || attempt >= commitAttempts || !strings.Contains(err.Error(), "xtables lock") {
			return err
		}
		time.Sleep(time.Duration(attempt) * commitRetryDelay)
	}
}
