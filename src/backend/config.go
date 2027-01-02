package magitrickle

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"magitrickle/constant"
	"magitrickle/models"
	subscriptionsPkg "magitrickle/subscriptions"
	"magitrickle/utils/intID"

	"github.com/dlclark/regexp2"
	"github.com/rs/zerolog/log"
	"go.yaml.in/yaml/v2"
)

var colorRegExp = regexp2.MustCompile(`^#[0-9a-f]{6}$`, regexp2.IgnoreCase)

const (
	appConfigFileName = "config.yaml"
	rulesFileName     = "rules.yaml"
)

var defaultStateDir = constant.AppStateDir

type fileStamp struct {
	hash    [32]byte
	size    int64
	modTime time.Time
}

// persistedConfigHashes хранит SHA-256 и stat-отпечаток последнего содержимого каждого файла на диске,
// чтобы SaveConfig не перезаписывал неизменившиеся файлы и при этом восстанавливал изменённые/битые снаружи.
type persistedConfigHashes struct {
	hasApp   bool
	app      fileStamp
	hasRules bool
	rules    fileStamp
	subs     map[intID.ID]fileStamp
}

func (a *App) stateDirPath() string {
	if a.stateDir != "" {
		return a.stateDir
	}
	return defaultStateDir
}

func (a *App) subCacheDirPath() string {
	if a.stateDir != "" {
		return filepath.Join(a.stateDir, "tmp", "subscriptions")
	}
	return filepath.Join(os.TempDir(), "magitrickle", "subscriptions")
}

// LoadConfig загружает конфиг целиком или не меняет ничего: настройки,
// группы и подписки собираются и проверяются заранее, а подменяются вместе.
//
// Пока конфиг ни разу не загрузился, SaveConfig отказывается писать файл:
// иначе после неудачной загрузки при старте первое же сохранение затёрло
// бы его пустым состоянием. Если же не удалось перечитать файл позже, в
// памяти остаётся загруженное ранее рабочее состояние, и сохранять его
// можно — правки из UI не должны молча теряться. Start без загруженного
// конфига не запускается.
func (a *App) LoadConfig() error {
	err := a.loadConfig()
	if err == nil {
		a.configLoaded.Store(true)
		debug.FreeOSMemory()
	} else if !a.configLoaded.Load() {
		a.configErr.Store(&err)
	}
	return err
}

func (a *App) loadConfig() error {
	return a.loadConfigDir(a.stateDirPath())
}

