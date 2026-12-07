package service

import (
	"strings"

	"github.com/jrullan/ducklab/internal/runlog"
)

// The next-actions contract: the engine states what is legal, clients render
// buttons from lists.
//
// This generalizes what bug.NextFrom already proved. Before it, every client
// surface encoded the loop's rules by hand — "paused at a gate means Accept",
// "todo means Build it", "failed means relaunch" — and every one of those
// rules was wrong at least once in the first real project: Accept offered on a
// triage it could not apply, a remove button that the engine refused after the
// click, a bug state with no button at all. An action the engine did not offer
// cannot render; one it offers cannot be missing. (docs/ux-evaluation.md §5.4)

// runNext lists what a person may legally do to a run, in the order a client
// should offer them.
//
// Derived on read, never persisted: the stored copy in state.json is ignored
// and overwritten, so it can never go stale against these rules.
func runNext(r *runlog.Run) []string {
	if r == nil {
		return nil
	}
	// Acceptance is durable authority, even if an older or racing client left
	// a stale paused/gate status behind. Never expose Accept or Reject once the
	// record says work landed; recovery repairs the stored status from Git.
	if r.Accepted {
		switch r.Stage {
		case "intake":
			return []string{"run_spec"}
		case "spec":
			return []string{"run_plan"}
		}
		if failedPush(r) {
			return []string{"push"}
		}
		return nil
	}
	if r.Status == "failed" && coordinatorInterrupted(r) {
		return []string{"resume"}
	}
	switch r.Status {
	case "running", "queued":
		return []string{"abort"}
	case "paused":
		switch r.PendingKind {
		case "question":
			return []string{"answer", "abort"}
		case "engine_restart", "engine_shutdown":
			// The states RunResume accepts, and nothing else: a human gate is
			// answered, not continued.
			return []string{"resume", "abort"}
		case "chat":
			if coordinatorInterrupted(r) {
				return []string{"resume", "reply", "end", "abort"}
			}
			// The conversation waits for the person's next message — or its
			// proper ending, which is "we are done here", not an abort.
			return []string{"reply", "end", "abort"}
		case "budget":
			// A budget pause is not recoverable until the cap that caused it
			// has actually been removed. Advertising Resume before then made
			// every click re-enter the strategy and hit the same ceiling again.
			if _, binding := bindingBudgetCap(r); binding {
				return []string{"abort"}
			}
			fallthrough
		case "provider", "error", "history_duration":
			// Stopped by its own ceiling, a provider that went away, or any
			// error at all — work intact either way, because no error may
			// discard work automatically. Fix what needs fixing and resume;
			// or abort. Build and test re-enter their strategy from the
			// record; document stages re-enter through the request persisted
			// beside them — a rule written before that machinery existed
			// kept offering a paused plan "resumible" prose and an
			// abort-only menu.
			switch r.Stage {
			case "build", "test", "intake", "spec", "plan", "triage":
				// A triage resumes with the bugs it has not finished (B-522).
				return []string{"resume", "abort"}
			}
			return []string{"abort"}
		case "gate":
			// A rebase conflict is deliberately not an agent retry. The failed
			// integration has already been rolled back, so the choices are to
			// retry acceptance against the latest default head or discard it.
			if _, conflict := r.PendingData["conflicting_files"]; conflict {
				return []string{"accept", "reject"}
			}
			var out []string
			// A FAILED verdict has nothing to accept; offering the button and
			// disabling it is the client's courtesy, offering the action is not
			// the engine's.
			if r.Verdict != "FAILED" && stringValueAny(r.PendingData["review_verdict"]) != "request-changes" {
				out = append(out, "accept")
			}
			// Only a document can be sent back with a note; code runs are
			// accepted or rejected, and "almost" for code is a new run.
			switch r.Stage {
			case "intake", "spec", "plan", "release":
				// A release's draft is a document like any stage's: the
				// person could accept or abort, but not say "almost".
				out = append(out, "request_changes")
			}
			return append(out, "reject")
		}
		return []string{"abort"}
	default:
		// Done and failed are endings for task runs. Relaunching travels on
		// the task's own list; accepted stage transitions were handled above.
		return nil
	}
}

