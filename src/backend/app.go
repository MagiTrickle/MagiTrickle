package magitrickle

import (
	"errors"
	"fmt"
	"net"
	"slices"
	"sync"
	"sync/atomic"

	"magitrickle/app"
	"magitrickle/constant"
	"magitrickle/internal/dnsapply"
	"magitrickle/models"
	"magitrickle/utils/dnsMITMProxy"
	"magitrickle/utils/netfilterTools"
	"magitrickle/utils/recordsCache"

	"github.com/rs/zerolog/log"
)

var (
	ErrAlreadyRunning           = errors.New("already running")
	ErrGroupIDConflict          = errors.New("group id conflict")
	ErrRuleIDConflict           = errors.New("rule id conflict")
	ErrConfigUnsupportedVersion = errors.New("config unsupported version")
)

// App – основная структура ядра приложения
type App struct {
	enabled atomic.Bool
	locker  sync.RWMutex

	config models.AppConfig

	dnsMITM       *dnsMITMProxy.DNSMITMProxy
	nfHelper      *netfilterTools.Helper
	recordsCache  *recordsCache.Records
	dnsApplyQueue *dnsapply.Queue
	groups        []*Group
	dnsOverrider  *netfilterTools.PortRemap
}

// New создаёт новый экземпляр App
func New() *App {
	a := &App{
		config: constant.DefaultAppConfig,
	}
	if err := a.LoadConfig(); err != nil {
		log.Error().Err(err).Msg("failed to load config file")
	}
	return a
}

// Config возвращает конфигурацию
func (a *App) Config() models.AppConfig {
	a.locker.RLock()
	defer a.locker.RUnlock()
	return a.config
}

// Groups возвращает список групп
func (a *App) Groups() []app.Group {
	a.locker.RLock()
	defer a.locker.RUnlock()

	groups := make([]app.Group, len(a.groups))
	for i, g := range a.groups {
		groups[i] = g
	}
	return groups
}

func (a *App) groupSnapshot() []*Group {
	a.locker.RLock()
	defer a.locker.RUnlock()

	groups := make([]*Group, len(a.groups))
	copy(groups, a.groups)
	return groups
}

// ClearGroups отключает все группы и очищает список
func (a *App) ClearGroups() {
	a.locker.Lock()
	groups := make([]*Group, len(a.groups))
	copy(groups, a.groups)
	a.groups = a.groups[:0]
	a.locker.Unlock()

	for _, g := range groups {
		_ = g.Disable()
	}
}

// AddGroup добавляет новую группу
func (a *App) AddGroup(groupModel *models.Group) error {
	a.locker.Lock()
	for _, group := range a.groups {
		if groupModel.ID == group.ID {
			a.locker.Unlock()
			return ErrGroupIDConflict
		}
	}
	// Проверка уникальности rule.ID внутри группы.
	dup := make(map[[4]byte]struct{})
	for _, rule := range groupModel.Rules {
		if _, exists := dup[rule.ID]; exists {
			a.locker.Unlock()
			return ErrRuleIDConflict
		}
		dup[rule.ID] = struct{}{}
	}

	grp, err := NewGroup(groupModel, a)
	if err != nil {
		a.locker.Unlock()
		return fmt.Errorf("failed to create group: %w", err)
	}
	a.groups = append(a.groups, grp)
	a.locker.Unlock()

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
	a.locker.Lock()
	defer a.locker.Unlock()
	a.groups = append(a.groups[:idx], a.groups[idx+1:]...)
}

// ListInterfaces возвращает список сетевых интерфейсов, удовлетворяющих заданным критериям
func (a *App) ListInterfaces() ([]net.Interface, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("failed to get interfaces: %w", err)
	}

	if a.Config().ShowAllInterfaces {
		return interfaces, nil
	}

	var filteredInterfaces []net.Interface
	for _, iface := range interfaces {
		if iface.Flags&net.FlagPointToPoint == 0 || slices.Contains(constant.IgnoredInterfaces, iface.Name) {
			continue
		}
		filteredInterfaces = append(filteredInterfaces, iface)
	}
	return filteredInterfaces, nil
}

// DnsOverrider возвращает dnsOverrider
func (a *App) DnsOverrider() *netfilterTools.PortRemap {
	a.locker.RLock()
	defer a.locker.RUnlock()
	return a.dnsOverrider
}