func (a *App) loadConfigDir(dir string) error {
	a.configSaveMu.Lock()
	defer a.configSaveMu.Unlock()

	appPath := filepath.Join(dir, appConfigFileName)
	rulesPath := filepath.Join(dir, rulesFileName)
	subCacheDir := a.subCacheDirPath()

	// Decode into a copy and take it over only when all files are fine: a type error in the middle of a file
	// must not leave a reload half applied.
	next := *a.cfg()

	var (
		appFileExists   bool
		appDiskStamp    fileStamp
		rulesFileExists bool
		rulesDiskStamp  fileStamp
		groups          []*models.Group
		subscriptions   []*models.Subscription
	)

	if f, err := os.Open(appPath); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			a.savedState.hasApp = false
			return fmt.Errorf("failed to read config file: %w", err)
		}
	} else {
		appFileExists = true
		appStat, statErr := f.Stat()
		appHasher := sha256.New()
		br := bufio.NewReaderSize(io.TeeReader(f, appHasher), 64*1024)
		cfg := models.Config{App: &next}
		decErr := yaml.NewDecoder(br).Decode(&cfg)
		if decErr == nil || errors.Is(decErr, io.EOF) {
			_, _ = io.Copy(io.Discard, br)
		}
		_ = f.Close()
		if decErr != nil && !errors.Is(decErr, io.EOF) {
			a.savedState.hasApp = false
			return fmt.Errorf("failed to unmarshal config file: %w", decErr)
		}
		if !strings.HasPrefix(cfg.ConfigVersion, "0.") {
			a.savedState.hasApp = false
			return ErrConfigUnsupportedVersion
		}
		appHasher.Sum(appDiskStamp.hash[:0])
		if statErr == nil {
			appDiskStamp.size = appStat.Size()
			appDiskStamp.modTime = appStat.ModTime()
		}

		// TODO: Remove this align to milliseconds/seconds before release 1.0.0
		if next.DNSProxy.Timeout < time.Millisecond {
			next.DNSProxy.Timeout *= time.Millisecond
		}
		if next.Netfilter.IPSet.AdditionalTTL < time.Second {
			next.Netfilter.IPSet.AdditionalTTL *= time.Second
		}
	}

	if rf, err := os.Open(rulesPath); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			a.savedState.hasRules = false
			return fmt.Errorf("failed to read rules file: %w", err)
		}
	} else {
		rulesFileExists = true
		rulesStat, statErr := rf.Stat()
		rulesHasher := sha256.New()
		rbr := bufio.NewReaderSize(io.TeeReader(rf, rulesHasher), 64*1024)
		var rulesCfg models.RulesConfig
		decErr := yaml.NewDecoder(rbr).Decode(&rulesCfg)
		if decErr == nil || errors.Is(decErr, io.EOF) {
			_, _ = io.Copy(io.Discard, rbr)
		}
		_ = rf.Close()
		if decErr != nil && !errors.Is(decErr, io.EOF) {
			a.savedState.hasRules = false
			return fmt.Errorf("failed to unmarshal rules file: %w", decErr)
		}
		if !strings.HasPrefix(rulesCfg.ConfigVersion, "0.") {
			a.savedState.hasRules = false
			return ErrConfigUnsupportedVersion
		}
		rulesHasher.Sum(rulesDiskStamp.hash[:0])
		if statErr == nil {
			rulesDiskStamp.size = rulesStat.Size()
			rulesDiskStamp.modTime = rulesStat.ModTime()
		}

		if rulesCfg.Groups != nil {
			groups = *rulesCfg.Groups
		}
		if rulesCfg.Subscriptions != nil {
			subscriptions = *rulesCfg.Subscriptions
		}
	}

	loadedSubStamps := make(map[intID.ID]fileStamp, len(subscriptions))
	for _, sub := range subscriptions {
		if sub == nil {
			continue
		}
		cachePath := filepath.Join(subCacheDir, sub.ID.String()+subCacheExt)
		lastUpdate, bodyHash, cachedRules, rawHash, err := readSubscriptionCache(cachePath)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				log.Warn().Err(err).Str("subscription", sub.ID.String()).Str("path", cachePath).
					Msg("ignoring corrupted subscription cache; rules will be refetched")
			}
			continue
		}
		sub.LastUpdate = lastUpdate
		sub.BodyHash = bodyHash
		sub.Rules = cachedRules
		loadedSubStamps[sub.ID] = stampForPath(cachePath, rawHash)
	}

	a.stateMu.Lock()
	groups, subscriptions = repairConfig(groups, subscriptions)
	normalizeGroupColors(groups)

	if err := validateAppConfig(&next); err != nil {
		a.stateMu.Unlock()
		return err
	}
	if err := validateSubscriptions(subscriptions, nil); err != nil {
		a.stateMu.Unlock()
		return err
	}
	if err := validateGroups(groups, subscriptions); err != nil {
		a.stateMu.Unlock()
		return err
	}

	previousGroups, previousSubscriptions := a.groups, a.subscriptions
	a.groups, a.subscriptions = groups, subscriptions
	err := a.commitLocked(func() {
		a.groups, a.subscriptions = previousGroups, previousSubscriptions
	})
	if err != nil {
		a.stateMu.Unlock()
		return err
	}
	a.config.Store(&next)
	a.stateMu.Unlock()

	a.savedState = persistedConfigHashes{subs: loadedSubStamps}
	if appFileExists {
		a.savedState.hasApp = true
		a.savedState.app = appDiskStamp
	}
	if rulesFileExists {
		a.savedState.hasRules = true
		a.savedState.rules = rulesDiskStamp
	}
	return nil
}

func normalizeGroupColors(groups []*models.Group) {
	for _, group := range groups {
		if match, _ := colorRegExp.MatchString(group.Color); !match {
			group.Color = "#ffffff"
		} else {
			group.Color = strings.ToLower(group.Color)
		}
	}
}

// Имена в ядре ограничены: ipset — 31 символом, цепочка iptables — 28.
// Имя маршрута — префикс, ID (8 символов) и слот ("-0"), у ipset ещё
// семейство ("_4").
const (
	maxChainPrefixLen = 28 - 8 - 2
	maxIPSetPrefixLen = 31 - 8 - 2 - 2
)

