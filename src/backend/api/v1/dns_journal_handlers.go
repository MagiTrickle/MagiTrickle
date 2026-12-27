package v1

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"magitrickle/api/utils"
	"magitrickle/api/v1/types"
	"magitrickle/utils/dnsJournal"

	"github.com/rs/zerolog/log"
)

const (
	// dnsJournalPing держит соединение живым через прокси и вовремя
	// замечает закрытую вкладку.
	dnsJournalPing = 20 * time.Second
	// dnsJournalWriteTimeout — сколько ждать клиента, который не читает
	// поток, прежде чем отключить его.
	dnsJournalWriteTimeout = 10 * time.Second
)

// DNSJournal отдаёт журнал DNS-ответов потоком Server-Sent Events.
//
// Сначала приходит событие hello, затем записи из буфера и новые по мере
// появления (событие entry). Группы записей из буфера определяются заново по
// текущим правилам, новых — в момент запроса. ID события — "<эпоха>:<ID записи>"; клиент
// передаёт последний полученный в заголовке Last-Event-ID и после
// переподключения получает только то, чего ещё не видел.
//
//	@Summary		Журнал DNS
//	@Description	Подключение не включает запись. Поток Server-Sent Events: hello (состояние записи, size и resumed), entry (запись с границей истории retained_from), capture (состояние при изменении dropped). При смене состояния, очистке или потере записей приходит новое hello с resumed=false. ID записи — "<эпоха>:<ID записи>"
//	@Tags			dns
//	@Produce		text/event-stream
//	@Param			Last-Event-ID	header		string	false	"ID последнего полученного события, чтобы продолжить поток"
//	@Success		200				{object}	types.DNSJournalEntryRes
//	@Failure		429				{object}	types.ErrorRes	"Открыто слишком много журналов"
//	@Failure		503				{object}	types.ErrorRes	"Журнал выключен"
//	@Router			/api/v1/dns/journal [get]
func (h *Handler) DNSJournal(w http.ResponseWriter, r *http.Request) {
	journal := h.app.DNSJournal()
	notify, unsubscribe, err := journal.Subscribe()
	if err != nil {
		status := http.StatusServiceUnavailable
		if errors.Is(err, dnsJournal.ErrTooManySubscribers) {
			status = http.StatusTooManyRequests
		}
		utils.WriteError(w, status, err.Error())
		return
	}
	defer unsubscribe()

	cursor := parseLastEventID(r.Header.Get("Last-Event-ID"))

	rc := http.NewResponseController(w)
	// Дедлайн остался бы на соединении и после ответа.
	defer func() { _ = rc.SetWriteDeadline(time.Time{}) }()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	send := func(write func() error) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(dnsJournalWriteTimeout))
		if err := write(); err != nil {
			return false
		}
		return rc.Flush() == nil
	}

	sendStatus := func(event string, value any) bool {
		return send(func() error {
			data, err := json.Marshal(value)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data)
			return err
		})
	}

	ping := time.NewTicker(dnsJournalPing)
	defer ping.Stop()

	var replayThrough, dropped uint64
	first := true
	for r.Context().Err() == nil {
		state, resumed, entries := journal.Read(&cursor)
		if first || !resumed {
			// Повторяемый буфер может занимать несколько порций. Поступившие
			// после этого снимка ответы сохраняют совпадения на момент запроса.
			replayThrough = state.Through
			if !sendStatus("hello", types.DNSJournalHelloRes{
				DNSCaptureRes: dnsCaptureStatus(state),
				Size:          state.Capacity,
				Resumed:       resumed,
			}) {
				return
			}
			first = false
		} else if dropped != state.Dropped {
			if !sendStatus("capture", dnsCaptureStatus(state)) {
				return
			}
		}
		dropped = state.Dropped

		if len(entries) > 0 {
			ok := send(func() error {
				for _, entry := range entries {
					if entry.ID <= replayThrough {
						entry.Matches = h.app.MatchDNS(entry.Names, entry.Addrs)
					}
					data, err := json.Marshal(toDNSJournalEntryRes(entry, state))
					if err != nil {
						log.Error().Err(err).Msg("failed to encode dns journal entry")
						continue
					}
					// Очистка или остановка могла случиться во время обработки буфера.
					// Новое hello уже ожидает отправки по сигналу notify.
					if journal.State().Epoch != state.Epoch {
						break
					}
					if _, err := fmt.Fprintf(w, "id: %s:%d\nevent: entry\ndata: %s\n\n", state.Epoch, entry.ID, data); err != nil {
						return err
					}
				}
				return nil
			})
			if !ok {
				return
			}
			// Один сигнал может относиться ко многим порциям.
			if cursor.ID < state.Through {
				continue
			}
		}

		select {
		case <-r.Context().Done():
			return
		case <-notify:
		case <-ping.C:
			if !send(func() error {
				_, err := fmt.Fprint(w, ": ping\n\n")
				return err
			}) {
				return
			}
		}
	}
}

func parseLastEventID(value string) dnsJournal.Cursor {
	epoch, idStr, ok := strings.Cut(value, ":")
	if !ok {
		return dnsJournal.Cursor{}
	}
	id, err := strconv.ParseUint(idStr, 10, 64)
	if err != nil {
		return dnsJournal.Cursor{}
	}
	return dnsJournal.Cursor{Epoch: epoch, ID: id}
}

func toDNSJournalEntryRes(entry dnsJournal.Entry, state dnsJournal.State) types.DNSJournalEntryRes {
	res := types.DNSJournalEntryRes{
		RetainedFrom: state.RetainedFrom,
		MemoryUsed:   state.MemoryUsed,
		ID:           entry.ID,
		Time:         entry.Time.UnixMilli(),
		Client:       entry.Client,
		Network:      entry.Network,
		Name:         entry.Name,
		Type:         entry.Type,
		Rcode:        entry.Rcode,
		Answers:      make([]types.DNSJournalAnswerRes, len(entry.Answers)),
		DroppedAAAA:  entry.DroppedAAAA,
		Matches:      make([]types.DNSJournalMatchRes, len(entry.Matches)),
	}
	for i, answer := range entry.Answers {
		res.Answers[i] = types.DNSJournalAnswerRes{Name: answer.Name, Type: answer.Type, Value: answer.Value, TTL: answer.TTL}
	}
	for i, match := range entry.Matches {
		kind := "group"
		if match.Subscription {
			kind = "subscription"
		}
		res.Matches[i] = types.DNSJournalMatchRes{
			Kind:     kind,
			ID:       match.ID,
			Name:     match.Name,
			RuleID:   match.RuleID,
			RuleType: match.RuleType,
			Rule:     match.Rule,
			Domain:   match.Domain,
		}
	}
	return res
}
