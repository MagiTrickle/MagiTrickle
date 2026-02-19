package magitrickle

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"magitrickle/config"
	"magitrickle/constant"
	"magitrickle/models"

	"github.com/dlclark/regexp2"
	"gopkg.in/yaml.v3"
)

var colorRegExp = regexp2.MustCompile(`^#[0-9a-f]{6}$`, regexp2.IgnoreCase)

const cfgFolderLocation = constant.AppStateDir
const cfgFileLocation = cfgFolderLocation + "/config.yaml"

func (a *App) LoadConfig() error {
	cfgFile, err := os.ReadFile(cfgFileLocation)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("failed to read config file: %w", err)
	}
	cfg := config.Config{}
	err = yaml.Unmarshal(cfgFile, &cfg)
	if err != nil {
		return fmt.Errorf("failed to unmarshal config file: %w", err)
	}
	err = a.ImportConfig(cfg)
	if err != nil {
		return fmt.Errorf("failed to import config file: %w", err)
	}
	return nil
}

func (a *App) SaveConfig() error {
	out, err := yaml.Marshal(a.ExportConfig())
	if err != nil {
		return fmt.Errorf("failed to marshal config file: %w", err)
	}
	if err := os.MkdirAll(cfgFolderLocation, os.ModePerm); err != nil {
		return fmt.Errorf("failed to create config folder: %w", err)
	}
	if err := os.WriteFile(cfgFileLocation, out, 0600); err != nil {
		return fmt.Errorf("failed to write config file: %w", err)
	}
	return nil
}

