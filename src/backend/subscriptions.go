package magitrickle

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"slices"
	"time"

	"magitrickle/app"
	"magitrickle/models"
	"magitrickle/subscriptions"
	"magitrickle/utils/intID"

	"github.com/rs/zerolog/log"
)

var subscriptionAutoUpdateTick = time.Minute

// Экспоненциальный backoff для повторов после сбоя скачивания или применения
// подписки: 1m -> 2m -> 4m -> ... -> 1h (но не дольше обычного интервала).
const (
	subscriptionRetryBase = time.Minute
	subscriptionRetryMax  = time.Hour
)

type subscriptionRetryState struct {
	until    time.Time
	failures uint
}

func (a *App) StartSubscriptionAutoUpdate(ctx context.Context) {
	if a == nil {
		return
	}

	if _, err := a.syncDueSubscriptions(ctx, time.Now()); err != nil && ctx.Err() == nil {
		log.Error().Err(err).Msg("failed to sync subscriptions")
	}

	ticker := time.NewTicker(subscriptionAutoUpdateTick)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := a.syncDueSubscriptions(ctx, time.Now()); err != nil && ctx.Err() == nil {
				log.Error().Err(err).Msg("failed to sync subscriptions")
			}
		}
	}
}

func (a *App) lockSubscriptionSync(ctx context.Context) (func(), error) {
	a.subscriptionSyncInit.Do(func() { a.subscriptionSyncLock = make(chan struct{}, 1) })
	select {
	case a.subscriptionSyncLock <- struct{}{}:
		return func() { <-a.subscriptionSyncLock }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// SyncSubscriptionByID скачивает подписку и обновляет её правила. urlOverride
// сохраняется в подписку; fetchInterfaceOverride (nil — как в подписке)
// действует только на это скачивание.
func (a *App) SyncSubscriptionByID(ctx context.Context, id intID.ID, now time.Time, urlOverride string, fetchInterfaceOverride *string) (app.SubscriptionSyncResult, bool, error) {
	unlock, err := a.lockSubscriptionSync(ctx)
	if err != nil {
		return app.SubscriptionSyncResult{}, false, fmt.Errorf("%w: %w", app.ErrSubscriptionFetch, err)
	}
	defer unlock()

	a.stateMu.RLock()
	idx := subscriptionIndex(a.subscriptions, id)
	if idx < 0 {
		a.stateMu.RUnlock()
		return app.SubscriptionSyncResult{}, false, app.ErrSubscriptionNotFound
	}
	sub := a.subscriptions[idx]
	fetchURL := urlOverride
	if fetchURL == "" {
		fetchURL = sub.URL
	}
	fetchInterface := sub.FetchInterface
	if fetchInterfaceOverride != nil {
		fetchInterface = *fetchInterfaceOverride
	}
	existingRules := sub.Rules
	a.stateMu.RUnlock()

	if fetchURL == "" {
		return app.SubscriptionSyncResult{}, false, app.ErrSubscriptionInvalid
	}

	refreshed, rulesChanged, err := subscriptions.FetchAndRefresh(ctx, fetchURL, fetchInterface, existingRules)
	if err != nil {
		return app.SubscriptionSyncResult{}, false, fmt.Errorf("%w: %w", app.ErrSubscriptionFetch, err)
	}

	nowSeconds := uint32(now.Unix())

	a.stateMu.Lock()

	idx = subscriptionIndex(a.subscriptions, id)
	if idx < 0 {
		a.stateMu.Unlock()
		return app.SubscriptionSyncResult{}, false, app.ErrSubscriptionNotFound
	}
	current := a.subscriptions[idx]
	if !sameFetchInput(current, sub) {
		a.stateMu.Unlock()
		return app.SubscriptionSyncResult{}, false, app.ErrSubscriptionChanged
	}
	urlChanged := current.URL != fetchURL

	updated := current.Clone()
	updated.URL = fetchURL
	updated.LastCheck = nowSeconds
	if rulesChanged {
		updated.Rules = refreshed
	}
	if rulesChanged || urlChanged {
		updated.LastUpdate = nowSeconds
	}
	next := slices.Clone(a.subscriptions)
	next[idx] = updated

	if err := a.publishSubscriptionsLocked(next, rulesChanged); err != nil {
		a.stateMu.Unlock()
		return app.SubscriptionSyncResult{}, true, err
	}
	delete(a.subscriptionRetry, id)
	res := app.SubscriptionSyncResult{
		URL:        updated.URL,
		LastUpdate: updated.CheckedAt(),
		Rules:      updated.Rules,
	}
	a.stateMu.Unlock()

	if rulesChanged {
		debug.FreeOSMemory()
	}
	return res, urlChanged || rulesChanged, nil
}

func (a *App) syncDueSubscriptions(ctx context.Context, now time.Time) (bool, error) {
	unlock, err := a.lockSubscriptionSync(ctx)
	if err != nil {
		return false, err
	}
	defer unlock()

	a.stateMu.RLock()
	var due []*models.Subscription
	for _, sub := range a.subscriptions {
		if !subscriptions.IsDue(sub, now) {
			continue
		}
		if retry, ok := a.subscriptionRetry[sub.ID]; ok && now.Before(retry.until) {
			continue
		}
		due = append(due, sub)
	}
	a.stateMu.RUnlock()

	if len(due) == 0 {
		return false, nil
	}

	nowSeconds := uint32(now.Unix())
	var errs []error
	anyChanged := false

	// Обрабатываем подписки по одной: не держим в памяти одновременно все
	// скачанные списки и откатываем сбойную подписку независимо от остальных.
	for _, sub := range due {
		if ctx.Err() != nil {
			break
		}
		refreshed, changed, err := subscriptions.FetchAndRefresh(ctx, sub.URL, sub.FetchInterface, sub.Rules)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			a.stateMu.Lock()
			idx := subscriptionIndex(a.subscriptions, sub.ID)
			var delay time.Duration
			if idx < 0 {
				delete(a.subscriptionRetry, sub.ID)
			} else if sameFetchInput(a.subscriptions[idx], sub) {
				delay = a.scheduleRetry(sub.ID, a.subscriptions[idx].Interval, now)
			}
			a.stateMu.Unlock()
			log.Error().Err(err).Str("subscription", sub.ID.String()).Dur("retryIn", delay).Msg("failed to fetch subscription")
			continue
		}

		a.stateMu.Lock()
		idx := subscriptionIndex(a.subscriptions, sub.ID)
		if idx < 0 {
			delete(a.subscriptionRetry, sub.ID)
			a.stateMu.Unlock()
			continue
		}
		if !sameFetchInput(a.subscriptions[idx], sub) {
			// Пока скачивали, подписку изменили; обновим её на следующем тике.
			log.Debug().Str("subscription", sub.ID.String()).Msg("subscription changed while it was being fetched, skipping")
			a.stateMu.Unlock()
			continue
		}
		updated := a.subscriptions[idx].Clone()
		updated.LastCheck = nowSeconds
		if changed {
			updated.Rules = refreshed
			updated.LastUpdate = nowSeconds
		}
		next := slices.Clone(a.subscriptions)
		next[idx] = updated

		if err := a.publishSubscriptionsLocked(next, changed); err != nil {
			errs = append(errs, fmt.Errorf("subscription %s: %w", sub.ID, err))
			// Правила откатились, и LastCheck вместе с ними: проверка не
			// удалась. Повторяем не каждую минуту, но и не через весь интервал.
			a.scheduleRetry(sub.ID, updated.Interval, now)
			a.stateMu.Unlock()
			continue
		}
		delete(a.subscriptionRetry, sub.ID)
		anyChanged = anyChanged || changed
		a.stateMu.Unlock()
	}

	if anyChanged {
		if err := a.SaveConfig(); err != nil {
			log.Error().Err(err).Msg("failed to save config file")
		}
		debug.FreeOSMemory()
	}
	return anyChanged, errors.Join(errs...)
}

// scheduleRetry откладывает следующее обновление подписки с экспоненциальным
// backoff (1m..1h), но не дальше её обычного интервала. Вызывается под stateMu.
func (a *App) scheduleRetry(id intID.ID, interval uint32, now time.Time) time.Duration {
	if a.subscriptionRetry == nil {
		a.subscriptionRetry = make(map[intID.ID]subscriptionRetryState)
	}
	failures := a.subscriptionRetry[id].failures + 1
	delay := subscriptionRetryDelayFor(failures, interval)
	a.subscriptionRetry[id] = subscriptionRetryState{
		until:    now.Add(delay),
		failures: failures,
	}
	return delay
}

func subscriptionRetryDelayFor(failures uint, interval uint32) time.Duration {
	shift := min(max(failures, 1)-1, 6) // 1m, 2m, 4m, 8m, 16m, 32m, 64m -> capped at 1h
	delay := min(subscriptionRetryBase<<shift, subscriptionRetryMax)
	if interval > 0 {
		delay = min(delay, time.Duration(interval)*time.Second)
	}
	return delay
}

// publishSubscriptionsLocked публикует обновлённые подписки. Если правила не
// менялись (обновились только URL и время проверки), маршрутизация не
// затронута и применять её заново незачем.
func (a *App) publishSubscriptionsLocked(subscriptions []*models.Subscription, rulesChanged bool) error {
	if rulesChanged {
		return a.setSubscriptionsLocked(subscriptions)
	}
	a.subscriptions = subscriptions
	return nil
}

// sameFetchInput сообщает, что результат скачивания подписки fetched ещё
// годится для current: у них тот же URL и те же правила, из которых
// строилось обновление. Остальные поля (имя, интерфейс, включённость,
// приоритет) на него не влияют и берутся из current. Сравниваются сами объекты правил:
// опубликованные правила неизменяемы, а API переиспользует неизменённые,
// так что сохранение списка подписок из UI не сбрасывает идущие
// скачивания, пока правила и URL подписки не менялись.
func sameFetchInput(current, fetched *models.Subscription) bool {
	return current.URL == fetched.URL && slices.Equal(current.Rules, fetched.Rules)
}

func subscriptionIndex(subs []*models.Subscription, id intID.ID) int {
	return slices.IndexFunc(subs, func(sub *models.Subscription) bool { return sub.ID == id })
}
