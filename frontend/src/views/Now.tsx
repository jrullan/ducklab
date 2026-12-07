/**
 * Now: the inbox. The first screen, because for one person it answers the only
 * question that matters on arrival — what needs me?
 *
 * The structural fact of solo use is that the human is the scarcest resource
 * in the system and the only one that cannot be parallelised. Runs take
 * minutes and run unattended. This screen is a query over state the store
 * already holds: decisions first, failures with their next step, live work
 * with live spend, and — when the queue is empty — what is ready to start,
 * because "nothing needs me" and "what should I do next" are the same moment.
 */
import { useEffect, useRef, useState } from "react";
import type { Bug, Duckling, EngineClient, NextStep, ProjectLifecycle, Run, Task, RosterEntry, TraceError } from "../api/client";
import { CoordinatorLauncher, coordinatorStatus, projectCoordinator } from "../components/Coordinator";
import { LifecycleStrip } from "../components/LifecycleStrip";
import { useRuns, pendingForHuman, pendingApprovals } from "../store/runs";
import { PendingApprovals } from "../components/ApprovalRequests";
import type { LiveSpend } from "../store/runs";
import { StatusChip } from "../components/StatusChip";
import { reviseRun, revisesDocument } from "../lib/retry";
import { acceptAndSettle } from "../lib/accept";
import { WaitingCard } from "../components/WaitingCard";
import { PlanCard } from "../components/PlanCard";
import { pickedSeats, RunLauncher, type LaunchOpts, type ModeEstimates, type PhaseConfig } from "../components/RunLauncher";
import { TddLaunch } from "../components/TddLaunch";
import { EmptyState } from "../components/EmptyState";
import { VerificationLedger } from "../components/VerificationLedger";
import { NextStepCards } from "../components/NextStepCards";
import { duration, moneyOrZero, tokens, waitingFor } from "../lib/format";
import { runLabel } from "../lib/runview";
import { runStatusRole } from "../lib/colors";
import { routeHref } from "../app/routes";
import { idleBugs, tasksInFlight, type IdleBug } from "../lib/bugwork";
import { ContextStrip, PageHeader } from "../components/PageShell";


