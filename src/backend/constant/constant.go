package constant

import (
	"time"

	"magitrickle/models"
)

var DefaultAppConfig = models.AppConfig{
	DNSProxy: models.AppConfigDNSProxy{
		InterceptExclude: []string{},
		Mode:             models.DNSModeAuto,
		NFQueue:          models.AppConfigDNSProxyNFQueue{QueueNum: 3553},
		Host:             models.AppConfigDNSProxyServer{Address: "[::]", Port: 3553},
		Upstream:         models.AppConfigDNSProxyServer{Address: "127.0.0.1", Port: 53},
		DisableRemap53:   false,
		DisableFakePTR:   false,
		DisableDropAAAA:  false,
		MaxIdleConns:     10,
		MaxConcurrent:    100,
		Timeout:          5000 * time.Millisecond,
		FakeIP: models.AppConfigFakeIP{
			Enabled:      false,
			Mode:         models.FakeIPModeRouted,
			MaxAddresses: 0,
			// Не частные сети: обращение публичного сайта к ним браузеры ограничивают (Local Network Access).
			// 198.18.0.0/16 не взята, потому что её по умолчанию занимает mihomo.
			Pool: []string{"198.19.0.0/16", "2001:2::/112"},
		},
	},
	DNSJournal: models.AppConfigDNSJournal{
		Size: 1000,
	},
	HTTPWeb: models.AppConfigHTTPWeb{
		Enabled: true,
		Auth: models.AppConfigAuth{
			Enabled: false,
		},
		Host: models.AppConfigHTTPWebServer{
			Address: "[::]",
			Port:    8080,
		},
		Skin: "default",
	},
	Netfilter: models.AppConfigNetfilter{
		IPTables: models.AppConfigIPTables{
			ChainPrefix: "MT_",
		},
		IPSet: models.AppConfigIPSet{
			TablePrefix:   "mt_",
			AdditionalTTL: 1 * time.Hour,
		},
		DisableIPv4:         false,
		DisableIPv6:         false,
		StartMarkTableIndex: 0x4D616769, // Magi
	},
	Link:              []string{DefaultLink},
	ShowAllInterfaces: false,
	LogLevel:          "info",
}

// DNSJournalMaxSubscribers — сколько страниц журнала могут быть открыты одновременно.
const DNSJournalMaxSubscribers = 16

var (
	Version         = "unattached"
	BuildTarget     = ""
	PackageRevision = "1"
)
