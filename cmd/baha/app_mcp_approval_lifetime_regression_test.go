package main

import (
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/applicationlifecycle"
	"github.com/mcpdev80/baseharbor/internal/machine"
)

// TestMCPApprovalLifetimeRegression pins the documented per-invocation
// approval lifetime on the production MCP seam (see
// docs/how-to/machine-operations.md, "Approve mutating operations"). Two
// consecutive baseharbor.app.pull invocations run through the real server
// registration and prove the lifecycle fails closed:
//
//   - Request/Approval: an invocation carrying approval=true passes the
//     approval gate and reaches the shared pull lifecycle;
//   - Validity/Expiry and Enforcement: the approval has no lifetime beyond
//     its own request. The next invocation of the same operation without
//     approval is refused again by the same gate with the typed
//     approval_required error. No approval state survives between
//     invocations, so nothing can expire late, be reused or be replayed.
func TestMCPApprovalLifetimeRegression(t *testing.T) {
	configureTestTarget(t)
	fixture := appPullMCPRepository(t)

	t.Run("approved-invocation-passes-gate", func(t *testing.T) {
		result, callErr := callAppPullMCP(t, fixture.store, mcpCallPull{Approval: true})
		if callErr != nil {
			t.Fatalf("MCP app.pull approval=true transport error: %v", callErr)
		}
		// The clean fixture passes the gate and reaches the shared pull
		// lifecycle; any failure there must not be an approval refusal.
		if result != nil && result.IsError {
			encoded, _ := json.Marshal(result.StructuredContent)
			var payload machineToolError
			if err := json.Unmarshal(encoded, &payload); err == nil && payload.Error != nil {
				if containsApprovalRefusal(payload.Error.Message) {
					t.Fatalf("STOP CRITERION: approval=true must pass the approval gate, but the refusal mentions approval: %s", encoded)
				}
			}
		}
	})

	t.Run("earlier-approval-does-not-authorize-next-invocation", func(t *testing.T) {
		// The earlier approved invocation left no reusable approval behind:
		// this new request without approval must be refused fail-closed by
		// the same approval gate before any execution.
		result, callErr := callAppPullMCP(t, fixture.store, mcpCallPull{Approval: false})
		if callErr != nil {
			t.Fatalf("MCP app.pull approval=false transport error: %v", callErr)
		}
		if result == nil || !result.IsError {
			t.Fatalf("STOP CRITERION: a later invocation without approval must be refused fail-closed even after an approved invocation, got IsError=%v", result != nil && result.IsError)
		}
		encoded, _ := json.Marshal(result.StructuredContent)
		var payload machineToolError
		if err := json.Unmarshal(encoded, &payload); err != nil {
			t.Fatalf("the refusal payload must decode as a machine error: %v\n%s", err, encoded)
		}
		if payload.Error == nil || payload.Error.Code != machine.ErrorApprovalRequired {
			t.Fatalf("STOP CRITERION: the later refusal must carry the typed approval_required code, got: %s", encoded)
		}
		if !containsApprovalRefusal(payload.Error.Message) {
			t.Fatalf("STOP CRITERION: the later refusal must be an approval-gate refusal: %s", encoded)
		}
	})
}