export function Now({ client, projectId }: { client: EngineClient; projectId: string }) {
  const runs = useRuns((s) => s.runs);
  const coordinator = projectCoordinator(runs, projectId);
  const spend = useRuns((s) => s.spend);
  const acceptState = useRuns((s) => s.acceptState);

  const [next, setNext] = useState<Task | null>(null);
  const [nextSteps, setNextSteps] = useState<NextStep[]>([]);
  const [lifecycle, setLifecycle] = useState<ProjectLifecycle | null>(null);
  const [fleet, setFleet] = useState<Duckling[]>([]);
  const [roster, setRoster] = useState<RosterEntry[]>([]);
  const [testRoster, setTestRoster] = useState<RosterEntry[]>([]);
  const [preferred, setPreferred] = useState<Record<string, string[]>>({});
  const [buildMode, setBuildMode] = useState("solo");
  const [testMode, setTestMode] = useState("solo");
  const [estimates, setEstimates] = useState<ModeEstimates>({});
  const [started, setStarted] = useState<string | null>(null);
  // Reports whose fix landed. "Verified" is the one judgement a run must not
  // make for a person — the gate that passed may be a syntax check — but the
  // system never ASKED for it either: a bug reached fixed and sat there unless
  // the person remembered the bugs board existed. The question belongs in the
  // queue of questions.
  const [bugs, setBugs] = useState<Bug[]>([]);
  const [failure, setFailure] = useState<string | null>(null);
  const [plan, setPlan] = useState<import("../api/client").Artifact | null>(null);
  const [planTrace, setPlanTrace] = useState<TraceError[]>([]);
  // Runs can change several times while an artifact request is in flight
  // (notably accept-plan followed immediately by start-task). Do not let the
  // older response put a consumed proposal back into Now.
  const planRequest = useRef(0);

  useEffect(() => {
    if (!projectId) return;
    client.taskNext(projectId).then(setNext).catch(() => setNext(null));
    if (typeof client.artifact === "function" && typeof client.traceCheck === "function") {
      const request = ++planRequest.current;
      Promise.all([client.artifact(projectId, "plan"), client.traceCheck(projectId)])
        .then(([artifact, trace]) => {
          if (request !== planRequest.current) return;
          setPlan(artifact.proposal ? artifact : null);
          setPlanTrace(trace.errors ?? []);
        })
        .catch(() => {
          if (request !== planRequest.current) return;
          setPlan(null);
          setPlanTrace([]);
        });
    }
    client.projectNext(projectId).then(setNextSteps).catch(() => setNextSteps([]));
    // Refreshed with runs, so a decision moves the road the moment it lands.
    if (typeof client.projectStatus === "function") {
      client.projectStatus(projectId).then((st) => setLifecycle(st.lifecycle ?? null)).catch(() => setLifecycle(null));
    }
    client
      .bugs(projectId)
      .then((all) => setBugs(all))
      .catch(() => setBugs([]));
    client.ducklings().then(setFleet).catch(() => setFleet([]));
    client
      .modeDefaults()
      .then((d) => {
        setPreferred(d.ducklings ?? {});
        setBuildMode(d.build_mode || "solo");
        setTestMode(d.test_mode || "solo");
      })
      .catch(() => setPreferred({}));
    void (async () => {
      try {
        const rep = await client.report(projectId, "mode");
        const est: ModeEstimates = {};
        for (const row of rep.rows) {
          est[row.key] = { usd: row.cost_usd, runs: row.runs };
        }
        setEstimates(est);
      } catch {
        setEstimates({});
      }
    })();
  }, [client, projectId, runs]);

  const list = Object.values(runs);
  // Conversations are records, not inbox work, once they have ended for any
  // reason. Keep terminal chats out of the source list so no classification
  // (including a future one) can accidentally put a dead conversation in Now.
  const nowList = list.filter((r) => !isTerminalChat(r));
  const waiting = pendingForHuman(Object.fromEntries(nowList.map((r) => [r.id, r]))).sort((a, b) =>
    (a.pending_since ?? "").localeCompare(b.pending_since ?? ""),
  );
  const active = nowList.filter((r) => r.status === "running" || r.status === "queued");
  const failures = actionableFailures(nowList);

  // A pending run owns its decision. The guide may describe the same run and
  // the artifact endpoint may expose the same proposal; neither is a second
  // decision. Keep the standalone plan card only for an orphan proposal whose
  // producing run is no longer waiting.
  const waitingIDs = new Set(waiting.map((run) => run.id));
  const planRunID = plan?.proposal?.run_id ?? plan?.run_id;
  const standalonePlan = !!plan?.proposal && (!planRunID || !waitingIDs.has(planRunID));
  // B-458: a gate offer is a decision with its own button, not navigation.
  const gateOffer = nextSteps.find((step) => step.id === "adopt-gate");
  const [gateBusy, setGateBusy] = useState(false);
  const [gateError, setGateError] = useState<string | null>(null);
  const adoptGate = () => {
    setGateBusy(true);
    setGateError(null);
    client
      .projectGateAdopt(projectId)
      .then(() => client.projectNext(projectId).then(setNextSteps))
      .catch((e) => setGateError(e instanceof Error ? e.message : String(e)))
      .finally(() => setGateBusy(false));
  };
  const actionSteps = nextSteps.filter((step) => {
    if (step.id === "adopt-gate") return false;
    // taskNext owns the one-click launcher below. ProjectNext describes the
    // same task as navigation; rendering both produced two doors, two cost
    // figures and no clear primary action.
    if (step.kind === "task" && next && step.ref === next.id) return false;
    if (step.kind !== "run" || !step.ref) return true;
    if (waitingIDs.has(step.ref)) return false;
    // Conversations remain reachable from Runs. They are not decisions and a
    // five-hour-old reply invitation must not masquerade as current work.
    return runs[step.ref]?.stage !== "chat";
  });

  const toVerify = bugs.filter((b) => b.status === "fixed");
  // A report sent back after its fix landed, with nothing running for it. The
  // person said "still broken", and then the system said nothing at all: the
  // verify card only exists at fixed, in_progress reads as "being worked on",
  // and nobody was working on it. The reopened state is a queue item — the
  // next act is new work — or it is a silence shaped like progress.
  // TI-36X B-003: reading task_id alone called a split report "reopened"
  // while its second task waited at the gate; idleBugs reads every task.
  const idle = idleBugs(bugs, tasksInFlight(nowList));
  const reopenedCount = idle.filter((item) => item.kind === "reopened").length;
  const stalledCount = idle.length - reopenedCount;
  // The task's own last mode, else a sibling's from the same report, else
  // the project's build default — a split's second half has never run.
  const lastModeFor = (item: IdleBug & { kind: "remaining" }) => {
    const latest = (ids: string[]) =>
      nowList
        .filter((r) => ids.includes(r.task_id))
        .sort((a, b) => (b.started_at ?? "").localeCompare(a.started_at ?? ""))[0]?.mode;
    return latest([item.task]) ?? latest((item.bug.tasks ?? []).map((t) => t.id)) ?? buildMode;
  };

  const quiet =
    waiting.length === 0 && !standalonePlan && failures.length === 0 && toVerify.length === 0 && idle.length === 0;
  const waitingCount = waiting.length + (standalonePlan ? 1 : 0);
  // B-530: an agent waiting on the person's approval is a decision like any
  // gate — counted, and listed first.
  const approvals = pendingApprovals(runs);
  const attentionCount = waitingCount + approvals.length + toVerify.length + failures.length + idle.length;

  // The launcher seeds its seats from the PROJECT's resolved roster for the
  // mode it will run, never from the global saved line-up: a global default
  // seeded as a pick travelled as an explicit request and overrode the
  // project's pins (B-394). Each phase resolves its own mode.
  useEffect(() => {
    if (typeof client.roster !== "function") return;
    let live = true;
    client.roster(projectId, buildMode).then((r) => { if (live) setRoster(r.entries); }).catch(() => { if (live) setRoster([]); });
    client.roster(projectId, testMode).then((r) => { if (live) setTestRoster(r.entries); }).catch(() => { if (live) setTestRoster([]); });
    return () => { live = false; };
  }, [client, projectId, buildMode, testMode]);

  const launch = async (opts: LaunchOpts) => {
    if (!next) return;
    setFailure(null);
    try {
      const run = await client.runStart(projectId, next.id, opts);
      setStarted(run.id);
    } catch (e) {
      setFailure(e instanceof Error ? e.message : String(e));
    }
  };

  // The suggested task deserves the same front door the board gives it: the
  // chain, not a bare Run. Same component, same defaults, same one click.
  const launchTdd = async (test: PhaseConfig, build: PhaseConfig) => {
    if (!next) return;
    setFailure(null);
    try {
      // Only hand-made picks travel, keyed by role; the roster seats the
      // launcher shows stay out of the request so the engine resolves them
      // (the same contract the Board rail uses; B-394).
      const run = await client.testStart(projectId, next.id, "", {
        thenBuild: true,
        testMode: test.mode,
        testDucklings: [],
        testSeats: pickedSeats(test.mode, test),
        mode: build.mode,
        ducklings: [],
        seats: pickedSeats(build.mode || buildMode, build),
        maxTokens: build.maxTokens,
        agentTurns: build.agentTurns,
        note: build.note,
      });
      setStarted(run.id);
    } catch (e) {
      setFailure(e instanceof Error ? e.message : String(e));
    }
  };
  const launchTestOnly = async (test: PhaseConfig) => {
    if (!next) return;
    setFailure(null);
    try {
      const run = await client.testStart(projectId, next.id, "", {
        thenBuild: false,
        testMode: test.mode,
        testDucklings: [],
        testSeats: pickedSeats(test.mode, test),
        note: test.note,
      });
      setStarted(run.id);
    } catch (e) {
      setFailure(e instanceof Error ? e.message : String(e));
    }
  };

  return (
    <div className="relative mx-auto max-w-5xl space-y-4 p-4" data-testid="now-view">
      <PageHeader
        eyebrow="Your attention"
        title="Now"
        subtitle="What needs you, what is moving, and the one clearest next step."
      />
      {coordinator ? <a href={routeHref({ name: "coordinator" })} className="flex items-center justify-between rounded-card border border-hairline p-3 hover:bg-surface2">
        <span className="font-medium">Open project coordinator</span><span className="text-sm text-ink-secondary">{coordinatorStatus(coordinator)}</span>
      </a> : null}
      {projectId && <CoordinatorLauncher key={projectId} client={client} projectId={projectId} />}
      <ContextStrip tone={attentionCount > 0 ? "attention" : "neutral"}>
        <div aria-live="polite" className="flex flex-wrap items-center gap-x-5 gap-y-1 text-ink-secondary">
          {attentionCount === 0 ? (
            <span className="font-medium text-good" data-testid="now-clear">✓ No decisions waiting</span>
          ) : (
            <>
              {approvals.length > 0 && <span><strong className="font-medium text-ink" data-testid="now-approvals-count">{approvals.length}</strong> approval {approvals.length === 1 ? "request" : "requests"}</span>}
              {waitingCount > 0 && <span><strong className="font-medium text-ink" data-testid="now-waiting-count">{waitingCount}</strong> waiting for you</span>}
              {toVerify.length > 0 && <span><strong className="font-medium text-ink">{toVerify.length}</strong> to verify</span>}
              {failures.length > 0 && <span><strong className="font-medium text-critical">{failures.length}</strong> failed</span>}
              {reopenedCount > 0 && <span><strong className="font-medium text-serious" data-testid="now-reopened-count">{reopenedCount}</strong> reopened</span>}
              {stalledCount > 0 && <span><strong className="font-medium text-serious" data-testid="now-stalled-count">{stalledCount}</strong> with nothing running</span>}
            </>
          )}
          {active.length > 0 && <span><strong className="font-medium text-ink">{active.length}</strong> in progress</span>}
        </div>
      </ContextStrip>

      {lifecycle && <LifecycleStrip lifecycle={lifecycle} />}

      {/* Decisions are the reason this page exists; they precede ambient
          activity, matching the page's stated hierarchy. */}
      {standalonePlan && plan?.proposal && (
        <PlanCard
          artifact={plan}
          traceErrors={planTrace}
          onApprove={() => void client.promote(projectId, "plan").then(() => setPlan(null)).catch(() => {})}
          onChanges={() => void client.artifactDiscard(projectId, "plan").then(() => setPlan(null)).catch(() => {})}
        />
      )}

      <PendingApprovals client={client} items={approvals} />

      {waiting.length > 0 && (
        <section data-testid="now-waiting">
          <h2 className="text-sm font-medium text-ink">Waiting for you</h2>
          <ul className="mt-2 space-y-2">
            {waiting.map((r) => (
              <WaitingCard
                key={r.id}
                client={client}
                run={r}
                accepting={acceptState[r.id]?.kind === "pending"}
                // The store carries the accept's state through an in_progress
                // answer to its settled outcome (B-529).
                onAccept={() => void acceptAndSettle(client, r.id).catch(() => {})}
                onReject={() => void client.reject(r.id).catch(() => {})}
                onAbort={() => void client.abort(r.id).catch(() => {})}
                // The same revision RunView sends (B-517): one module decides
                // which door a document's note goes through.
                onRequestChanges={revisesDocument(r)
                  ? async (note) => {
                    await reviseRun(client, r, note);
                  }
                  : undefined}
                acceptError={(() => {
                  const st = acceptState[r.id];
                  return st?.kind === "error" ? st.message : undefined;
                })()}
              />
            ))}
          </ul>
        </section>
      )}

      {toVerify.length > 0 && (
        <section className="mt-4" data-testid="now-verify">
          <h2 className="text-sm font-medium text-ink">Fixed — did it actually answer the report?</h2>
          <div className="mt-2">
            <VerificationLedger
              bugs={toVerify}
              client={client}
              projectId={projectId}
              onMoved={(id, status) =>
                setBugs((cur) =>
                  status === "verified"
                    ? cur.filter((x) => x.id !== id)
                    : cur.map((x) => (x.id === id ? { ...x, status } : x)),
                )
              }
            />
          </div>
        </section>
      )}

      {idle.length > 0 && (
        <section className="mt-4" data-testid="now-reopened">
          <h2 className="text-sm font-medium text-ink">Still open — nothing is running for these</h2>
          <ul className="mt-2 space-y-2">
            {idle.map((item) => (
              <IdleBugCard
                key={item.bug.id}
                item={item}
                mode={item.kind === "remaining" ? lastModeFor(item) : ""}
                client={client}
                projectId={projectId}
                onMoved={(id, status) => setBugs((cur) => cur.map((x) => (x.id === id ? { ...x, status } : x)))}
              />
            ))}
          </ul>
        </section>
      )}

      {failures.length > 0 && (
        <section className="mt-4" data-testid="now-failures">
          <h2 className="text-sm font-medium text-ink">Failed, awaiting your call</h2>
          <ul className="mt-2 space-y-2">
            {failures.map((r) => (
              <li key={r.id} data-testid="now-failure" className="rounded-card border border-critical p-3">
                <div className="flex flex-wrap items-baseline gap-2">
                  <a href={routeHref({ name: "run", id: r.id })} className="text-ink underline">
                    {runLabel(r)}
                  </a>
                  <StatusChip role="critical" label={r.verdict === "ABORTED" ? "aborted" : "failed"} />
                  <span className="text-xs text-ink-muted">
                    {r.ended_at ? waitingFor(r.ended_at) + " ago" : ""}
                  </span>
                </div>
                {r.failure && (
                  <p className="mt-1 truncate text-sm text-ink-secondary" title={r.failure}>
                    {r.failure.split("\n")[0]}
                  </p>
                )}
                <p className="mt-1 text-xs text-ink-muted">
                  Open it to see what it did and run it again with changed settings.
                </p>
              </li>
            ))}
          </ul>
        </section>
      )}

      {gateOffer && (
        <section className="rounded-card border border-warning bg-surface1 p-4" data-testid="now-adopt-gate">
          <h2 className="text-xs font-medium uppercase tracking-wide text-ink-muted">Your project can be verified now</h2>
          <p className="mt-1 text-sm text-ink">
            Adopt <code className="font-mono">{gateOffer.ref}</code> as the project gate? Until a gate exists every
            run ends <strong>UNVERIFIED</strong>.
          </p>
          {/* The engine says what it found (a test, build or lint command);
              a card that always said "tests exist" misdescribed the others. */}
          <p className="mt-1 text-xs text-ink-secondary" data-testid="now-adopt-gate-reason">{gateOffer.reason}.</p>
          <p className="mt-1 text-xs text-ink-secondary">
            The gate runs after each run&apos;s changes and decides PASSED or FAILED. Adopting it changes what later
            verdicts mean, so Ducklab never does it on its own. You can change it any time in the project&apos;s
            settings.
          </p>
          <div className="mt-3 flex items-center gap-3">
            <button
              type="button"
              onClick={adoptGate}
              disabled={gateBusy}
              data-testid="now-adopt-gate-button"
              className="rounded border border-good px-3 py-1 text-xs text-good disabled:opacity-40"
            >
              {gateBusy ? "Adopting…" : "Adopt this gate"}
            </button>
            <a href={routeHref({ name: "projects" })} className="text-xs text-ink-muted underline">
              Choose a different command
            </a>
          </div>
          {gateError && <p className="mt-2 text-xs text-critical" data-testid="now-adopt-gate-error">{gateError}</p>}
        </section>
      )}

      {/* Running work is ambient context, not a decision. Give it enough
          information to decide whether to open it without turning Now into
          the full monitoring view. */}
      {active.length > 0 && (
        <section data-testid="now-running">
          <h2 className="text-sm font-medium text-ink">In progress</h2>
          <ul className="mt-2 space-y-2">
            {active.map((r) => (
              <RunningRow key={r.id} run={r} live={spend[r.id]} />
            ))}
          </ul>
        </section>
      )}

      {quiet && actionSteps.length > 0 && <NextStepCards
        steps={actionSteps}
        costFor={(step) => {
          // When there is no taskNext launcher, this card is the only cost
          // surface. Report rows are totals, so always divide by sample count.
          if (step.kind !== "task" || (step.id !== "test-first" && step.id !== "build")) return undefined;
          const history = estimates[buildMode];
          if (!history || history.runs <= 0) return undefined;
          return `opens ${buildMode} · ~${moneyOrZero(history.usd / history.runs)} per run (${history.runs} samples)`;
        }}
      />}

      {/* Overview's job, absorbed when it retired (docs/ux-evaluation.md
          phase 3): cost as ambient information rather than a report consulted
          after the money is gone. Spend used to be a prop there, and the one
          caller passed zero. */}
      {quiet && (
        <section className="mt-4" data-testid="now-quiet">
          {active.length === 0 && list.length === 0 && !next && actionSteps.length === 0 && (
            <EmptyState message="No runs yet. Start below, or plan the work from Documents." />
          )}
          {next ? (
            <div className="rounded-card border border-hairline bg-surface1 p-4" data-testid="now-next">
              <h2 className="text-xs font-medium uppercase tracking-wide text-ink-muted">Ready when you are</h2>
              <p className="mt-1 text-md font-medium text-ink">
                <span className="font-mono">{next.id}</span> — {next.title}
              </p>
              {active.length > 0 && (
                <p className="mt-1 text-xs text-ink-secondary" data-testid="now-parallel-note">
                  {active.some((run) => run.stage === "intake" || run.stage === "spec" || run.stage === "plan")
                    ? `Ready under the currently accepted plan. A ${active.find((run) => run.stage === "intake" || run.stage === "spec" || run.stage === "plan")!.stage} run is also active; review it first if it may change this task.`
                    : "Available alongside current work; Ducklab will queue it automatically if the project is held."}
                </p>
              )}
              <div className="mt-3">
                {(next.next ?? [])[0] === "test_first" ? (
                  <TddLaunch
                    key={`${testMode}:${buildMode}`}
                    ducklings={fleet}
                    preferred={preferred}
                    phaseDefaults={{ build: buildMode, test: testMode }}
                    estimates={estimates}
                    busy={false}
                    embedded
                    testRoster={testRoster}
                    buildRoster={roster}
                    onTdd={(t, b) => void launchTdd(t, b)}
                    onTestOnly={(t) => void launchTestOnly(t)}
                    onBuildOnly={(b) =>
                      void launch({ mode: b.mode, ducklings: [], seats: pickedSeats(b.mode || buildMode, b), maxTokens: b.maxTokens, agentTurns: b.agentTurns, note: b.note })
                    }
                  />
                ) : (
                  <RunLauncher
                    key={buildMode}
                    ducklings={fleet}
                    initialMode={buildMode}
                    preferred={preferred}
                    estimates={estimates}
                    label={`Run ${next.id}`}
                    roster={roster}
                    initiallyOpen={false}
                    onLaunch={(opts) => void launch(opts)}
                  />
                )}
              </div>
              {started && (
                <a
                  href={routeHref({ name: "run", id: started })}
                  data-testid="now-started"
                  className="text-xs text-ink underline"
                >
                  watch {started}
                </a>
              )}
              {failure && (
                <p className="text-xs text-critical" data-testid="now-launch-error">
                  {failure}
                </p>
              )}
            </div>
          ) : (
            nowList.length > 0 && actionSteps.length === 0 && (
              <p className="mt-1 text-xs text-ink-muted" data-testid="now-all-done">
                Nothing is ready to start either: everything is done, running, or waiting
                on something.
              </p>
            )
          )}
        </section>
      )}
      <NowFooter runs={nowList} />
    </div>
  );
}