// validateAppConfig проверяет настройки, от которых зависят имена в ядре.
// Пустой префикс опасен: по префиксу при старте удаляются оставшиеся с
// прошлого запуска цепочки и ipset'ы, и пустой совпал бы с чужими.
func validateAppConfig(c *models.AppConfig) error {
	chainPrefix, ipsetPrefix := c.Netfilter.IPTables.ChainPrefix, c.Netfilter.IPSet.TablePrefix
	// Сообщение указывает ключ в config.yaml: после обновления это первое,
	// что увидит пользователь с прежде допустимым длинным префиксом.
	const chainKey, ipsetKey = "app.netfilter.iptables.chainPrefix", "app.netfilter.ipset.tablePrefix"
	switch {
	case chainPrefix == "":
		return fmt.Errorf("%s must not be empty", chainKey)
	case len(chainPrefix) > maxChainPrefixLen:
		return fmt.Errorf("%s %q is longer than %d characters, shorten it", chainKey, chainPrefix, maxChainPrefixLen)
	case ipsetPrefix == "":
		return fmt.Errorf("%s must not be empty", ipsetKey)
	case len(ipsetPrefix) > maxIPSetPrefixLen:
		return fmt.Errorf("%s %q is longer than %d characters, shorten it", ipsetKey, ipsetPrefix, maxIPSetPrefixLen)
	}
	if skin := c.HTTPWeb.Skin; skin != "" && !validSkinName(skin) {
		return fmt.Errorf("app.httpWeb.skin %q must be a single directory name", skin)
	}
	switch c.DNSProxy.Mode {
	case "", models.DNSModeAuto, models.DNSModeNFQueue, models.DNSModeProxy:
	default:
		return fmt.Errorf("app.dnsProxy.mode %q is unknown, use %q, %q or %q",
			c.DNSProxy.Mode, models.DNSModeAuto, models.DNSModeNFQueue, models.DNSModeProxy)
	}
	if err := models.ValidateKeeneticPolicy(c.KeeneticPolicy); err != nil {
		return err
	}
	return validateFakeIP(c.DNSProxy.FakeIP)
}

