package magitrickle

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"magitrickle/constant"
	"magitrickle/models"
	"magitrickle/utils/intID"

	"github.com/rs/zerolog/log"
	"go.yaml.in/yaml/v2"
)

const legacyBackupFileName = appConfigFileName + ".bak"

// legacyMonolithicConfig описывает старый единый config.yaml (до разделения на
// config.yaml + rules.yaml + tmp/subscriptions/*.bin). Используется только при
// одноразовой миграции на старте.
type legacyMonolithicConfig struct {
	ConfigVersion string           `yaml:"configVersion"`
	App           *models.AppConfig `yaml:"app"`
	Groups        *[]*models.Group `yaml:"groups"`
	Subscriptions *[]*legacySubYAML `yaml:"subscriptions"`
}

type legacySubYAML struct {
	ID             intID.ID                      `yaml:"id"`
	Name           string                        `yaml:"name"`
	Interface      string                        `yaml:"interface"`
	FetchInterface string                        `yaml:"fetch_interface,omitempty"`
	Enable         bool                          `yaml:"enable"`
	Priority       int                           `yaml:"priority"`
	URL            string                        `yaml:"url"`
	Interval       uint32                        `yaml:"interval"`
	LastUpdate     uint32                        `yaml:"last_update"`
	Overrides      []models.SubscriptionOverride `yaml:"overrides,omitempty"`
	Rules          []*models.SubscriptionRule    `yaml:"rules"`
}

// migrateLegacyConfigIfNeeded проверяет на старте, остался ли в dir старый монолитный
// config.yaml (с секциями groups или subscriptions). Если да — валидирует его, сохраняет
// исходный файл в config.yaml.bak, записывает rules.yaml и кэши подписок в
// tmp/subscriptions/*.bin и последним шагом атомарно заменяет config.yaml на файл
// только с флагами приложения.
func (a *App) migrateLegacyConfigIfNeeded(dir string) error {
	appPath := filepath.Join(dir, appConfigFileName)
	f, err := os.Open(appPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("failed to read config file: %w", err)
	}

	next := *a.cfg()
	cfg := legacyMonolithicConfig{App: &next}
	decErr := yaml.NewDecoder(bufio.NewReaderSize(f, 64*1024)).Decode(&cfg)
	_ = f.Close()
	if decErr != nil && !errors.Is(decErr, io.EOF) {
		return fmt.Errorf("failed to unmarshal config file: %w", decErr)
	}
	if !strings.HasPrefix(cfg.ConfigVersion, "0.") {
		return ErrConfigUnsupportedVersion
	}
	if cfg.Groups == nil && cfg.Subscriptions == nil {
		return nil
	}

	// TODO: Remove this align to milliseconds/seconds before release 1.0.0
	if next.DNSProxy.Timeout < time.Millisecond {
		next.DNSProxy.Timeout *= time.Millisecond
	}
	if next.Netfilter.IPSet.AdditionalTTL < time.Second {
		next.Netfilter.IPSet.AdditionalTTL *= time.Second
	}

	var groups []*models.Group
	if cfg.Groups != nil {
		groups = *cfg.Groups
	}
	var subs []*models.Subscription
	if cfg.Subscriptions != nil {
		subs = make([]*models.Subscription, 0, len(*cfg.Subscriptions))
		for _, ls := range *cfg.Subscriptions {
			if ls == nil {
				continue
			}
			subs = append(subs, &models.Subscription{
				ID:             ls.ID,
				Name:           ls.Name,
				Interface:      ls.Interface,
				FetchInterface: ls.FetchInterface,
				Enable:         ls.Enable,
				Priority:       ls.Priority,
				URL:            ls.URL,
				Interval:       ls.Interval,
				LastUpdate:     ls.LastUpdate,
				Overrides:      ls.Overrides,
				Rules:          ls.Rules,
			})
		}
	}

	groups, subs = repairConfig(groups, subs)
	normalizeGroupColors(groups)

	if err := validateAppConfig(&next); err != nil {
		return err
	}
	if err := validateSubscriptions(subs, nil); err != nil {
		return err
	}
	if err := validateGroups(groups, subs); err != nil {
		return err
	}

	cfgVersion := cfg.ConfigVersion
	if strings.HasPrefix(constant.Version, "0.") {
		cfgVersion = constant.Version
	}

	var appBuf bytes.Buffer
	if err := writeAppConfigYAML(&appBuf, cfgVersion, &next); err != nil {
		return fmt.Errorf("failed to serialize migrated config file: %w", err)
	}

	// 1. Сначала сохраняем потоково нетронутый бэкап исходного монолитного config.yaml.
	backupPath := filepath.Join(dir, legacyBackupFileName)
	if err := copyFileAtomic(appPath, backupPath, 0600); err != nil {
		return fmt.Errorf("failed to write legacy config backup: %w", err)
	}

	// 2. Пишем rules.yaml и сжатые кэши подписок до замены config.yaml:
	// при обрыве питания до шага 3 старый config.yaml останется целым и миграция повторится.
	rulesPath := filepath.Join(dir, rulesFileName)
	if err := writeFileAtomicStreamOpt(rulesPath, 0600, false, func(w io.Writer) error {
		return writeRulesYAML(w, cfgVersion, groups, subs)
	}); err != nil {
		return fmt.Errorf("failed to write migrated rules file: %w", err)
	}

	subCacheDir := a.subCacheDirPath()
	cacheDirReady := false
	syncCacheDir := false
	for _, sub := range subs {
		if len(sub.Rules) == 0 && sub.LastUpdate == 0 {
			continue
		}
		if !cacheDirReady {
			if err := os.MkdirAll(subCacheDir, 0700); err != nil {
				return fmt.Errorf("failed to create subscription cache folder: %w", err)
			}
			cacheDirReady = true
		}
		cachePath := filepath.Join(subCacheDir, sub.ID.String()+subCacheExt)
		written, err := writeSubscriptionCacheFile(subCacheDir, cachePath, sub)
		if err != nil {
			return fmt.Errorf("failed to write migrated subscription %s cache: %w", sub.ID, err)
		}
		if written {
			syncCacheDir = true
		}
	}
	if syncCacheDir {
		syncDirBestEffort(subCacheDir)
	}

	// 3. Точка коммита миграции: заменяем config.yaml на новый файл без groups/subscriptions.
	if err := writeFileAtomicStreamOpt(appPath, 0600, false, func(w io.Writer) error {
		_, err := w.Write(appBuf.Bytes())
		return err
	}); err != nil {
		return fmt.Errorf("failed to replace migrated config file: %w", err)
	}
	syncDirBestEffort(dir)

	log.Info().
		Str("backup", backupPath).
		Int("groups", len(groups)).
		Int("subscriptions", len(subs)).
		Msg("migrated legacy config.yaml to split config")
	return nil
}

func copyFileAtomic(src, dst string, perm os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	return writeFileAtomicStream(dst, perm, func(w io.Writer) error {
		_, err := io.Copy(w, in)
		return err
	})
}