/** A completed conversation is history regardless of how it terminated. */
function isTerminalChat(run: Run): boolean {
  if (run.stage !== "chat") return false;
  return new Set(["done", "failed", "aborted", "canceled", "cancelled", "ended"]).has(String(run.status).toLowerCase());
}

/** Failures worth acting on: the LATEST run of its task or stage, still failed,
 * for work that was never subsequently accepted. An old failure whose task a
 * later run completed is history, and history lives in Records — showing it
 * here would offer redoing finished work. */
function actionableFailures(list: Run[]): Run[] {
  const latest = new Map<string, Run>();
  // The docstring's promise, at last kept: T-101's accepted build was
  // followed a minute later by a redundant run someone aborted, and that
  // corpse sat in the inbox for eight hours "awaiting your call" — over
  // work already committed to the tree.
  const settled = new Set<string>();
  for (const r of list) {
    const key = r.task_id || r.stage || r.id;
    if (r.accepted) settled.add(key);
    const cur = latest.get(key);
    if (!cur || (r.started_at ?? "") > (cur.started_at ?? "")) {
      latest.set(key, r);
    }
  }
  return [...latest.values()]
    .filter((r) => r.status === "failed" && r.verdict !== "ABORTED" && r.stage !== "chat" && !settled.has(r.task_id || r.stage || r.id))
    .sort((a, b) => (b.ended_at ?? "").localeCompare(a.ended_at ?? ""));
}


