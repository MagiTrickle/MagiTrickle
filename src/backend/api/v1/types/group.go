package types

import (
	"magitrickle/utils/intID"
)

type GroupsReq struct {
	Groups *[]GroupReq `json:"groups"`
}

type GroupsRes struct {
	Groups *[]GroupRes `json:"groups,omitempty"`
}

type GroupReq struct {
	ID        *intID.ID `json:"id" example:"0a1b2c3d" swaggertype:"string"`
	Name      string    `json:"name" example:"Routing"`
	Color     string    `json:"color" example:"#ffffff"`
	Interface string    `json:"interface" example:"nwg0"`
	Enable    *bool     `json:"enable" example:"true" TODO:"Make required after 1.0.0"`
	// Priority — чем больше число, тем важнее группа; не задан — 300 у новой группы, прежний у существующей.
	Priority *uint16 `json:"priority" example:"300" minimum:"1" maximum:"999"`
	RulesReq
}

type GroupRes struct {
	ID        intID.ID `json:"id" example:"0a1b2c3d" swaggertype:"string"`
	Name      string   `json:"name" example:"Routing"`
	Color     string   `json:"color" example:"#ffffff"`
	Interface string   `json:"interface" example:"nwg0"`
	Enable    bool     `json:"enable" example:"true"`
	Priority  uint16   `json:"priority" example:"300"`
	RulesRes
}
