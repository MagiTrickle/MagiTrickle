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
//	@Description	Подключение не включает запись. Поток Server-Sent Events: hello (enabled, size, resumed), затем entry для каждого ответа. При смене состояния записи или очистке приходит новое hello с resumed=false. ID записи — "<эпоха>:<ID записи>"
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

	last := parseLastEventID(r.Header.Get("Last-Event-ID"))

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

	ping := time.NewTicker(dnsJournalPing)
	defer ping.Stop()

	first := true
	for {
		state, resumed, entries := journal.Resume(last.epoch, last.id)
		if first || !resumed {
			if !resumed {
				last = dnsJournalCursor{epoch: state.Epoch}
			}
			hello, _ := json.Marshal(types.DNSJournalHelloRes{Size: state.Capacity, Enabled: state.Enabled, Resumed: resumed})
			if !send(func() error {
				_, err := fmt.Fprintf(w, "event: hello\ndata: %s\n\n", hello)
				return err
			}) {
				return
			}
		}

		if len(entries) > 0 {
			ok := send(func() error {
				for _, entry := range entries {
					// Только начальный буфер заново сопоставляем с текущими правилами.
					if first {
						entry.Matches = h.app.MatchDNS(entry.Names, entry.Addrs)
					}
					data, err := json.Marshal(toDNSJournalEntryRes(entry))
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
					last.id = entry.ID
				}
				return nil
			})
			if !ok {
				return
			}
		}
		first = false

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

type dnsJournalCursor struct {
	epoch string
	id    uint64
}

func parseLastEventID(value string) dnsJournalCursor {
	epoch, idStr, ok := strings.Cut(value, ":")
	if !ok {
		return dnsJournalCursor{}
	}
	id, err := strconv.ParseUint(idStr, 10, 64)
	if err != nil {
		return dnsJournalCursor{}
	}
	return dnsJournalCursor{epoch: epoch, id: id}
}

func toDNSJournalEntryRes(entry dnsJournal.Entry) types.DNSJournalEntryRes {
	res := types.DNSJournalEntryRes{
		ID:          entry.ID,
		Time:        entry.Time.UnixMilli(),
		Client:      entry.Client,
		Network:     entry.Network,
		Name:        entry.Name,
		Type:        entry.Type,
		Rcode:       entry.Rcode,
		Answers:     make([]types.DNSJournalAnswerRes, len(entry.Answers)),
		DroppedAAAA: entry.DroppedAAAA,
		Matches:     make([]types.DNSJournalMatchRes, len(entry.Matches)),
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