/** A live run with its live spend: cost as ambient information, not a report
 * consulted after the money is gone. */
function RunningRow({ run, live }: { run: Run; live?: LiveSpend }) {
  const title = run.task_id
    ? `${run.stage === "test" ? "Testing" : run.stage === "review" ? "Reviewing" : "Building"} ${run.task_id}`
    : run.stage === "intake"
      ? "Drafting the requirements"
      : run.stage === "spec"
        ? "Drafting the specification"
        : run.stage === "plan"
          ? "Drafting the plan"
          : run.subject || runLabel(run);
  const ducklings = [...new Set(Object.values(run.roster ?? {}).filter(Boolean))];
  const elapsed = live?.wallclock_s !== undefined
    ? duration(live.wallclock_s * 1000)
    : run.started_at
      ? waitingFor(run.started_at)
      : "";
  return (
    <li data-testid="now-running-row" className="rounded-card border border-hairline bg-surface1 p-3">
      <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
        <StatusChip role={runStatusRole(run.status)} label={run.status === "running" ? "in progress" : run.status} />
        <span className="text-sm font-medium text-ink">{title}</span>
        <span className="text-xs text-ink-secondary">{run.mode}</span>
        {ducklings.length > 0 && <span className="text-xs text-ink-secondary">· {ducklings.slice(0, 2).join(" + ")}{ducklings.length > 2 ? ` +${ducklings.length - 2}` : ""}</span>}
        {elapsed && <span className="text-xs tabular-nums text-ink-muted">· {elapsed}</span>}
        <a href={routeHref({ name: "run", id: run.id })} className="ml-auto rounded border border-hairline px-2 py-1 text-xs text-ink hover:bg-surface2">
          Open run
        </a>
      </div>
      {run.status === "queued" && run.queued_reason && (
        <p className="mt-1 text-xs text-ink-secondary">{run.queued_reason === "engine at max_concurrent_runs" ? <a href="#/settings?section=engine" className="underline">{run.queued_reason}</a> : run.queued_reason}</p>
      )}
      {run.warning && (
        // A live run's warning — an unreadable reference (B-519), a context
        // that will not fit — is worth the person's eye before it finishes.
        <p className="mt-1 whitespace-pre-wrap break-words text-xs" data-testid="now-running-warning" style={{ color: "var(--status-serious)" }}>
          ⚠ {run.warning}
        </p>
      )}
      {live && (
        <p className="mt-1 text-xs tabular-nums text-ink-muted" data-testid="now-running-spend">
          {tokens(live.tokens)}{live.limit?.tokens ? ` / ${tokens(live.limit.tokens)} tokens` : " tokens"}
          {live.turns > 0 ? ` · ${live.turns} model ${live.turns === 1 ? "turn" : "turns"}` : ""}
          {` · ${moneyOrZero(live.usd)}`}
        </p>
      )}
    </li>
  );
}