func (a *App) ImportConfig(cfg config.Config) error {
	if !strings.HasPrefix(cfg.ConfigVersion, "0.1.") {
		return ErrConfigUnsupportedVersion
	}

	a.locker.Lock()
	if cfg.App != nil {
		if cfg.App.HTTPWeb != nil {
			if cfg.App.HTTPWeb.Enabled != nil {
				a.config.HTTPWeb.Enabled = *cfg.App.HTTPWeb.Enabled
			}
			if cfg.App.HTTPWeb.Host != nil {
				if cfg.App.HTTPWeb.Host.Address != nil {
					a.config.HTTPWeb.Host.Address = *cfg.App.HTTPWeb.Host.Address
				}
				if cfg.App.HTTPWeb.Host.Port != nil {
					a.config.HTTPWeb.Host.Port = *cfg.App.HTTPWeb.Host.Port
				}
			}
			if cfg.App.HTTPWeb.Skin != nil {
				a.config.HTTPWeb.Skin = *cfg.App.HTTPWeb.Skin
			}
		}

		if cfg.App.HTTPWeb != nil && cfg.App.HTTPWeb.Auth != nil {
			if cfg.App.HTTPWeb.Auth.Enabled != nil {
				a.config.HTTPWeb.Auth.Enabled = *cfg.App.HTTPWeb.Auth.Enabled
			}
		}

		if cfg.App.DNSProxy != nil {
			if cfg.App.DNSProxy.Upstream != nil {
				if cfg.App.DNSProxy.Upstream.Address != nil {
					a.config.DNSProxy.Upstream.Address = *cfg.App.DNSProxy.Upstream.Address
				}
				if cfg.App.DNSProxy.Upstream.Port != nil {
					a.config.DNSProxy.Upstream.Port = *cfg.App.DNSProxy.Upstream.Port
				}
			}
			if cfg.App.DNSProxy.Host != nil {
				if cfg.App.DNSProxy.Host.Address != nil {
					a.config.DNSProxy.Host.Address = *cfg.App.DNSProxy.Host.Address
				}
				if cfg.App.DNSProxy.Host.Port != nil {
					a.config.DNSProxy.Host.Port = *cfg.App.DNSProxy.Host.Port
				}
			}
			if cfg.App.DNSProxy.DisableRemap53 != nil {
				a.config.DNSProxy.DisableRemap53 = *cfg.App.DNSProxy.DisableRemap53
			}
			if cfg.App.DNSProxy.DisableFakePTR != nil {
				a.config.DNSProxy.DisableFakePTR = *cfg.App.DNSProxy.DisableFakePTR
			}
			if cfg.App.DNSProxy.DisableDropAAAA != nil {
				a.config.DNSProxy.DisableDropAAAA = *cfg.App.DNSProxy.DisableDropAAAA
			}
			if cfg.App.DNSProxy.MaxIdleConns != nil {
				a.config.DNSProxy.MaxIdleConns = *cfg.App.DNSProxy.MaxIdleConns
			}
			if cfg.App.DNSProxy.MaxConcurrent != nil {
				a.config.DNSProxy.MaxConcurrent = *cfg.App.DNSProxy.MaxConcurrent
			}
			if cfg.App.DNSProxy.Timeout != nil {
				a.config.DNSProxy.Timeout = time.Duration(*cfg.App.DNSProxy.Timeout) * time.Millisecond
			}
			if cfg.App.DNSProxy.ApplyQueueSize != nil {
				a.config.DNSProxy.ApplyQueueSize = *cfg.App.DNSProxy.ApplyQueueSize
			}
			if cfg.App.DNSProxy.ApplyFlushMs != nil {
				a.config.DNSProxy.ApplyFlushDelay = time.Duration(*cfg.App.DNSProxy.ApplyFlushMs) * time.Millisecond
			}
		}

		if cfg.App.Netfilter != nil {
			if cfg.App.Netfilter.IPTables != nil {
				if cfg.App.Netfilter.IPTables.ChainPrefix != nil {
					a.config.Netfilter.IPTables.ChainPrefix = *cfg.App.Netfilter.IPTables.ChainPrefix
				}
			}
			if cfg.App.Netfilter.IPSet != nil {
				if cfg.App.Netfilter.IPSet.TablePrefix != nil {
					a.config.Netfilter.IPSet.TablePrefix = *cfg.App.Netfilter.IPSet.TablePrefix
				}
				if cfg.App.Netfilter.IPSet.AdditionalTTL != nil {
					a.config.Netfilter.IPSet.AdditionalTTL = *cfg.App.Netfilter.IPSet.AdditionalTTL
				}
				if cfg.App.Netfilter.IPSet.MaxDynamicTTLSeconds != nil {
					a.config.Netfilter.IPSet.MaxDynamicTTLSeconds = *cfg.App.Netfilter.IPSet.MaxDynamicTTLSeconds
				}
			}
			if cfg.App.Netfilter.DisableIPv4 != nil {
				a.config.Netfilter.DisableIPv4 = *cfg.App.Netfilter.DisableIPv4
			}
			if cfg.App.Netfilter.DisableIPv6 != nil {
				a.config.Netfilter.DisableIPv6 = *cfg.App.Netfilter.DisableIPv6
			}
			if cfg.App.Netfilter.StartMarkTableIndex != nil {
				a.config.Netfilter.StartMarkTableIndex = *cfg.App.Netfilter.StartMarkTableIndex
			}
		}

		if cfg.App.Cache != nil {
			if cfg.App.Cache.MaxDomains != nil {
				a.config.Cache.MaxDomains = *cfg.App.Cache.MaxDomains
			}
			if cfg.App.Cache.MaxAddressesPerDomain != nil {
				a.config.Cache.MaxAddressesPerDomain = *cfg.App.Cache.MaxAddressesPerDomain
			}
			if cfg.App.Cache.MaxAliasDepth != nil {
				a.config.Cache.MaxAliasDepth = *cfg.App.Cache.MaxAliasDepth
			}
		}

		if cfg.App.Link != nil {
			a.config.Link = *cfg.App.Link
		}

		if cfg.App.ShowAllInterfaces != nil {
			a.config.ShowAllInterfaces = *cfg.App.ShowAllInterfaces
		}

		if cfg.App.LogLevel != nil {
			a.config.LogLevel = *cfg.App.LogLevel
		}
	}
	a.locker.Unlock()

	if cfg.Groups != nil {
		// отключаем старые группы и очищаем срез
		a.ClearGroups()

		// импортируем новые группы
		for _, group := range *cfg.Groups {
			rules := make([]*models.Rule, len(group.Rules))
			for idx, rule := range group.Rules {
				rules[idx] = &models.Rule{
					ID:     rule.ID,
					Name:   rule.Name,
					Type:   rule.Type,
					Rule:   rule.Rule,
					Enable: rule.Enable,
				}
			}
			if match, _ := colorRegExp.MatchString(group.Color); !match {
				group.Color = "#ffffff"
			} else {
				group.Color = strings.ToLower(group.Color)
			}
			enable := true
			if group.Enable != nil {
				enable = *group.Enable
			}
			err := a.AddGroup(&models.Group{
				ID:        group.ID,
				Name:      group.Name,
				Color:     group.Color,
				Interface: group.Interface,
				Enable:    enable,
				Rules:     rules,
			})
			if err != nil {
				return err
			}
		}
	}

	return nil
}

