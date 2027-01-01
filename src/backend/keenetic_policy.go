//go:build entware_kn

package magitrickle

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"

	"magitrickle/app"
	"magitrickle/internal/interfaces"
	"magitrickle/models"
	"magitrickle/utils/netfilterTools"

	"github.com/rs/zerolog/log"
)

type keeneticPolicyResolution uint8

const (
	keeneticPolicyUnknown keeneticPolicyResolution = iota
	keeneticPolicyAbsent
	keeneticPolicyUnmarked
	keeneticPolicyResolved
)

type keeneticPolicyState struct {
	mu               sync.Mutex
	opMu             sync.Mutex // serializes SetKeeneticPolicy calls
	resolution       keeneticPolicyResolution
	mark             uint32
	applyErr         error
	syncRequested    atomic.Bool
	requestRetry     atomic.Pointer[func()]
	fetchFunc        func(ctx context.Context) ([]models.KeeneticPolicy, error) // nil uses interfaces.ListPolicies
	fetchClientsFunc func(ctx context.Context) (map[string]string, error)       // nil uses interfaces.ListKeeneticClients
}

func (a *App) fetchKeeneticPolicies(ctx context.Context) ([]models.KeeneticPolicy, error) {
	if fn := a.keeneticPolicy.fetchFunc; fn != nil {
		return fn(ctx)
	}
	return interfaces.ListPolicies(ctx)
}

func resolvePolicyEntry(policies []models.KeeneticPolicy, policyID string) (keeneticPolicyResolution, uint32) {
	for _, p := range policies {
		if p.ID != policyID {
			continue
		}
		if !p.Available {
			return keeneticPolicyUnmarked, 0
		}
		return keeneticPolicyResolved, p.Mark
	}
	return keeneticPolicyAbsent, 0
}

func computePolicyScope(cfg models.AppConfigKeeneticPolicy, res keeneticPolicyResolution, mark uint32) netfilterTools.PolicyScope {
	cfg = models.NormalizeKeeneticPolicy(cfg)
	if !cfg.Enabled {
		return netfilterTools.PolicyScope{Mode: netfilterTools.PolicyTrafficOff}
	}
	switch res {
	case keeneticPolicyResolved:
		if cfg.Mode == models.KeeneticPolicyModeExclude {
			return netfilterTools.PolicyScope{Mode: netfilterTools.PolicyTrafficExclude, Mark: mark}
		}
		return netfilterTools.PolicyScope{Mode: netfilterTools.PolicyTrafficInclude, Mark: mark}
	case keeneticPolicyAbsent:
		if cfg.Mode == models.KeeneticPolicyModeExclude {
			return netfilterTools.PolicyScope{Mode: netfilterTools.PolicyTrafficAll}
		}
		return netfilterTools.PolicyScope{Mode: netfilterTools.PolicyTrafficNone}
	default:
		// Unknown (before first valid RCI response) or unmarked policy stays fail-closed.
		return netfilterTools.PolicyScope{Mode: netfilterTools.PolicyTrafficNone}
	}
}

func (a *App) setRouter(rt *netfilterTools.Router) {
	a.keeneticPolicy.mu.Lock()
	a.router = rt
	q := a.dnsQueue
	var marks []uint32
	if rt != nil {
		rt.OnMarksChanged(a.onRouterMarksChanged)
		_ = rt.SetPolicy(computePolicyScope(a.cfg().KeeneticPolicy, a.keeneticPolicy.resolution, a.keeneticPolicy.mark))
		marks = rt.ActiveMarks()
	}
	a.keeneticPolicy.mu.Unlock()
	if q != nil {
		_ = q.SetRouteMarks(marks)
	}
}

func (a *App) setDNSQueue(q *netfilterTools.DNSQueue) {
	a.keeneticPolicy.mu.Lock()
	defer a.keeneticPolicy.mu.Unlock()
	a.dnsQueue = q
	if q != nil {
		if a.router != nil {
			_ = q.SetRouteMarks(a.router.ActiveMarks())
		}
		_ = q.SetPolicy(computePolicyScope(a.cfg().KeeneticPolicy, a.keeneticPolicy.resolution, a.keeneticPolicy.mark))
	}
}

func (a *App) onRouterMarksChanged(marks []uint32) {
	a.keeneticPolicy.mu.Lock()
	q := a.dnsQueue
	a.keeneticPolicy.mu.Unlock()
	if q == nil {
		return
	}
	if err := q.SetRouteMarks(marks); err != nil {
		a.keeneticPolicy.mu.Lock()
		a.keeneticPolicy.applyErr = fmt.Errorf("dns queue route marks: %w", err)
		a.keeneticPolicy.mu.Unlock()
		if trigger := a.keeneticPolicy.requestRetry.Load(); trigger != nil && *trigger != nil {
			(*trigger)()
		}
		log.Error().Err(err).Msg("failed to update DNS queue route marks")
	}
}

