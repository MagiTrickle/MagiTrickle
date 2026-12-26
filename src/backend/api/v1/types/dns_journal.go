package types

type DNSCaptureReq struct {
	Enabled bool `json:"enabled" binding:"required" example:"true"`
}

type DNSCaptureRes struct {
	Enabled bool `json:"enabled" example:"false"`
	// Capacity — предел количества записей из app.dnsJournal.size. 0 запрещает запись.
	Capacity int `json:"capacity" example:"1000"`
	// Cleared присутствует только в ответе на DELETE.
	Cleared bool `json:"cleared,omitempty" example:"true"`
}

type DNSJournalHelloRes struct {
	Enabled bool `json:"enabled" example:"false"`
	// Size — сколько последних записей хранит сервер.
	Size int `json:"size" example:"1000"`
	// Resumed — поток продолжает переданный Last-Event-ID; иначе клиенту
	// стоит забыть прежние записи: история сброшена.
	Resumed bool `json:"resumed" example:"true"`
}

type DNSJournalEntryRes struct {
	ID          uint64                `json:"id" example:"42"`
	Time        int64                 `json:"time" example:"1764672000000"`
	Client      string                `json:"client" example:"192.168.1.10:53124"`
	Network     string                `json:"network" example:"udp"`
	Name        string                `json:"name" example:"www.google.com"`
	Type        string                `json:"type" example:"A"`
	Rcode       string                `json:"rcode" example:"NOERROR"`
	Answers     []DNSJournalAnswerRes `json:"answers"`
	DroppedAAAA bool                  `json:"droppedAAAA,omitempty"`
	// Matches — совпавшие наборы в порядке применения: действует последний.
	Matches []DNSJournalMatchRes `json:"matches"`
}

type DNSJournalAnswerRes struct {
	Name  string `json:"name" example:"www.google.com"`
	Type  string `json:"type" example:"A"`
	Value string `json:"value" example:"142.250.1.1"`
	TTL   uint32 `json:"ttl" example:"300"`
}

type DNSJournalMatchRes struct {
	Kind     string `json:"kind" example:"group" enums:"group,subscription"`
	ID       string `json:"id" example:"1a2b3c4e"`
	Name     string `json:"name" example:"Google"`
	RuleID   string `json:"ruleId" example:"0a1b2c3d"`
	RuleType string `json:"ruleType" example:"wildcard"`
	Rule     string `json:"rule" example:"*google.com"`
	Domain   string `json:"domain" example:"www.google.com"`
}
