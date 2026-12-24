package models

import "time"

type Config struct {
	ConfigVersion string           `yaml:"configVersion"`
	App           *AppConfig       `yaml:"app"`
	Groups        *[]*Group        `yaml:"groups"`
	Subscriptions *[]*Subscription `yaml:"subscriptions"`
}

type AppConfig struct {
	HTTPWeb           AppConfigHTTPWeb        `yaml:"httpWeb"`
	DNSProxy          AppConfigDNSProxy       `yaml:"dnsProxy"`
	DNSJournal        AppConfigDNSJournal     `yaml:"dnsJournal"`
	Netfilter         AppConfigNetfilter      `yaml:"netfilter"`
	KeeneticPolicy    AppConfigKeeneticPolicy `yaml:"keeneticPolicy,omitempty"`
	Link              []string                `yaml:"link"`
	ShowAllInterfaces bool                    `yaml:"showAllInterfaces"`
	LogLevel          string                  `yaml:"logLevel"`
}

const (
	KeeneticPolicyModeInclude = "include"
	KeeneticPolicyModeExclude = "exclude"
)

type AppConfigKeeneticPolicy struct {
	Enabled  bool   `yaml:"enabled"`
	PolicyID string `yaml:"policyId"`
	Mode     string `yaml:"mode"`
}

type AppConfigHTTPWeb struct {
	Enabled bool                   `yaml:"enabled"`
	Auth    AppConfigAuth          `yaml:"auth"`
	Host    AppConfigHTTPWebServer `yaml:"host"`
	Skin    string                 `yaml:"skin"`
}

type AppConfigAuth struct {
	Enabled bool `yaml:"enabled"`
}

type AppConfigHTTPWebServer struct {
	Address string `yaml:"address"`
	Port    uint16 `yaml:"port"`
}

// Способы перехвата DNS-ответов (AppConfigDNSProxy.Mode).
const (
	// DNSModeAuto — NFQUEUE, если поддерживается, иначе прокси; пустой режим то же.
	DNSModeAuto = "auto"
	// DNSModeNFQueue — ответы перехватываются в очереди NFQUEUE.
	DNSModeNFQueue = "nfqueue"
	// DNSModeProxy — ответы идут через DNS-прокси (dnsMITMProxy).
	DNSModeProxy = "proxy"
)

type AppConfigDNSProxy struct {
	Mode             string                   `yaml:"mode"`
	NFQueue          AppConfigDNSProxyNFQueue `yaml:"nfqueue"`
	Host             AppConfigDNSProxyServer  `yaml:"host"`
	Upstream         AppConfigDNSProxyServer  `yaml:"upstream"`
	InterceptAll     bool                     `yaml:"interceptAll"`
	InterceptExclude []string                 `yaml:"interceptExclude"`
	DisableRemap53   bool                     `yaml:"disableRemap53"`
	DisableFakePTR   bool                     `yaml:"disableFakePTR"`
	DisableDropAAAA  bool                     `yaml:"disableDropAAAA"`
	MaxIdleConns     uint                     `yaml:"maxIdleConns"`
	MaxConcurrent    uint                     `yaml:"maxConcurrent"`
	Timeout          time.Duration            `yaml:"timeout"`
	FakeIP           AppConfigFakeIP          `yaml:"fakeIP"`
}

// Каким доменам подменять адреса (AppConfigFakeIP.Mode).
const (
	// FakeIPModeAll — всем: правило, добавленное позже, действует и на уже полученные клиентами ответы.
	FakeIPModeAll = "all"
	// FakeIPModeRouted — только тем, что сейчас подпадают под правила; пустой режим то же.
	FakeIPModeRouted = "routed"
)

// AppConfigFakeIP — подмена адресов в DNS-ответах на адреса из пула (экспериментально).
type AppConfigFakeIP struct {
	Enabled bool   `yaml:"enabled"`
	Mode    string `yaml:"mode"`
	// MaxAddresses — сколько подменных адресов оставлять в ответе на каждое семейство, остальные отбрасываются; 0 — все.
	MaxAddresses uint `yaml:"maxAddresses"`
	// Pool — подсети IPv4 и IPv6. Семейство без подсети не подменяется.
	Pool []string `yaml:"pool"`
}

// AppConfigDNSJournal — журнал DNS-ответов в WebUI.
type AppConfigDNSJournal struct {
	// Size — сколько последних ответов хранить; 0 выключает журнал.
	Size uint `yaml:"size"`
}

type AppConfigDNSProxyNFQueue struct {
	QueueNum uint16 `yaml:"queueNum"`
}

type AppConfigDNSProxyServer struct {
	Address string `yaml:"address"`
	Port    uint16 `yaml:"port"`
}

type AppConfigNetfilter struct {
	IPTables            AppConfigIPTables `yaml:"iptables"`
	IPSet               AppConfigIPSet    `yaml:"ipset"`
	DisableIPv4         bool              `yaml:"disableIPv4"`
	DisableIPv6         bool              `yaml:"disableIPv6"`
	StartMarkTableIndex uint32            `yaml:"startMarkTableIndex"`
}

type AppConfigIPTables struct {
	ChainPrefix string `yaml:"chainPrefix"`
}

type AppConfigIPSet struct {
	TablePrefix   string        `yaml:"tablePrefix"`
	AdditionalTTL time.Duration `yaml:"additionalTTL"`
}