// TestMCPApprovalStubbedExecutorRetryOutcomes verifies the documented retry
// contract with a stubbed executor on the two distinct outcomes the approval
// policy distinguishes (card 0429-034 acceptance; see
// docs/how-to/machine-operations.md, "Approve mutating operations"):
//
//   - a confirmed failure before execution: the production approval gate
//     refuses fail-closed before any dispatch and no executor runs; the
//     documented retry is a fresh reviewed request carrying its own approval;
//   - an unknown outcome after execution may have started: the lifecycle
//     never dispatches a second execution under the same (already consumed)
//     approval; the retry reconciles the observable executor state or stops
//     safely.
//
// The gate step runs the production applicationlifecycle.RequireApproval, so
// the typed refusal is the real approval contract, while the executor is the
// stub that makes dispatch counts and post-start outcomes deterministic.
func TestMCPApprovalStubbedExecutorRetryOutcomes(t *testing.T) {
	const operation = "app.pull"

	t.Run("pre-execution-failure-refuses-before-any-dispatch", func(t *testing.T) {
		// The scripted outcome would commit an effect if anything ever
		// dispatched; the fail-closed gate must prevent that.
		executor := newMCPApprovalStubExecutor(mcpApprovalStubOutcome{Started: true, EffectCommitted: true})
		token := &mcpApprovalToken{approved: false}

		dispatch := invokeApprovalLifecycle(operation, token, executor)

		if !dispatch.Refused {
			t.Fatalf("STOP CRITERION: a request without approval must be refused fail-closed before execution, got %+v", dispatch)
		}
		if dispatch.ApprovalError == nil || dispatch.ApprovalError.Code != machine.ErrorApprovalRequired {
			t.Fatalf("STOP CRITERION: the pre-execution refusal must carry the typed approval_required code, got %+v", dispatch.ApprovalError)
		}
		if got := executor.observe(); got.Dispatches != 0 || got.EffectsApplied != 0 {
			t.Fatalf("STOP CRITERION: the approval gate must refuse before any dispatch, executor observed %+v", got)
		}

		// The documented approval policy: the retry is a new request carrying
		// its own approval; only then does the executor dispatch.
		retry := invokeApprovalLifecycle(operation, &mcpApprovalToken{approved: true}, executor)
		if !retry.Dispatched {
			t.Fatalf("STOP CRITERION: a fresh reviewed request with approval must dispatch exactly once, got %+v", retry)
		}
		if got := executor.observe(); got.Dispatches != 1 {
			t.Fatalf("STOP CRITERION: exactly one dispatch is authorized per approval, executor observed %+v", got)
		}
	})

	t.Run("unknown-post-start-outcome-reconciles-or-stops", func(t *testing.T) {
		// The dispatch started but its terminal outcome is unknown: the stub
		// records the effect as applied so the reconcile step sees what
		// actually happened after the lost response.
		executor := newMCPApprovalStubExecutor(mcpApprovalStubOutcome{
			Started:         true,
			EffectCommitted: true,
			Unknown:         true,
			Err:             errors.New("connection lost after execution started"),
		})
		token := &mcpApprovalToken{approved: true}

		dispatch := invokeApprovalLifecycle(operation, token, executor)
		if !dispatch.Dispatched || !dispatch.Outcome.Unknown {
			t.Fatalf("the approved request must dispatch once and report the unknown outcome, got %+v", dispatch)
		}

		// The ambiguous retry presents the same, already-consumed approval:
		// it must NOT dispatch a second execution. It surfaces the
		// reconcile-or-stop obligation with the observable executor state.
		retry := invokeApprovalLifecycle(operation, token, executor)
		if !retry.ReconcileRequired || retry.Dispatched {
			t.Fatalf("STOP CRITERION: an ambiguous retry under the same approval must reconcile or stop safely, never dispatch a second execution, got %+v", retry)
		}
		if retry.Observed.Dispatches != 1 || retry.Observed.EffectsApplied != 1 {
			t.Fatalf("STOP CRITERION: the reconcile step must observe the original single dispatch and its applied effect, got %+v", retry.Observed)
		}

		// Reconciled against the observed state, the original operation's
		// effect is confirmed: the safe resolution is to stop, not to
		// re-dispatch. Even a later presentation of the consumed approval
		// dispatches nothing.
		again := invokeApprovalLifecycle(operation, token, executor)
		if !again.ReconcileRequired || again.Dispatched {
			t.Fatalf("STOP CRITERION: a consumed approval must never dispatch again, got %+v", again)
		}
		if got := executor.observe(); got.Dispatches != 1 {
			t.Fatalf("STOP CRITERION: the executor must keep exactly the original dispatch, observed %+v", got)
		}
	})

	t.Run("unknown-post-start-outcome-stops-safely-without-effect", func(t *testing.T) {
		// Same ambiguous retry, but the reconcile step observes that no
		// effect was applied: the documented safe resolution is to stop (or
		// to start a fresh reviewed request); the consumed approval itself
		// never dispatches again.
		executor := newMCPApprovalStubExecutor(mcpApprovalStubOutcome{
			Started: true,
			Unknown: true,
			Err:     errors.New("worker lost before reporting"),
		})
		token := &mcpApprovalToken{approved: true}

		if dispatch := invokeApprovalLifecycle(operation, token, executor); !dispatch.Dispatched || !dispatch.Outcome.Unknown {
			t.Fatalf("the approved request must dispatch once and report the unknown outcome, got %+v", dispatch)
		}
		retry := invokeApprovalLifecycle(operation, token, executor)
		if !retry.ReconcileRequired || retry.Dispatched {
			t.Fatalf("STOP CRITERION: an ambiguous retry must reconcile or stop safely, never re-dispatch under the same approval, got %+v", retry)
		}
		if retry.Observed.EffectsApplied != 0 {
			t.Fatalf("STOP CRITERION: the reconcile step must observe that no effect was applied, got %+v", retry.Observed)
		}
		if got := executor.observe(); got.Dispatches != 1 {
			t.Fatalf("STOP CRITERION: stopping safely must keep exactly the original dispatch, observed %+v", got)
		}
	})

	t.Run("confirmed-failure-before-effect-retries-under-fresh-approval", func(t *testing.T) {
		// A confirmed failure before any effect follows the documented
		// approval policy: nothing mutated, so a fresh reviewed request with
		// its own approval may dispatch again.
		executor := newMCPApprovalStubExecutor(
			mcpApprovalStubOutcome{Err: errors.New("preflight validation failed")},
			mcpApprovalStubOutcome{EffectCommitted: true},
		)
		first := invokeApprovalLifecycle(operation, &mcpApprovalToken{approved: true}, executor)
		if !first.Dispatched || first.Outcome.Err == nil || first.Outcome.EffectCommitted {
			t.Fatalf("the first dispatch must report the confirmed pre-effect failure, got %+v", first)
		}
		second := invokeApprovalLifecycle(operation, &mcpApprovalToken{approved: true}, executor)
		if !second.Dispatched {
			t.Fatalf("STOP CRITERION: a confirmed pre-effect failure may retry under a fresh approval, got %+v", second)
		}
		if got := executor.observe(); got.Dispatches != 2 || got.EffectsApplied != 1 {
			t.Fatalf("STOP CRITERION: each fresh approval dispatches exactly once, observed %+v", got)
		}
	})
}

