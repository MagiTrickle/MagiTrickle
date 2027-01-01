package app

import (
	"context"
	"errors"
	"net/netip"
	"time"

	"magitrickle/models"
	"magitrickle/updater"
	"magitrickle/utils/dnsJournal"
	"magitrickle/utils/intID"
)

var (
	ErrGroupIDConflict = errors.New("group id conflict")
	ErrGroupNotFound   = errors.New("group not found")
	ErrRuleIDConflict  = errors.New("rule id conflict")

	ErrSubscriptionConflict = errors.New("subscription id conflict")
	ErrSubscriptionNotFound = errors.New("subscription not found")
	ErrSubscriptionInvalid  = errors.New("subscription invalid")
	ErrSubscriptionFetch    = errors.New("subscription fetch failed")
	ErrSubscriptionChanged  = errors.New("subscription was changed while it was being fetched")

	ErrKeeneticPolicyInvalid   = errors.New("invalid keenetic policy settings")
	ErrKeeneticRCIUnavailable  = errors.New("keenetic RCI is unavailable")
	ErrKeeneticRCITokenInvalid = errors.New("invalid keenetic RCI token")
)

const (
	KeeneticPolicyErrCodePersistence = "PERSISTENCE_FAILED"
	KeeneticPolicyErrCodeNetfilter   = "NETFILTER_APPLY_FAILED"
)

// KeeneticPolicyApplyError indicates settings were accepted into memory,
// but applying netfilter rules or persisting config failed.
type KeeneticPolicyApplyError struct {
	Code   string
	Status models.KeeneticPolicyStatus
	Err    error
}

func (e *KeeneticPolicyApplyError) Error() string {
	return e.Err.Error()
}

func (e *KeeneticPolicyApplyError) Unwrap() error {
	return e.Err
}

// KeeneticPolicyController is implemented by App on entware_kn builds.
type KeeneticPolicyController interface {
	ListKeeneticPolicies(ctx context.Context) ([]models.KeeneticPolicy, error)
	ListKeeneticClients(ctx context.Context) (map[string]string, error)
	KeeneticPolicyStatus() models.KeeneticPolicyStatus
	SetKeeneticPolicy(ctx context.Context, settings models.AppConfigKeeneticPolicy) (models.KeeneticPolicyStatus, error)
	HasKeeneticRCIToken() bool
	SetKeeneticRCIToken(token string) error
	DeleteKeeneticRCIToken() error
}

type SubscriptionSyncResult struct {
	URL        string
	LastUpdate uint32
	Rules      []*models.SubscriptionRule
}

type Main interface {
	Config() models.AppConfig
	DNSJournal() *dnsJournal.Journal
	// MatchDNS — куда сейчас ушли бы ответы с этими именами и адресами (см. dnsJournal.Entry.Matches).
	MatchDNS(names []string, addrs []netip.Addr) []dnsJournal.Match

	// Группы и подписки, которые возвращает Main, после публикации не
	// изменяются: их можно читать без блокировок, но менять нельзя. Изменения
	// передаются новыми объектами (models.Group.Clone, models.Subscription.Clone)
	// и сразу применяются к маршрутизации; если применить не удалось,
	// изменение откатывается и возвращается ошибка.
	Groups() []*models.Group
	Group(id intID.ID) *models.Group
	ReplaceGroups(groups []*models.Group) error
	AddGroup(group *models.Group) error
	UpdateGroup(id intID.ID, update func(current *models.Group) (*models.Group, error)) (*models.Group, error)
	RemoveGroup(id intID.ID) (bool, error)
	Subscriptions() []*models.Subscription
	ReplaceSubscriptions(subscriptions []*models.Subscription) error
	AddSubscription(subscription *models.Subscription) error
	RemoveSubscriptionByID(id intID.ID) (bool, error)
	SyncSubscriptionByID(ctx context.Context, id intID.ID, now time.Time, urlOverride string, fetchInterfaceOverride *string) (result SubscriptionSyncResult, changed bool, err error)
	ListInterfaces() ([]models.InterfaceInfo, error)
	LoadConfig() error
	SaveConfig() error
	Updater() *updater.Manager
	ForceCommitIPTables(nfType, table string) error
	Start(ctx context.Context) (err error)
}