func validSkinName(skin string) bool {
	return skin != "" && skin != "." && skin != ".." && !strings.ContainsAny(skin, `/\`+"\x00")
}

func validateFakeIP(c models.AppConfigFakeIP) error {
	switch c.Mode {
	case "", models.FakeIPModeAll, models.FakeIPModeRouted:
	default:
		return fmt.Errorf("app.dnsProxy.fakeIP.mode %q is unknown, use %q or %q", c.Mode, models.FakeIPModeAll, models.FakeIPModeRouted)
	}
	pools, err := parseFakeIPPool(c.Pool)
	if err != nil {
		return err
	}
	if c.Enabled && len(pools) == 0 {
		return errors.New("app.dnsProxy.fakeIP.pool must not be empty when fakeIP is enabled")
	}
	return nil
}

// parseFakeIPPool разбирает подсети пула. Пересекаться они не могут: один адрес достался бы двум доменам.
func parseFakeIPPool(pool []string) ([]netip.Prefix, error) {
	prefixes := make([]netip.Prefix, 0, len(pool))
	for _, s := range pool {
		prefix, err := netip.ParsePrefix(s)
		if err != nil {
			return nil, fmt.Errorf("app.dnsProxy.fakeIP.pool: %w", err)
		}
		prefix = prefix.Masked()
		if addr := prefix.Addr(); prefix.Bits() == 0 || addr.IsLoopback() || addr.IsMulticast() || addr.Is4In6() {
			return nil, fmt.Errorf("app.dnsProxy.fakeIP.pool: %s cannot be used", s)
		}
		for _, other := range prefixes {
			if prefix.Overlaps(other) {
				return nil, fmt.Errorf("app.dnsProxy.fakeIP.pool: %s overlaps %s", prefix, other)
			}
		}
		prefixes = append(prefixes, prefix)
	}
	return prefixes, nil
}

// repairConfig чинит в загруженном конфиге то, из-за чего не стоит
// отказываться от него целиком (обычно это следы правки руками): пустые
// записи, пустые или повторяющиеся ID правил и приоритеты вне границ. ID
// групп и подписок не чинятся — по ним именуются маршруты и адресуется API,
// так что их конфликт остаётся ошибкой загрузки.
func repairConfig(groups []*models.Group, subscriptions []*models.Subscription) ([]*models.Group, []*models.Subscription) {
	groups = slices.DeleteFunc(groups, func(group *models.Group) bool { return group == nil })
	for _, group := range groups {
		group.Rules = slices.DeleteFunc(group.Rules, func(rule *models.Rule) bool { return rule == nil })
		var fixed int
		group.Rules, fixed = intID.EnsureUnique(group.Rules,
			func(rule *models.Rule) intID.ID { return rule.ID },
			(*models.Rule).WithID)
		if fixed > 0 {
			log.Warn().Str("group", group.ID.String()).Int("rules", fixed).Msg("assigned new IDs to group rules with missing or duplicate IDs")
		}
		if err := models.ValidatePriority(group.Priority); err != nil {
			// Ноль — приоритет не задан: конфиг сохранён прежней версией.
			if group.Priority != 0 {
				log.Warn().Err(err).Str("group", group.ID.String()).Msg("group priority is reset to default")
			}
			group.Priority = models.DefaultGroupPriority
		}
	}

	subscriptions = slices.DeleteFunc(subscriptions, func(sub *models.Subscription) bool { return sub == nil })
	for _, sub := range subscriptions {
		sub.Rules = slices.DeleteFunc(sub.Rules, func(rule *models.SubscriptionRule) bool { return rule == nil })
		var fixed int
		if sub.Rules, fixed = subscriptionsPkg.EnsureUniqueRuleIDs(sub.Rules); fixed > 0 {
			log.Warn().Str("subscription", sub.ID.String()).Int("rules", fixed).Msg("assigned new IDs to subscription rules with missing or duplicate IDs")
		}
		sub.Rules = subscriptionsPkg.ApplyOverrides(sub.Rules, sub.Overrides)
		sub.Overrides = subscriptionsPkg.SyncOverrides(sub.Overrides, sub.Rules)
		if err := models.ValidatePriority(sub.Priority); err != nil {
			if sub.Priority != 0 {
				log.Warn().Err(err).Str("subscription", sub.ID.String()).Msg("subscription priority is reset to default")
			}
			sub.Priority = models.DefaultSubscriptionPriority
		}
	}
	return groups, subscriptions
}

func (a *App) SaveConfig() error {
	if !a.configLoaded.Load() {
		return fmt.Errorf("%w; fix it and reload before saving, so it is not overwritten", ErrConfigNotLoaded)
	}

	// Saves are serialized, so the last one to finish also holds the newest state: SaveConfig is called from
	// the API handlers and from the subscription updater at the same time.
	a.configSaveMu.Lock()
	defer a.configSaveMu.Unlock()

	// Настройки, группы и подписки снимаются вместе под одной блокировкой и неизменяемы,
	// поэтому запись на флеш идёт без удержания stateMu.
	a.stateMu.RLock()
	appCfg := a.cfg()
	groups := slices.Clone(a.groups)
	subs := slices.Clone(a.subscriptions)
	a.stateMu.RUnlock()

	return a.saveConfigDirLocked(a.stateDirPath(), appCfg, groups, subs)
}

func (a *App) saveConfigDirLocked(dir string, appCfg *models.AppConfig, groups []*models.Group, subs []*models.Subscription) error {
	if err := os.MkdirAll(dir, os.ModePerm); err != nil {
		return fmt.Errorf("failed to create config folder: %w", err)
	}

	appPath := filepath.Join(dir, appConfigFileName)
	rulesPath := filepath.Join(dir, rulesFileName)
	subCacheDir := a.subCacheDirPath()

	var appBuf bytes.Buffer
	if err := writeAppConfigYAML(&appBuf, constant.Version, appCfg); err != nil {
		return fmt.Errorf("failed to serialize config file: %w", err)
	}
	appHash := sha256.Sum256(appBuf.Bytes())

	rulesHasher := sha256.New()
	if err := writeRulesYAML(rulesHasher, constant.Version, groups, subs); err != nil {
		return fmt.Errorf("failed to serialize rules file: %w", err)
	}
	var rulesHash [32]byte
	rulesHasher.Sum(rulesHash[:0])

	syncStateDir := false
	if !matchesDiskStamp(appPath, appHash, a.savedState.app, a.savedState.hasApp) {
		if err := writeFileAtomicStreamOpt(appPath, 0600, false, func(w io.Writer) error {
			_, err := w.Write(appBuf.Bytes())
			return err
		}); err != nil {
			return fmt.Errorf("failed to write config file: %w", err)
		}
		a.savedState.app = stampForPath(appPath, appHash)
		a.savedState.hasApp = true
		syncStateDir = true
	}

	if !matchesDiskStamp(rulesPath, rulesHash, a.savedState.rules, a.savedState.hasRules) {
		if err := writeFileAtomicStreamOpt(rulesPath, 0600, false, func(w io.Writer) error {
			return writeRulesYAML(w, constant.Version, groups, subs)
		}); err != nil {
			return fmt.Errorf("failed to write rules file: %w", err)
		}
		a.savedState.rules = stampForPath(rulesPath, rulesHash)
		a.savedState.hasRules = true
		syncStateDir = true
	}

	if syncStateDir {
		syncDirBestEffort(dir)
	}

	if a.savedState.subs == nil {
		a.savedState.subs = make(map[intID.ID]fileStamp, len(subs))
	}
	activeFiles := make(map[string]struct{}, len(subs))
	activeIDs := make(map[intID.ID]struct{}, len(subs))
	for _, sub := range subs {
		if sub == nil || (len(sub.Rules) == 0 && sub.LastUpdate == 0) {
			continue
		}
		activeFiles[sub.ID.String()+subCacheExt] = struct{}{}
		activeIDs[sub.ID] = struct{}{}
	}

	syncCacheDir := false
	// Удаляем устаревшие файлы удалённых/сброшенных подписок и осиротевшие .tmp до записи новых,
	// чтобы освободить место в /tmp перед проверкой Statfs.
	if entries, err := os.ReadDir(subCacheDir); err == nil {
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			name := entry.Name()
			isStaleTmp := strings.HasSuffix(name, ".tmp")
			if !isStaleTmp && !strings.HasSuffix(name, subCacheExt) {
				continue
			}
			if _, keep := activeFiles[name]; !keep {
				if removeErr := os.Remove(filepath.Join(subCacheDir, name)); removeErr == nil {
					syncCacheDir = true
				}
			}
		}
	}
	for id := range a.savedState.subs {
		if _, keep := activeIDs[id]; !keep {
			delete(a.savedState.subs, id)
		}
	}

	cacheDirReady := false
	for _, sub := range subs {
		if sub == nil || (len(sub.Rules) == 0 && sub.LastUpdate == 0) {
			continue
		}
		name := sub.ID.String() + subCacheExt

		subHash, err := hashSubscriptionCache(sub)
		if err != nil {
			return fmt.Errorf("failed to hash subscription %s cache: %w", sub.ID, err)
		}
		cachePath := filepath.Join(subCacheDir, name)
		prevStamp, hasPrev := a.savedState.subs[sub.ID]
		if matchesDiskStamp(cachePath, subHash, prevStamp, hasPrev) {
			continue
		}

		if !cacheDirReady {
			if err := os.MkdirAll(subCacheDir, 0700); err != nil {
				return fmt.Errorf("failed to create subscription cache folder: %w", err)
			}
			cacheDirReady = true
		}
		written, err := writeSubscriptionCacheFile(subCacheDir, cachePath, sub)
		if err != nil {
			return fmt.Errorf("failed to write subscription %s cache: %w", sub.ID, err)
		}
		if written {
			a.savedState.subs[sub.ID] = stampForPath(cachePath, subHash)
			syncCacheDir = true
		} else {
			delete(a.savedState.subs, sub.ID)
		}
	}

	if syncCacheDir {
		syncDirBestEffort(subCacheDir)
	}
	return nil
}

func stampForPath(path string, hash [32]byte) fileStamp {
	stamp := fileStamp{hash: hash}
	if st, err := os.Stat(path); err == nil {
		stamp.size = st.Size()
		stamp.modTime = st.ModTime()
	}
	return stamp
}

func matchesDiskStamp(path string, hash [32]byte, stamp fileStamp, has bool) bool {
	if !has || stamp.hash != hash {
		return false
	}
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular() && st.Size() == stamp.size && st.ModTime().Equal(stamp.modTime)
}

// writeFileAtomicStream replaces path so that a crash or a power cut leaves either the old or the new file, not
// a truncated one: the data is flushed to disk before the rename, and the directory after it.
//
// Every call writes its own temporary file, so concurrent calls do not trip over each other.
func writeFileAtomicStream(path string, perm os.FileMode, write func(io.Writer) error) error {
	return writeFileAtomicStreamOpt(path, perm, true, write)
}

func writeFileAtomicStreamOpt(path string, perm os.FileMode, syncParent bool, write func(io.Writer) error) error {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return fmt.Errorf("failed to create temporary file: %w", err)
	}
	tmp := f.Name()
	err = f.Chmod(perm)
	if err == nil {
		err = write(f)
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("failed to write temporary file: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("failed to replace file: %w", err)
	}
	if syncParent {
		syncDirBestEffort(filepath.Dir(path))
	}
	return nil
}

// Best effort: not every filesystem lets a directory be synced.
func syncDirBestEffort(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
}