// TestMCPApprovalAtomicSingleUseConsumption verifies that a per-invocation
// approval is consumed atomically exactly once (card 0429-034 acceptance:
// atomic consumption with a stubbed executor and deterministic concurrency
// assertions). Under a start barrier every racer reaches the gate at the same
// time: exactly one consumes the shared approval and dispatches the stubbed
// executor, and all losers receive the reconcile-or-stop obligation without a
// second execution. The CompareAndSwap consumption makes the single winner
// deterministic regardless of goroutine scheduling.
func TestMCPApprovalAtomicSingleUseConsumption(t *testing.T) {
	const operation = "app.pull"
	const racers = 8

	executor := newMCPApprovalStubExecutor(mcpApprovalStubOutcome{Started: true, EffectCommitted: true})
	token := &mcpApprovalToken{approved: true}

	var refused, dispatched, reconcile int64
	start := make(chan struct{})
	var wait sync.WaitGroup
	wait.Add(racers)
	for i := 0; i < racers; i++ {
		go func() {
			defer wait.Done()
			<-start // barrier: every racer reaches the gate at the same time
			switch dispatch := invokeApprovalLifecycle(operation, token, executor); {
			case dispatch.Refused:
				atomic.AddInt64(&refused, 1)
			case dispatch.Dispatched:
				atomic.AddInt64(&dispatched, 1)
			case dispatch.ReconcileRequired:
				atomic.AddInt64(&reconcile, 1)
			default:
				t.Errorf("unexpected dispatch result: %+v", dispatch)
			}
		}()
	}
	close(start)
	wait.Wait()

	if got := atomic.LoadInt64(&dispatched); got != 1 {
		t.Fatalf("STOP CRITERION: exactly one racer may dispatch under the shared approval, dispatched=%d", got)
	}
	if got := atomic.LoadInt64(&reconcile); got != racers-1 {
		t.Fatalf("STOP CRITERION: every losing racer must receive the reconcile-or-stop obligation, reconcile=%d", got)
	}
	if got := atomic.LoadInt64(&refused); got != 0 {
		t.Fatalf("STOP CRITERION: approved racers must pass the approval gate, refused=%d", got)
	}
	if got := executor.observe(); got.Dispatches != 1 || got.EffectsApplied != 1 {
		t.Fatalf("STOP CRITERION: the executor must show exactly the single authorized dispatch, observed %+v", got)
	}

	// Single-use beyond the race: the consumed approval stays consumed.
	after := invokeApprovalLifecycle(operation, token, executor)
	if !after.ReconcileRequired || after.Dispatched {
		t.Fatalf("STOP CRITERION: a consumed approval must never dispatch again, got %+v", after)
	}
	if got := executor.observe(); got.Dispatches != 1 {
		t.Fatalf("STOP CRITERION: the executor must keep exactly the single authorized dispatch, observed %+v", got)
	}
}