func (a *App) ExportConfig() config.Config {
	a.locker.RLock()
	appCfg := a.config
	a.locker.RUnlock()

	groupSnapshot := a.groupSnapshot()
	groups := make([]config.Group, len(groupSnapshot))
	for idx, group := range groupSnapshot {
		model := group.Model()
		groupCfg := config.Group{
			ID:        model.ID,
			Name:      model.Name,
			Color:     model.Color,
			Interface: model.Interface,
			Enable:    &model.Enable,
			Rules:     make([]config.Rule, len(model.Rules)),
		}
		for idx, rule := range model.Rules {
			groupCfg.Rules[idx] = config.Rule{
				ID:     rule.ID,
				Name:   rule.Name,
				Type:   rule.Type,
				Rule:   rule.Rule,
				Enable: rule.Enable,
			}
		}
		groups[idx] = groupCfg
	}

	return config.Config{
		ConfigVersion: "0.1.3",
		App: &config.App{
			HTTPWeb: &config.HTTPWeb{
				Enabled: &appCfg.HTTPWeb.Enabled,
				Auth: &config.Auth{
					Enabled: &appCfg.HTTPWeb.Auth.Enabled,
				},
				Host: &config.HTTPWebServer{
					Address: &appCfg.HTTPWeb.Host.Address,
					Port:    &appCfg.HTTPWeb.Host.Port,
				},
				Skin: &appCfg.HTTPWeb.Skin,
			},
			DNSProxy: &config.DNSProxy{
				Host: &config.DNSProxyServer{
					Address: &appCfg.DNSProxy.Host.Address,
					Port:    &appCfg.DNSProxy.Host.Port,
				},
				Upstream: &config.DNSProxyServer{
					Address: &appCfg.DNSProxy.Upstream.Address,
					Port:    &appCfg.DNSProxy.Upstream.Port,
				},
				DisableRemap53:  &appCfg.DNSProxy.DisableRemap53,
				DisableFakePTR:  &appCfg.DNSProxy.DisableFakePTR,
				DisableDropAAAA: &appCfg.DNSProxy.DisableDropAAAA,
				MaxIdleConns:    &appCfg.DNSProxy.MaxIdleConns,
				MaxConcurrent:   &appCfg.DNSProxy.MaxConcurrent,
				Timeout:         func(u uint) *uint { return &u }(uint(appCfg.DNSProxy.Timeout.Milliseconds())),
				ApplyQueueSize:  &appCfg.DNSProxy.ApplyQueueSize,
				ApplyFlushMs:    func(u uint) *uint { return &u }(uint(appCfg.DNSProxy.ApplyFlushDelay.Milliseconds())),
			},
			Netfilter: &config.Netfilter{
				IPTables: &config.IPTables{
					ChainPrefix: &appCfg.Netfilter.IPTables.ChainPrefix,
				},
				IPSet: &config.IPSet{
					TablePrefix:          &appCfg.Netfilter.IPSet.TablePrefix,
					AdditionalTTL:        &appCfg.Netfilter.IPSet.AdditionalTTL,
					MaxDynamicTTLSeconds: &appCfg.Netfilter.IPSet.MaxDynamicTTLSeconds,
				},
				DisableIPv4:         &appCfg.Netfilter.DisableIPv4,
				DisableIPv6:         &appCfg.Netfilter.DisableIPv6,
				StartMarkTableIndex: &appCfg.Netfilter.StartMarkTableIndex,
			},
			Cache: &config.Cache{
				MaxDomains:            &appCfg.Cache.MaxDomains,
				MaxAddressesPerDomain: &appCfg.Cache.MaxAddressesPerDomain,
				MaxAliasDepth:         &appCfg.Cache.MaxAliasDepth,
			},
			Link:              &appCfg.Link,
			ShowAllInterfaces: &appCfg.ShowAllInterfaces,
			LogLevel:          &appCfg.LogLevel,
		},
		Groups: &groups,
	}
}
