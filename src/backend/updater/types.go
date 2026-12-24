package updater

type Info struct {
	InstalledVersion  string `json:"installed_version"`
	InstalledRevision uint32 `json:"installed_revision"`
	AssetSuffix       string `json:"asset_suffix"`
	CanInstall        bool   `json:"can_install"`
	Reason            string `json:"reason"`
}

type Status struct {
	Stage          string `json:"stage"`
	External       bool   `json:"external,omitempty"`
	JobID          string `json:"job_id,omitempty"`
	Tag            string `json:"tag,omitempty"`
	TargetVersion  string `json:"target_version,omitempty"`
	TargetRevision uint32 `json:"target_revision,omitempty"`
	Error          string `json:"error,omitempty"`
}

type InstallRequest struct {
	Tag       string `json:"tag"`
	ReleaseID int64  `json:"release_id"`
	Preview   *bool  `json:"preview"`
}