function NowFooter({ runs }: { runs: Run[] }) {
  if (runs.length === 0) return null;
  // Today by the run's own start: one that began yesterday and finished this
  // morning was paid for yesterday.
  const today = new Date().toISOString().slice(0, 10);
  const spentToday = runs
    .filter((r) => (r.started_at ?? "").slice(0, 10) === today)
    .reduce((sum, r) => sum + (r.budget?.usd ?? 0), 0);
  const spentAll = runs.reduce((sum, r) => sum + (r.budget?.usd ?? 0), 0);
  const finished = runs.filter((r) => r.verdict !== "").length;
  const passed = runs.filter((r) => r.verdict === "PASSED").length;
  return (
    <details className="mt-4 border-t border-hairline pt-2 text-xs text-ink-muted" data-testid="now-footer">
      <summary className="cursor-pointer select-none hover:text-ink">Project history</summary>
      <p className="mt-1">
        Today {moneyOrZero(spentToday)} · project total {moneyOrZero(spentAll)}
        {finished > 0 && <> · {passed} of {finished} finished runs passed</>}
      </p>
      {finished > 0 && <p className="mt-1">All project history, including experimental and unsuccessful attempts.</p>}
    </details>
  );
}

/** A report nothing is running for, and the one act that moves it — which
 * depends on why it is idle (see IdleBug). Remaining work launches with the
 * task's last mode; the engine fills the mode's saved line-up, the same as any
 * launch that names no ducklings. */