func (a *App) setDNSOverrider(pr *netfilterTools.PortRemap) {
	a.keeneticPolicy.mu.Lock()
	defer a.keeneticPolicy.mu.Unlock()
	a.dnsOverrider = pr
	if pr != nil {
		_ = pr.SetPolicy(computePolicyScope(a.cfg().KeeneticPolicy, a.keeneticPolicy.resolution, a.keeneticPolicy.mark))
	}
}

func (a *App) initKeeneticPolicyForStart(requestRetry func()) {
	a.keeneticPolicy.mu.Lock()
	a.keeneticPolicy.resolution = keeneticPolicyUnknown
	a.keeneticPolicy.mark = 0
	a.keeneticPolicy.applyErr = nil
	a.keeneticPolicy.mu.Unlock()
	a.keeneticPolicy.syncRequested.Store(false)
	if requestRetry != nil {
		a.keeneticPolicy.requestRetry.Store(&requestRetry)
	} else {
		a.keeneticPolicy.requestRetry.Store(nil)
	}
}

func (a *App) currentPolicyScope() netfilterTools.PolicyScope {
	a.keeneticPolicy.mu.Lock()
	defer a.keeneticPolicy.mu.Unlock()
	return computePolicyScope(a.cfg().KeeneticPolicy, a.keeneticPolicy.resolution, a.keeneticPolicy.mark)
}

func (a *App) statusLocked(cfg models.AppConfigKeeneticPolicy) models.KeeneticPolicyStatus {
	cfg = models.NormalizeKeeneticPolicy(cfg)
	rt := models.KeeneticPolicyRuntime{}
	switch {
	case a.keeneticPolicy.applyErr != nil:
		rt.State = models.KeeneticPolicyStateError
		rt.Reason = models.KeeneticPolicyReasonNetfilterFail
	case !cfg.Enabled:
		rt.State = models.KeeneticPolicyStateDisabled
	case a.keeneticPolicy.resolution == keeneticPolicyResolved:
		rt.State = models.KeeneticPolicyStateReady
	default:
		rt.State = models.KeeneticPolicyStateUnavailable
		switch a.keeneticPolicy.resolution {
		case keeneticPolicyAbsent:
			rt.Reason = models.KeeneticPolicyReasonNotFound
		case keeneticPolicyUnmarked:
			rt.Reason = models.KeeneticPolicyReasonUnavailable
		default:
			rt.Reason = models.KeeneticPolicyReasonRCI
		}
	}
	return models.KeeneticPolicyStatus{Settings: cfg, Runtime: rt}
}

func (a *App) applyPolicyScopeLocked(scope netfilterTools.PolicyScope) error {
	var errs []error
	if a.router != nil {
		if err := a.router.SetPolicy(scope); err != nil {
			errs = append(errs, fmt.Errorf("router policy: %w", err))
		}
	}
	if a.dnsOverrider != nil {
		if err := a.dnsOverrider.SetPolicy(scope); err != nil {
			errs = append(errs, fmt.Errorf("dns remap policy: %w", err))
		}
	}
	if a.dnsQueue != nil {
		if err := a.dnsQueue.SetPolicy(scope); err != nil {
			errs = append(errs, fmt.Errorf("dns queue policy: %w", err))
		}
	}
	err := errors.Join(errs...)
	a.keeneticPolicy.applyErr = err
	return err
}

// ListKeeneticPolicies returns the current list of Keenetic routing policies from local RCI.
func (a *App) ListKeeneticPolicies(ctx context.Context) ([]models.KeeneticPolicy, error) {
	policies, err := a.fetchKeeneticPolicies(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", app.ErrKeeneticRCIUnavailable, err)
	}
	return policies, nil
}

// ListKeeneticClients returns an IP -> name map of local Keenetic clients from local RCI.
func (a *App) ListKeeneticClients(ctx context.Context) (map[string]string, error) {
	fetch := a.keeneticPolicy.fetchClientsFunc
	if fetch == nil {
		fetch = interfaces.ListKeeneticClients
	}
	clients, err := fetch(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", app.ErrKeeneticRCIUnavailable, err)
	}
	return clients, nil
}

func (a *App) HasKeeneticRCIToken() bool {
	return interfaces.HasKeeneticRCIToken()
}

func (a *App) SetKeeneticRCIToken(token string) error {
	if err := interfaces.SetKeeneticRCIToken(token); err != nil {
		if errors.Is(err, interfaces.ErrInvalidKeeneticRCIToken) {
			return app.ErrKeeneticRCITokenInvalid
		}
		return err
	}
	a.requestKeeneticPolicySync()
	return nil
}

func (a *App) DeleteKeeneticRCIToken() error {
	return interfaces.DeleteKeeneticRCIToken()
}

// KeeneticPolicyStatus returns current policy filter settings and runtime state.
func (a *App) KeeneticPolicyStatus() models.KeeneticPolicyStatus {
	a.keeneticPolicy.mu.Lock()
	defer a.keeneticPolicy.mu.Unlock()
	return a.statusLocked(a.cfg().KeeneticPolicy)
}

