//go:build !unix

package updater

import (
	"net/http"

	"magitrickle/constant"
)

type Manager struct{}

func New() *Manager { return &Manager{} }

func (m *Manager) Info() Info {
	return Info{
		InstalledVersion:  constant.Version,
		InstalledRevision: installedRevision(),
		CanInstall:        false,
		Reason:            "Unsupported build target",
	}
}

func (m *Manager) Status() (Status, error) {
	return Status{Stage: "idle"}, nil
}

func (m *Manager) StartInstall(_ InstallRequest, _ func() error) (Status, int, string) {
	return Status{}, http.StatusForbidden, "Unsupported build target"
}

func (m *Manager) CleanupStale() {}

func (m *Manager) Shutdown() {}