function IdleBugCard({
  item,
  mode,
  client,
  projectId,
  onMoved,
}: {
  item: IdleBug;
  mode: string;
  client: EngineClient;
  projectId: string;
  onMoved: (id: string, status: string) => void;
}) {
  const [started, setStarted] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [failure, setFailure] = useState<string | null>(null);
  const { bug } = item;
  const act = (fn: () => Promise<unknown>) => {
    setBusy(true);
    setFailure(null);
    void fn()
      .catch((e) => setFailure(e instanceof Error ? e.message : String(e)))
      .finally(() => setBusy(false));
  };
  const accepted = (bug.tasks ?? []).filter((t) => t.current && t.status === "accepted").map((t) => t.id);
  const button = "rounded border border-hairline px-2 py-1 text-xs disabled:opacity-40";
  return (
    <li data-testid="now-reopened-card" data-kind={item.kind} className="rounded-card border border-serious p-3">
      <div className="flex flex-wrap items-baseline gap-2">
        <span className="font-mono text-ink">{bug.id}</span>
        <span className="text-sm text-ink-secondary">{bug.title}</span>
        <span className="text-xs text-ink-muted" data-testid="now-reopened-why">
          {item.kind === "reopened"
            ? "Its fix was accepted, and you sent the report back"
            : item.kind === "remaining"
              ? accepted.length > 0
                ? `${accepted.join(", ")} accepted; ${item.task} has not run`
                : `${item.task} has not run`
              : `${item.tasks.join(", ")} accepted, but the report is still in progress`}
        </span>
      </div>
      <div className="mt-2 flex items-center gap-2">
        {item.kind === "reopened" && (bug.needs_triage ? (
          // The engine refuses to promote a reopened report until a fresh
          // contract is written from the reopen evidence; rerunning the old
          // task would rebuild the fix that already failed.
          <button
            type="button"
            data-testid="now-reopened-triage"
            disabled={busy}
            onClick={() => act(() => client.triageBugs(projectId, bug.id).then((r) => setStarted(r.id)))}
            className={button}
          >
            Triage {bug.id} again
          </button>
        ) : (
          <a href={routeHref({ name: "board", tab: "bugs" })} data-testid="now-reopened-promote" className="text-xs text-ink underline">
            Make it a task — say what the previous fix missed
          </a>
        ))}
        {item.kind === "remaining" && (
          <button
            type="button"
            data-testid="now-reopened-run"
            disabled={busy}
            onClick={() => act(() => client.runStart(projectId, item.task, { mode }).then((r) => setStarted(r.id)))}
            className={button}
          >
            Run {item.task} ({mode})
          </button>
        )}
        {item.kind === "unsettled" && (bug.next ?? []).includes("fixed") && (
          <button
            type="button"
            data-testid="now-reopened-fixed"
            disabled={busy}
            onClick={() => act(() => client.moveBug(projectId, bug.id, "fixed").then(() => onMoved(bug.id, "fixed")))}
            className={button}
          >
            Mark {bug.id} fixed
          </button>
        )}
        {started && (
          <a href={`#/runs/${started}`} data-testid="now-reopened-watch" className="text-xs text-ink underline">
            watch {started}
          </a>
        )}
        {failure && <span className="text-xs text-critical">{failure}</span>}
      </div>
    </li>
  );
}
