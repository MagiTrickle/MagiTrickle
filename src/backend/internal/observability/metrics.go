package observability

import (
	"expvar"
	"time"
)

var (
	metricDNSRequestLatencyTotalUS = expvar.NewInt("dns_request_latency_us_total")
	metricDNSRequestLatencyCount   = expvar.NewInt("dns_request_latency_count")
	metricDNSApplyQueueDepth       = expvar.NewInt("dns_apply_queue_depth")
	metricIPSetApplyErrors         = expvar.NewInt("ipset_apply_errors")
	metricRuleMatchDurationTotalUS = expvar.NewInt("rule_match_duration_us_total")
	metricRuleMatchDurationCount   = expvar.NewInt("rule_match_duration_count")
)

func ObserveDNSRequestLatency(d time.Duration) {
	metricDNSRequestLatencyCount.Add(1)
	metricDNSRequestLatencyTotalUS.Add(d.Microseconds())
}

func SetDNSApplyQueueDepth(depth int) {
	metricDNSApplyQueueDepth.Set(int64(depth))
}

func IncIPSetApplyErrors() {
	metricIPSetApplyErrors.Add(1)
}

func ObserveRuleMatchDuration(d time.Duration) {
	metricRuleMatchDurationCount.Add(1)
	metricRuleMatchDurationTotalUS.Add(d.Microseconds())
}
