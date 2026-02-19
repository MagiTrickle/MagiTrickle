package models

import "time"

type AppConfig struct {
	HTTPWeb           AppConfigHTTPWeb
	DNSProxy          AppConfigDNSProxy
	Netfilter         AppConfigNetfilter
	Cache             AppConfigCache
	Link              []string
	ShowAllInterfaces bool
	LogLevel          string
}

type AppConfigHTTPWeb struct {
	Enabled bool
	Auth    AppConfigAuth
	Host    AppConfigHTTPWebServer
	Skin    string
}

type AppConfigAuth struct {
	Enabled bool
}

type AppConfigHTTPWebServer struct {
	Address string
	Port    uint16
}

type AppConfigDNSProxy struct {
	Host            AppConfigDNSProxyServer
	Upstream        AppConfigDNSProxyServer
	DisableRemap53  bool
	DisableFakePTR  bool
	DisableDropAAAA bool
	MaxIdleConns    uint
	MaxConcurrent   uint
	Timeout         time.Duration
	ApplyQueueSize  uint
	ApplyFlushDelay time.Duration
}

type AppConfigDNSProxyServer struct {
	Address string
	Port    uint16
}

type AppConfigNetfilter struct {
	IPTables            AppConfigIPTables
	IPSet               AppConfigIPSet
	DisableIPv4         bool
	DisableIPv6         bool
	StartMarkTableIndex uint32
}

type AppConfigIPTables struct {
	ChainPrefix string
}

type AppConfigIPSet struct {
	TablePrefix          string
	AdditionalTTL        uint32
	MaxDynamicTTLSeconds uint32
}

type AppConfigCache struct {
	MaxDomains            uint32
	MaxAddressesPerDomain uint32
	MaxAliasDepth         uint32
}
