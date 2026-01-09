package types

type AuthCheckRes struct {
	OK   bool   `json:"ok"`
	User string `json:"user"`
}