// bindingBudgetCap returns the cap named by a budget pause while that cap is
// still standing. New records carry the machine-readable name; the failure
// fallback keeps runs written by older engines recoverable after upgrade.
func bindingBudgetCap(r *runlog.Run) (string, bool) {
	if r == nil || r.PendingKind != "budget" {
		return "", false
	}
	cap := stringValueAny(r.PendingData["binding_cap"])
	if cap == "" {
		cap = budgetCapFromFailure(r.Failure)
	}
	switch cap {
	case "tokens":
		return cap, r.Budget.Limit.Tokens > 0
	case "usd":
		return cap, r.Budget.Limit.USD > 0
	case "turns":
		return cap, r.Budget.Limit.Turns > 0
	case "wallclock":
		return cap, r.Budget.Limit.WallclockS > 0
	default:
		return "", false
	}
}

func budgetCapFromFailure(failure string) string {
	lower := strings.ToLower(failure)
	switch {
	case strings.Contains(lower, "wallclock"):
		return "wallclock"
	case strings.Contains(lower, "token budget"):
		return "tokens"
	case strings.Contains(lower, "turn budget"):
		return "turns"
	case strings.Contains(lower, "budget") && strings.Contains(lower, "$"):
		return "usd"
	default:
		return ""
	}
}

// failedPush reports whether an accepted run's publication under the on_accept
// policy failed: the commit is durable locally but did not reach the remote, so
// the push door is the retry. It never fires for a successful publication (B-266).
func failedPush(r *runlog.Run) bool {
	for _, receipt := range r.RemoteReceipts {
		if action, _ := receipt["action"].(string); action == "push" {
			if status, _ := receipt["status"].(string); status == "failed" {
				return true
			}
		}
	}
	if r.Warning != "" {
		return strings.Contains(r.Warning, "push failed")
	}
	return false
}

// taskNextActions lists what a person may legally start from a task.
//
// gateMode is the project's verify mode: writing a test first is only offered
// where a test changes something the gate can see. removable reflects
// TaskRemove's own guard — no accepted run, none still open — so the button
// and the refusal can never disagree. testFailed says the run that blocked
// the task was the TEST phase itself.
func taskNextActions(status, gateMode string, removable, depsWaiting, testReady, testFailed, buildOnly bool) []string {
	var out []string
	switch status {
	case "todo", "blocked":
		// Two different "blocked" live under one status, and they earn
		// different actions. A task whose last run failed is retryable — run
		// is the point. A task waiting on unaccepted dependencies is not:
		// offering run there let T-023 start and get ACCEPTED while T-022,
		// which it depended on, had never passed — the model invented the
		// thing it depended on, and the plan's ordering meant nothing.
		if !depsWaiting {
			// The order IS the workflow, and clients render it as given. On a
			// tests-gated task with no committed test, TDD is the front door:
			// write the failing definition of done first, then build against
			// it. The board used to show Test first at the bottom of the rail
			// — an afterthought placement for the step meant to come first.
			//
			// A blocked task earns the front door back when what failed was
			// the TEST phase: "retry by building" is right after a failed
			// build, and wrong about a test that never landed — an aborted
			// test-first left the person with no way to restart the chain
			// they had asked for.
			// The triager judged this fix unverifiable by automated test —
			// visual, cosmetic, config — so the front door is the build and
			// the honest reviewer is eyes. test_first stays offered: the
			// recommendation is one click to overrule.
			if buildOnly {
				out = append(out, "run")
				if gateMode == "tests" {
					out = append(out, "test_first")
				}
			} else if gateMode == "tests" && !testReady && (status == "todo" || testFailed) {
				out = append(out, "test_first", "run")
			} else {
				out = append(out, "run")
				// A committed test awaiting its build is a promise, and a
				// promise has two exits: keep it (run, above) or withdraw it.
				// Without the second, a chain whose build kept failing held
				// the project's queue with git surgery as the only escape.
				if testReady {
					out = append(out, "retire_test")
				}
				if gateMode == "tests" {
					out = append(out, "test_first")
				}
			}
		}
		if removable {
			// Work may have landed through a PR or a manual commit rather than a
			// Ducklab run. That is a lawful completion path, but only while no
			// dependency is still waiting; TaskLand enforces the same guard.
			if !depsWaiting {
				out = append(out, "land")
			}
			out = append(out, "remove")
		} else if !depsWaiting {
			out = append(out, "land")
		}
	case "accepted":
		// A decision can be regretted: reviewing reads the commit, building
		// again starts a new run against work that is already done.
		out = append(out, "review", "run")
	case "in_progress", "review":
		// The action lives on the run: watch it, abort it, or decide its gate.
	}
	return out
}
