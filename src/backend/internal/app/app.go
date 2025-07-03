package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"sync/atomic"

	"magitrickle/constant"
	dnsMitmProxy "magitrickle/dns-mitm-proxy"
	"magitrickle/models"
	netfilterHelper "magitrickle/netfilter-helper"
	"magitrickle/records"

	"github.com/rs/zerolog/log"
)

var (
	ErrAlreadyRunning           = errors.New("already running")
	ErrGroupIDConflict          = errors.New("group id conflict")
	ErrRuleIDConflict           = errors.New("rule id conflict")
	ErrConfigUnsupportedVersion = errors.New("config unsupported version")
)

var defaultAppConfig = models.App{
	DNSProxy: models.DNSProxy{
		Host:            models.DNSProxyServer{Address: "[::]", Port: 3553},
		Upstream:        models.DNSProxyServer{Address: "127.0.0.1", Port: 53},
		DisableRemap53:  false,
		DisableFakePTR:  false,
		DisableDropAAAA: false,
	},
	HTTPWeb: models.HTTPWeb{
		Enabled: true,
		Host: models.HTTPWebServer{
			Address: "[::]",
			Port:    8080,
		},
		Skin: "default",
	},
	Netfilter: models.Netfilter{
		IPTables: models.IPTables{
			ChainPrefix: "MT_",
		},
		IPSet: models.IPSet{
			TablePrefix:   "mt_",
			AdditionalTTL: 3600,
		},
		DisableIPv4:         false,
		DisableIPv6:         false,
		StartMarkTableIndex: 0x4D616769, // Magi
	},
	Link:              []string{"br0"},
	ShowAllInterfaces: false,
	LogLevel:          "info",
}

// App – основная структура ядра приложения
type App struct {
	config   models.App
	dnsMITM  *dnsMitmProxy.DNSMITMProxy
	nfHelper *netfilterHelper.NetfilterHelper
	records  *records.Records
	groups   []*Group
	// TODO: доделать
	enabled      atomic.Bool
	dnsOverrider *netfilterHelper.PortRemap
}

// New создаёт новый экземпляр App
func New() *App {
	a := &App{
		config: defaultAppConfig,
	}
	if err := a.LoadConfig(); err != nil {
		log.Error().Err(err).Msg("failed to load config file")
	}
	return a
}

// Config возвращает конфигурацию
func (a *App) Config() models.App {
	return a.config
}

// Groups возвращает список групп
func (a *App) Groups() []*Group {
	return a.groups
}

// ClearGroups отключает все группы и очищает список
func (a *App) ClearGroups() {
	for _, g := range a.groups {
		_ = g.Disable()
	}
	a.groups = a.groups[:0]
}

// AddGroup добавляет новую группу
func (a *App) AddGroup(groupModel *models.Group) error {
	for _, group := range a.groups {
		if groupModel.ID == group.ID {
			return ErrGroupIDConflict
		}
	}
	// Проверка уникальности rule.ID внутри группы.
	dup := make(map[[4]byte]struct{})
	for _, rule := range groupModel.Rules {
		if _, exists := dup[rule.ID]; exists {
			return ErrRuleIDConflict
		}
		dup[rule.ID] = struct{}{}
	}

	grp, err := NewGroup(groupModel, a)
	if err != nil {
		return fmt.Errorf("failed to create group: %w", err)
	}
	a.groups = append(a.groups, grp)

	log.Info().
		Str("id", grp.ID.String()).
		Str("name", grp.Name).
		Msg("added group")

	// если приложение уже запущено – включаем группу и выполняем синхронизацию
	if a.enabled.Load() {
		if err = grp.Enable(); err != nil {
			return fmt.Errorf("failed to enable group: %w", err)
		}
		if err = grp.Sync(); err != nil {
			return fmt.Errorf("failed to sync group: %w", err)
		}
	}
	return nil
}

// RemoveGroupByIndex удаляет группу по индексу
func (a *App) RemoveGroupByIndex(idx int) {
	a.groups = append(a.groups[:idx], a.groups[idx+1:]...)
}

// keeneticNames запрашивает у NDMS RCI соответствие <system-name → friendly-name>
func keeneticNames() (map[string]string, error) {
	const rciBase = "http://127.0.0.1:79"
	client := &http.Client{}

	// 1. получаем список интерфейсов
	resp, err := client.Get(rciBase + "/rci/show/interface")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var list map[string]json.RawMessage
	if err = json.NewDecoder(resp.Body).Decode(&list); err != nil {
		return nil, fmt.Errorf("decode interface list: %w", err)
	}

	result := make(map[string]string, len(list))

	for id, raw := range list {
		var meta struct {
			Description   string `json:"description"`
			InterfaceName string `json:"interface-name"`
		}
		_ = json.Unmarshal(raw, &meta)

		url := fmt.Sprintf("%s/rci/show/interface/system-name?name=%s",
			rciBase, url.QueryEscape(id))

		r2, err := client.Get(url)
		if err != nil || r2.StatusCode != http.StatusOK {
			if r2 != nil {
				r2.Body.Close()
			}
			continue
		}
		body, _ := io.ReadAll(r2.Body)
		r2.Body.Close()

		var sysName string
		if err = json.Unmarshal(body, &sysName); err != nil || sysName == "" {
			continue
		}

		friendly := meta.Description
		if friendly == "" {
			friendly = meta.InterfaceName
		}
		if friendly == "" {
			friendly = id
		}
		result[sysName] = friendly
	}
	return result, nil
}

// ListInterfaces возвращает список сетевых интерфейсов. Если удаётся обратиться к RCI Keenetic — заменяем системные имена на дружественные.
func (a *App) ListInterfaces() ([]net.Interface, map[string]string, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to get interfaces: %w", err)
	}

	friendlyNames := map[string]string{}
	if m, err := keeneticNames(); err == nil {
		friendlyNames = m
	}

	if !a.config.ShowAllInterfaces {
		var tmp []net.Interface
		for _, iface := range interfaces {
			if iface.Flags&net.FlagPointToPoint == 0 ||
				slices.Contains(constant.IgnoredInterfaces, iface.Name) {
				continue
			}
			tmp = append(tmp, iface)
		}
		interfaces = tmp
	}

	return interfaces, friendlyNames, nil
}

// DnsOverrider возвращает dnsOverrider
func (a *App) DnsOverrider() *netfilterHelper.PortRemap {
	return a.dnsOverrider
}