// mcpApprovalStubOutcome scripts what the stubbed executor reports for one
// dispatch. Started marks that execution began, so the effect may exist;
// EffectCommitted marks the confirmed mutation effect; Unknown marks an
// outcome whose terminal state is unknown after the start; Err is the
// terminal error, nil for a clean completion.
type mcpApprovalStubOutcome struct {
	Started         bool
	EffectCommitted bool
	Unknown         bool
	Err             error
}

// mcpApprovalStubExecutor is the stubbed mutation executor of the approval
// lifecycle regression. It counts every dispatch, consumes the scripted
// outcome per dispatch and exposes an observable state, so a retry can
// reconcile what actually happened instead of blindly re-dispatching.
type mcpApprovalStubExecutor struct {
	mu             sync.Mutex
	scripted       []mcpApprovalStubOutcome
	dispatches     int
	effectsApplied int
}

func newMCPApprovalStubExecutor(outcomes ...mcpApprovalStubOutcome) *mcpApprovalStubExecutor {
	return &mcpApprovalStubExecutor{scripted: append([]mcpApprovalStubOutcome(nil), outcomes...)}
}

func (e *mcpApprovalStubExecutor) dispatch() mcpApprovalStubOutcome {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.dispatches++
	var outcome mcpApprovalStubOutcome
	if len(e.scripted) > 0 {
		outcome = e.scripted[0]
		e.scripted = e.scripted[1:]
	}
	if outcome.EffectCommitted {
		e.effectsApplied++
	}
	return outcome
}

func (e *mcpApprovalStubExecutor) observe() mcpApprovalStubObservation {
	e.mu.Lock()
	defer e.mu.Unlock()
	return mcpApprovalStubObservation{Dispatches: e.dispatches, EffectsApplied: e.effectsApplied}
}

// mcpApprovalStubObservation is the executor state a reconcile step inspects
// after an ambiguous outcome.
type mcpApprovalStubObservation struct {
	Dispatches     int
	EffectsApplied int
}

// mcpApprovalToken is one request's per-invocation approval. It is consumed
// atomically exactly once: the consuming request dispatches, and any later
// presentation of the same consumed approval must reconcile or stop instead
// of dispatching a second execution.
type mcpApprovalToken struct {
	approved bool
	consumed atomic.Bool
}

func (tok *mcpApprovalToken) consume() bool {
	return tok.consumed.CompareAndSwap(false, true)
}

// mcpApprovalDispatch is the outcome of one lifecycle invocation.
type mcpApprovalDispatch struct {
	// Refused: the production approval gate failed closed before any dispatch.
	Refused bool
	// ApprovalError is the typed machine error of the refusal.
	ApprovalError *machine.Error
	// ReconcileRequired: this request's approval was already consumed by an
	// earlier request whose outcome stayed unknown. The documented policy is
	// to reconcile the original operation or stop safely; the lifecycle never
	// dispatches a second execution under the same approval. Observed is the
	// executor state the reconcile step inspects.
	ReconcileRequired bool
	Observed          mcpApprovalStubObservation
	// Dispatched: the stubbed executor ran exactly once for this request.
	Dispatched bool
	Outcome    mcpApprovalStubOutcome
}

// invokeApprovalLifecycle runs the documented per-invocation approval lifecycle
// for one request: the production approval gate fails closed before any
// dispatch, the request's approval is then consumed atomically exactly once,
// and only the consuming request dispatches the stubbed executor.
func invokeApprovalLifecycle(operation string, tok *mcpApprovalToken, executor *mcpApprovalStubExecutor) mcpApprovalDispatch {
	if err := applicationlifecycle.RequireApproval(operation, tok.approved); err != nil {
		var typed *machine.Error
		if !errors.As(err, &typed) {
			panic("the production approval gate must return a typed machine error: " + err.Error())
		}
		return mcpApprovalDispatch{Refused: true, ApprovalError: typed}
	}
	if !tok.consume() {
		return mcpApprovalDispatch{ReconcileRequired: true, Observed: executor.observe()}
	}
	return mcpApprovalDispatch{Dispatched: true, Outcome: executor.dispatch()}
}