// SetKeeneticPolicy validates, resolves (when enabled), applies, and persists Keenetic policy settings.
func (a *App) SetKeeneticPolicy(ctx context.Context, desired models.AppConfigKeeneticPolicy) (models.KeeneticPolicyStatus, error) {
	desired = models.NormalizeKeeneticPolicy(desired)
	if err := models.ValidateKeeneticPolicy(desired); err != nil {
		return models.KeeneticPolicyStatus{}, fmt.Errorf("%w: %v", app.ErrKeeneticPolicyInvalid, err)
	}

	a.keeneticPolicy.opMu.Lock()
	defer a.keeneticPolicy.opMu.Unlock()

	var (
		res  = keeneticPolicyUnknown
		mark uint32
	)
	if desired.Enabled {
		policies, err := a.fetchKeeneticPolicies(ctx)
		if err != nil {
			return models.KeeneticPolicyStatus{}, fmt.Errorf("%w: %v", app.ErrKeeneticRCIUnavailable, err)
		}
		res, mark = resolvePolicyEntry(policies, desired.PolicyID)
	}

	// Update config snapshot under stateMu so SaveConfig never writes mismatched state.
	a.stateMu.Lock()
	next := *a.cfg()
	next.KeeneticPolicy = desired
	a.config.Store(&next)
	a.stateMu.Unlock()

	a.keeneticPolicy.mu.Lock()
	a.keeneticPolicy.resolution = res
	a.keeneticPolicy.mark = mark
	scope := computePolicyScope(desired, res, mark)
	applyErr := a.applyPolicyScopeLocked(scope)
	status := a.statusLocked(desired)
	a.keeneticPolicy.mu.Unlock()

	if saveErr := a.SaveConfig(); saveErr != nil {
		return status, &app.KeeneticPolicyApplyError{
			Code:   app.KeeneticPolicyErrCodePersistence,
			Status: status,
			Err:    saveErr,
		}
	}
	if applyErr != nil {
		return status, &app.KeeneticPolicyApplyError{
			Code:   app.KeeneticPolicyErrCodeNetfilter,
			Status: status,
			Err:    applyErr,
		}
	}
	return status, nil
}

// requestKeeneticPolicySync schedules an asynchronous, debounced RCI sync via retryLoop.
// Never queries RCI synchronously inside netfilter.d to avoid deadlocking NDM.
func (a *App) requestKeeneticPolicySync() {
	if !a.cfg().KeeneticPolicy.Enabled {
		return
	}
	a.keeneticPolicy.syncRequested.Store(true)
	if trigger := a.keeneticPolicy.requestRetry.Load(); trigger != nil && *trigger != nil {
		(*trigger)()
	}
}

// syncKeeneticPolicy reconciles the active policy with RCI.
// When force is false, it skips RCI in steady state (policy already resolved and applied with no pending netfilter.d event).
func (a *App) syncKeeneticPolicy(ctx context.Context, force bool) {
	cfg := models.NormalizeKeeneticPolicy(a.cfg().KeeneticPolicy)
	if !cfg.Enabled {
		a.keeneticPolicy.syncRequested.Store(false)
		return
	}

	requested := a.keeneticPolicy.syncRequested.Swap(false)
	a.keeneticPolicy.mu.Lock()
	needsRetry := a.keeneticPolicy.resolution != keeneticPolicyResolved || a.keeneticPolicy.applyErr != nil
	a.keeneticPolicy.mu.Unlock()
	if !force && !requested && !needsRetry {
		return
	}

	policies, err := a.fetchKeeneticPolicies(ctx)
	if err != nil {
		// Transient RCI failure is not a policy deletion: retain last validated resolution and scope.
		log.Warn().Err(err).Str("policy", cfg.PolicyID).Str("mode", cfg.Mode).
			Msg("keenetic policy RCI sync failed, keeping current scope")
		return
	}

	a.keeneticPolicy.mu.Lock()
	defer a.keeneticPolicy.mu.Unlock()

	current := models.NormalizeKeeneticPolicy(a.cfg().KeeneticPolicy)
	if !current.Enabled {
		return
	}
	res, mark := resolvePolicyEntry(policies, current.PolicyID)
	prevScope := computePolicyScope(current, a.keeneticPolicy.resolution, a.keeneticPolicy.mark)
	nextScope := computePolicyScope(current, res, mark)
	a.keeneticPolicy.resolution = res
	a.keeneticPolicy.mark = mark

	if nextScope != prevScope || a.keeneticPolicy.applyErr != nil {
		if err := a.applyPolicyScopeLocked(nextScope); err != nil {
			log.Error().Err(err).Str("policy", current.PolicyID).Msg("failed to apply keenetic policy netfilter rules")
		}
	}
}

func (a *App) refreshPolicyLocalAddrs() {
	a.keeneticPolicy.mu.Lock()
	defer a.keeneticPolicy.mu.Unlock()
	if a.router == nil {
		return
	}
	if err := a.router.RefreshPolicy(); err != nil {
		if a.cfg().KeeneticPolicy.Enabled {
			a.keeneticPolicy.applyErr = err
		}
		log.Error().Err(err).Msg("failed to refresh keenetic policy local addresses")
	}
}
