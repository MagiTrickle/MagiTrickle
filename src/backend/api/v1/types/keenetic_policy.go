package types

type KeeneticPolicyItem struct {
	ID        string `json:"id" example:"Policy0"`
	Name      string `json:"name" example:"VPN"`
	Available bool   `json:"available" example:"true"`
}

type KeeneticPoliciesRes struct {
	Policies []KeeneticPolicyItem `json:"policies"`
}

type KeeneticClientsRes struct {
	Clients map[string]string `json:"clients"`
}

type KeeneticPolicySettings struct {
	Enabled  bool   `json:"enabled" example:"true"`
	PolicyID string `json:"policy_id" example:"Policy0"`
	Mode     string `json:"mode" example:"include"`
}

type KeeneticPolicyRuntime struct {
	State  string `json:"state" example:"ready"`
	Reason string `json:"reason,omitempty" example:"POLICY_NOT_FOUND"`
}

type KeeneticPolicyStatusRes struct {
	Settings KeeneticPolicySettings `json:"settings"`
	Runtime  KeeneticPolicyRuntime  `json:"runtime"`
}

type KeeneticPolicyReq struct {
	Enabled  *bool   `json:"enabled"`
	PolicyID *string `json:"policy_id"`
	Mode     *string `json:"mode"`
}

type KeeneticPolicyErrorRes struct {
	Code  string `json:"code" example:"KEENETIC_RCI_UNAVAILABLE"`
	Error string `json:"error" example:"Cannot read Keenetic policies through the local RCI API"`
}

type KeeneticPolicyApplyErrorRes struct {
	Code     string                 `json:"code" example:"PERSISTENCE_FAILED"`
	Applied  bool                   `json:"applied" example:"true"`
	Error    string                 `json:"error"`
	Settings KeeneticPolicySettings `json:"settings"`
	Runtime  KeeneticPolicyRuntime  `json:"runtime"`
}

type KeeneticRCITokenRes struct {
	Configured bool `json:"configured" example:"true"`
}

type KeeneticRCITokenReq struct {
	Token *string `json:"token"`
}
