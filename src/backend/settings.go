package magitrickle

import (
	"errors"
	"fmt"
	"slices"

	"magitrickle/models"

	"github.com/vishvananda/netlink"
)

func (a *App) Settings() models.Settings {
	a.stateMu.RLock()
	defer a.stateMu.RUnlock()
	return models.Settings{InterfacePriorities: append([]string{}, a.config.InterfacePriorities...)}
}

func (a *App) UpdateSettings(settings models.Settings) error {
	if err := models.ValidateInterfacePriorities(settings.InterfacePriorities); err != nil {
		return err
	}
	a.settingsMu.Lock()
	defer a.settingsMu.Unlock()
	a.stateMu.Lock()
	previous := a.config.InterfacePriorities
	a.config.InterfacePriorities = slices.Clone(settings.InterfacePriorities)
	a.stateMu.Unlock()
	if err := a.SaveConfig(); err != nil {
		a.stateMu.Lock()
		a.config.InterfacePriorities = previous
		a.stateMu.Unlock()
		return err
	}
	if a.nfHelper == nil {
		return nil
	}
	a.nfHelper.SetInterfacePriorities(settings.InterfacePriorities)
	var errs []error
	for _, group := range a.ruleSetSnapshot() {
		errs = append(errs, group.LinkUpHook(netlink.LinkUpdate{}))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("settings saved, but applying interface priorities failed: %w", err)
	}
	return nil
}
