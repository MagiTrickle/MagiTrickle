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

const subscriptionAutoUpdateTick = time.Minute

// subscriptionRetryDelay — через сколько повторить обновление подписки, если
// новые правила не удалось применить (но не позже её обычного интервала).
// Каждую минуту — слишком часто: список скачивается заново, а через интервал
// — слишком долго для временного сбоя маршрутизации.
const subscriptionRetryDelay = 5 * time.Minute

func (a *App) StartSubscriptionAutoUpdate(ctx context.Context) {
	if a == nil {
		return
	}

	if _, err := a.SyncDueSubscriptions(time.Now()); err != nil {
		log.Error().Err(err).Msg("failed to sync subscriptions")
	}

	ticker := time.NewTicker(subscriptionAutoUpdateTick)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := a.SyncDueSubscriptions(time.Now()); err != nil {
				log.Error().Err(err).Msg("failed to sync subscriptions")
			}
		}
	}
}

// SyncSubscriptionByID скачивает подписку и обновляет её правила. urlOverride
// сохраняется в подписку; fetchInterfaceOverride (nil — как в подписке)
// действует только на это скачивание.
func (a *App) SyncSubscriptionByID(id intID.ID, now time.Time, urlOverride string, fetchInterfaceOverride *string) (app.SubscriptionSyncResult, bool, error) {
	a.subscriptionSyncMu.Lock()
	defer a.subscriptionSyncMu.Unlock()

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

	refreshed, rulesChanged, err := subscriptions.FetchAndRefresh(fetchURL, fetchInterface, existingRules)
	if err != nil {
		return app.SubscriptionSyncResult{}, false, fmt.Errorf("%w: %v", app.ErrSubscriptionFetch, err)
	}
	defer debug.FreeOSMemory()

	nowSeconds := uint32(now.Unix())

	a.stateMu.Lock()
	defer a.stateMu.Unlock()

	idx = subscriptionIndex(a.subscriptions, id)
	if idx < 0 {
		return app.SubscriptionSyncResult{}, false, app.ErrSubscriptionNotFound
	}
	current := a.subscriptions[idx]
	if !sameFetchInput(current, sub) {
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
		return app.SubscriptionSyncResult{}, true, err
	}
	delete(a.subscriptionRetryAt, id)
	return app.SubscriptionSyncResult{
		URL:        updated.URL,
		LastUpdate: updated.CheckedAt(),
		Rules:      updated.Rules,
	}, urlChanged || rulesChanged, nil
}

func (a *App) SyncDueSubscriptions(now time.Time) (bool, error) {
	a.subscriptionSyncMu.Lock()
	defer a.subscriptionSyncMu.Unlock()

	a.stateMu.RLock()
	var due []*models.Subscription
	for _, sub := range a.subscriptions {
		if !subscriptions.IsDue(sub, now) {
			continue
		}
		if retryAt, ok := a.subscriptionRetryAt[sub.ID]; ok && now.Before(retryAt) {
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
	anyFetched := false

	// Обрабатываем подписки по одной: не держим в памяти одновременно все
	// скачанные списки и откатываем сбойную подписку независимо от остальных.
	for _, sub := range due {
		refreshed, changed, err := subscriptions.FetchAndRefresh(sub.URL, sub.FetchInterface, sub.Rules)
		if err != nil {
			log.Error().Err(err).Str("subscription", sub.ID.String()).Msg("failed to fetch subscription")
			continue
		}
		anyFetched = true

		a.stateMu.Lock()
		idx := subscriptionIndex(a.subscriptions, sub.ID)
		if idx < 0 {
			delete(a.subscriptionRetryAt, sub.ID)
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
		delete(a.subscriptionRetryAt, sub.ID)
		anyChanged = anyChanged || changed
		a.stateMu.Unlock()
	}

	if anyChanged {
		if err := a.SaveConfig(); err != nil {
			log.Error().Err(err).Msg("failed to save config file")
		}
	}
	if anyFetched {
		debug.FreeOSMemory()
	}
	return anyChanged, errors.Join(errs...)
}

// scheduleRetry откладывает следующее обновление подписки на
// subscriptionRetryDelay, но не дальше её обычного интервала. Вызывается
// под stateMu.
func (a *App) scheduleRetry(id intID.ID, interval uint32, now time.Time) {
	if a.subscriptionRetryAt == nil {
		a.subscriptionRetryAt = make(map[intID.ID]time.Time)
	}
	a.subscriptionRetryAt[id] = now.Add(min(subscriptionRetryDelay, time.Duration(interval)*time.Second))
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
// строилось обновление. Остальные поля (имя, интерфейс, включённость) на
// него не влияют и берутся из current. Сравниваются сами объекты правил:
// опубликованные правила неизменяемы, а API переиспользует неизменённые,
// так что сохранение списка подписок из UI не сбрасывает идущие
// скачивания, пока правила и URL подписки не менялись.
func sameFetchInput(current, fetched *models.Subscription) bool {
	return current.URL == fetched.URL && slices.Equal(current.Rules, fetched.Rules)
}

func subscriptionIndex(subs []*models.Subscription, id intID.ID) int {
	return slices.IndexFunc(subs, func(sub *models.Subscription) bool { return sub.ID == id })
}
