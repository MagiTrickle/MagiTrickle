package app

import (
	"context"
	"errors"

	"magitrickle/models"
)

var (
	ErrDNSProxyInvalid  = errors.New("invalid DNS proxy settings")
	ErrDNSProxyRevision = errors.New("DNS proxy settings changed; reload before saving")
	ErrDNSProxyBusy     = errors.New("DNS interception is starting or stopping; retry shortly")
)

type DNSProxyController interface {
	DNSProxyStatus() models.DNSProxyStatus
	SetDNSProxySettings(context.Context, models.DNSProxyInterceptionSettings, string) (models.DNSProxyStatus, error)
}

// DNSProxyApplyError separates a rejected/rolled-back apply from a successful
// runtime change that could not be persisted to disk.
type DNSProxyApplyError struct {
	Code    string
	Applied bool
	Err     error
}

func (e *DNSProxyApplyError) Error() string { return e.Err.Error() }
func (e *DNSProxyApplyError) Unwrap() error { return e.Err }
