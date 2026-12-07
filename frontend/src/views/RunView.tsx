import { useEffect, useRef, useState } from "react";
import { RunLiveApp } from "../components/RunLiveApp";
import type { EngineClient, Candidate, Duckling, LLMCall, Run, Task, LandingOffer, Section, RosterEntry } from "../api/client";
import { useRuns } from "../store/runs";
import type { DucklabEvent } from "../api/events";
import { buildTurns, anonymiseTurns, buildTimeline, buildGate, buildPending, buildTriage, buildTriageFailures, parseDiff, reviewerDissent, finalVerdict, findingsFiled, chainedBuildId, buildDeliverables, questionOptions } from "../lib/runview";
import { ConversationTurn } from "../components/ConversationLane";
import { VirtualList } from "../components/VirtualList";
import { ToolTimeline } from "../components/ToolTimeline";
import { GateCard } from "../components/GateCard";
import { EscalationSuggestionCard, escalationState } from "../components/EscalationSuggestionCard";
import { ConfigAmendmentCard, shouldShowConfigAmendment } from "../components/ConfigAmendmentCard";
import { ConfigFailureCard } from "../components/ConfigFailureCard";
import { CandidateCard } from "../components/CandidateCard";
import { DiffView } from "../components/DiffView";
import { BudgetMeter } from "../components/BudgetMeter";
import { Prose } from "../components/Prose";
import { StatusChip } from "../components/StatusChip";
import { QuestionOptions } from "../components/QuestionOptions";
import { RemoveTask } from "../components/RemoveTask";
import { ChatAbout } from "../components/ChatAbout";
import { CoordinatorPreview, coordinatorStatus } from "../components/Coordinator";
import { ChatComposer } from "../components/ChatComposer";
import { useConsultant } from "../store/consultant";
import { DecisionCard } from "../components/DecisionCard";
import { StageRequestCard } from "../components/StageRequestCard";
import { SurveyCoverageLine, SurveyInventory, type SurveyInventoryItem } from "../components/SurveyInventory";
import { RunLauncher, type LaunchOpts, type ModeEstimates } from "../components/RunLauncher";
import { SeatChips, type MeasuredSpend } from "../components/SeatChips";
import { money, moneyOrZero, tokens, duration } from "../lib/format";
import { routeHref } from "../app/routes";
import { fixedSeats, seatsFromRoster, rolesForMode } from "../lib/seats";
import { JourneyRail, useJourney } from "../components/JourneyRail";
import { roleSeats } from "../components/RunLauncher";
import { verdictStatus, verdictLabel, assignDucklingColors, runStatusRole, type StatusRole, type Verdict } from "../lib/colors";
import { documentLabel, runLabel } from "../lib/runview";
import { retryRoute, reviseRun, revisesDocument, type RevisionNote } from "../lib/retry";
import { acceptAndSettle, acceptingLabel } from "../lib/accept";
import { VisualCheck } from "../components/VisualCheck";
import { ApprovalRequests } from "../components/ApprovalRequests";

type Tab = "diff" | "verify" | "candidates" | "calls";

type TraceCrumb = { id: string; kind?: string; title?: string; body?: string };

type TraceNode = TraceCrumb & { up?: string[]; down?: string[] };

/** traceShow returns one node: its neighbours are ids, not embedded crumbs.
 * Keep the walk here so the panel tells the truth about the spine the engine
 * found instead of mistaking the neighbour ids for document text. */
function traceNode(value: unknown): TraceNode | null {
  if (!value || typeof value !== "object") return null;
  const v = value as Record<string, unknown>;
  if (typeof v.id !== "string") return null;
  return {
    id: v.id,
    kind: typeof v.kind === "string" ? v.kind : undefined,
    title: typeof v.title === "string" ? v.title : undefined,
    body: typeof v.body === "string" ? v.body : undefined,
    up: Array.isArray(v.up) ? v.up.filter((id): id is string => typeof id === "string") : [],
    down: Array.isArray(v.down) ? v.down.filter((id): id is string => typeof id === "string") : [],
  };
}

function traceKind(crumb: TraceCrumb): string {
  const kind = (crumb.kind ?? "").toLowerCase();
  if (kind) return kind;
  return crumb.id.toLowerCase().split("-")[0] ?? "";
}

function traceHref(crumb: TraceCrumb): string {
  const kind = traceKind(crumb);
  const stage = kind.includes("intent") || kind === "int" ? "intent" : kind.includes("require") || kind === "req" ? "intake" : kind.includes("spec") ? "spec" : "plan";
  return routeHref({ name: "cycle", stage, section: crumb.id });
}

function evidencedVerdictLabel(run: Run): string {
  const base = verdictLabel(run.verdict as Verdict);
  if (run.verdict !== "PASSED" || !run.review_evidence) return base;
  if (run.review_evidence.status === "not_seated") return "gates passed · no reviewer seated";
  if (run.review_evidence.status === "approved" && run.review_evidence.independence === "self") return "gates passed · self-reviewed";
  if (run.review_evidence.status === "approved" && run.review_evidence.independence === "independent") return "passed · independent review";
  // B-501: a test-first passes on its gate alone; the record says when the
  // reviewer still objected.
  if (run.review_evidence.status === "dissent") return "passed · reviewer still requests changes";
  return base;
}

function runStatePresentation(run: Run): { label: string; role: StatusRole } {
  if (run.status === "paused") {
    const reason = run.pending_kind === "gate"
      ? "decision"
      : run.pending_kind === "question"
        ? "answer needed"
        : run.pending_kind || "paused";
    return { label: `waiting for you · ${reason}`, role: "serious" };
  }
  if (run.status === "running") return { label: "running", role: "good" };
  if (run.status === "queued") return { label: "queued", role: "muted" };
  if (run.status === "failed") return { label: "failed", role: "critical" };
  return { label: "done", role: runStatusRole(run.status) };
}

// A provider rate limit (HTTP 429) is neither a dead connection nor a
// failure of the work: it is temporary, and the fix is waiting or another
// model. Matched on the engine's own words ("rate limited") and the status.
export function isRateLimited(failure: string | undefined): boolean {
  return !!failure && /rate[ -]?limit|\b429\b|too many requests/i.test(failure);
}

export function plainFailure(failure: string, run: Run): string {
  if (isRateLimited(failure)) {
    return "The model's provider is rate-limiting requests (HTTP 429). This is temporary: try again in a few minutes, or seat another model for this role.";
  }
  if (/contract parse failed/i.test(failure) && /reviewer|verdict contract/i.test(failure)) {
    return "The reviewer did not return a usable verdict, and the automatic format repair also failed.";
  }
  if (/calls?(?: per reply)?|call budget/i.test(failure)) {
    return `The ${run.pending_data?.role ?? "model"} ran out of calls before it could finish.`;
  }
  if (/provider unavailable|timed? ?out|connection/i.test(failure)) {
    return "The model provider stopped responding after Ducklab retried.";
  }
  return "Ducklab stopped this run before it could finish.";
}

function pendingStrings(value: unknown): string[] {
  if (!Array.isArray(value)) return [];
  return [...new Set(value.filter((item): item is string => typeof item === "string").map((item) => item.trim()).filter(Boolean))];
}

// The task endpoint returns the canonical section, including immutable fields.
// The editor accepts prose only, so never feed those fields back into its PUT.
function taskProse(body: string | undefined): string {
  return (body ?? "").split("\n").filter((line) => !/^\s*(?:-\s*)?\*\*[^*]+:\*\*/.test(line)).join("\n").trim();
}

/** The Run view: conversation lanes, gate and budget, tool timeline, tabs. */
/** Where this run sits in the development cycle, at a glance.
 *
 * The header named the stage — "intake", "build" — and assumed the reader
 * carries the whole loop in their head. The map states it: every station,
 * this run's lit. A test run sits at build (the failing test is the first
 * half of building); a triage run sits at plan (its classifications become
 * the tasks the plan grows by). Runs outside the cycle — chat — have no
 * station and show no map. */
const CYCLE = ["intake", "spec", "plan", "build", "release"] as const;

/** The station is the activity; the artifact is what it leaves behind. Most
 * stations share a name with their artifact — spec writes the spec — but
 * intake writes REQUIREMENTS, and a reader who hasn't internalized that saw
 * a station whose output appears nowhere on the map. */
const CYCLE_LABELS: Record<(typeof CYCLE)[number], string> = {
  intake: "intake (reqs)",
  spec: "spec",
  plan: "plan",
  build: "build",
  release: "release",
};

function cycleStation(stage: string): string | null {
  if (stage === "test" || stage === "build") return "build";
  if (stage === "triage") return "plan";
  return (CYCLE as readonly string[]).includes(stage) ? stage : null;
}

function RecoveryControls({ client, projectId, commitSHA }: { client: EngineClient; projectId: string; commitSHA?: string }) {
  const [busy, setBusy] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  if (!commitSHA) return null;
  const recover = (action: "cherry-pick-chain" | "restore-as-fresh-commit") => {
    setBusy(action); setError(null);
    void client.projectRecover(projectId, action, commitSHA, "desktop").catch((e) => setError(e instanceof Error ? e.message : String(e))).finally(() => setBusy(null));
  };
  return <div className="mt-2 flex gap-2 text-sm" data-testid="orphan-recovery">
    <span className="text-critical">Commit is orphaned.</span>
    <button type="button" disabled={busy !== null} onClick={() => recover("cherry-pick-chain")} className="rounded border border-hairline px-2 py-1">{busy === "cherry-pick-chain" ? "Recovering…" : "Cherry-pick chain"}</button>
    <button type="button" disabled={busy !== null} onClick={() => recover("restore-as-fresh-commit")} className="rounded border border-hairline px-2 py-1">{busy === "restore-as-fresh-commit" ? "Restoring…" : "Restore as fresh commit"}</button>
    {error && <span className="text-critical" role="alert">{error}</span>}
  </div>;
}

function CycleMap({ stage }: { stage: string }) {
  const at = cycleStation(stage);
  if (!at) return null;
  const why =
    stage === "test"
      ? "a failing test is the first half of building"
      : stage === "triage"
        ? "triage feeds the plan: classified bugs become its tasks"
        : `this run produces the ${at} step's document or work`;
  return (
    <span
      data-testid="cycle-map"
      data-at={at}
      className="flex items-center gap-1 text-xs"
      title={`where this run sits in the development cycle — ${why}`}
    >
      {CYCLE.map((s, i) => (
        <span key={s} className="flex items-center gap-1">
          {i > 0 && <span className="text-ink-muted">→</span>}
          <span className={s === at ? "font-medium text-ink underline decoration-hairline underline-offset-4" : "text-ink-muted"}>
            {CYCLE_LABELS[s]}
          </span>
        </span>
      ))}
    </span>
  );
}

export function RunView({ runId, client }: { runId: string; client: EngineClient }) {
  const run = useRuns((s) => s.runs[runId]);
  const allRuns = useRuns((s) => s.runs);
  // The door this run's accept opened for its task, fetched once the accept
  // is confirmed (the version key flips on accepted/status).
  const journey = useJourney(
    client,
    run?.project_id ?? "",
    run?.accepted && run?.task_id ? run.task_id : undefined,
    `${run?.accepted ? 1 : 0}:${run?.status ?? ""}`,
  );
  const events = useRuns((s) => s.events[runId] ?? []);
  const deltas = useRuns((s) => s.deltas[runId] ?? {});
  const reasoning = useRuns((s) => s.reasoning[runId] ?? {});
  // What the run has spent so far. The run record only carries the totals once
  // the run has ended, so without this the meter read zero for the whole run
  // and jumped to the final number at exactly the moment it stopped mattering.
  const live = useRuns((s) => s.spend[runId]);
  const acceptState = useRuns((s) => s.acceptState[runId] ?? { kind: "idle" as const });
  const [actionError, setActionError] = useState<string | null>(null);
	const [humanVerified, setHumanVerified] = useState<number[]>([]);
  const [publication, setPublication] = useState<{ policy: "nothing" | "push" | "pr"; remote: string; base: string }>({ policy: "push", remote: "origin", base: "main" });
  const [publicationFailure, setPublicationFailure] = useState<{ sha: string; error: string } | null>(null);
  const [publicationInfo, setPublicationInfo] = useState<string | null>(null);
  const [landingSHA, setLandingSHA] = useState("");
  const [landingNote, setLandingNote] = useState("");
  const [landingOffer, setLandingOffer] = useState<LandingOffer | null>(null);
  const [landingManualOpen, setLandingManualOpen] = useState(false);
  const [reasoningContentRatioWarning, setReasoningContentRatioWarning] = useState(50);
  const persistedPublicationInfo = [...(run?.remote_receipts ?? [])]
    .reverse()
    .find((receipt) => receipt.status === "local_only")?.detail;
  const effectivePublicationInfo = publicationInfo ?? persistedPublicationInfo;

  useEffect(() => {
    let cancelled = false;
    client.modeDefaults().then((defaults) => {
      if (!cancelled) setReasoningContentRatioWarning(defaults.reasoning_content_ratio_warning ?? 50);
    }).catch(() => {});
    return () => { cancelled = true; };
  }, [client]);

  // Fetch the run's history on open.
  //
  // The store is fed by the live event stream, so everything derived from
  // events — the conversation, the gate, the tool timeline — was empty for any
  // run that finished before this client connected. Opening a completed run
  // showed a blank lane beside a header saying it passed. Clients hold no
  // state (I11), so the record has to come from the engine each time.
  // Refetched whenever the live stream changes the run's state, not just on
  // mount. The legal actions (run.next) are computed by the engine and travel
  // only in this response — the pause event carries the kind but not the
  // verdict buttons. Fetched once, a run watched live said "waiting for you"
  // at the gate and showed nothing to decide with; the controls appeared only
  // after leaving for Now and coming back, because coming back is a mount.
  // The engine updates the run before emitting the event, so the refetch this
  // triggers always finds the new actions.
  const streamedStatus = run?.status ?? "";
  const streamedPending = run?.pending_kind ?? "";
  useEffect(() => {
    let cancelled = false;
    client
      .run(runId)
      .then((d) => {
        if (!cancelled) {
          setLandingOffer(d.landing_offer ?? null);
          // Some lightweight run responses omit legal actions; retain the
          // streamed record's actions rather than making an open gate vanish.
          const current = useRuns.getState().runs[runId];
          useRuns.getState().resyncRun(d.run.next === undefined && current?.next ? { ...d.run, next: current.next } : d.run, d.events as DucklabEvent[]);
        }
      })
      .catch(() => {
        // A run the engine does not know is already handled below by the
        // "no such run" branch; a transient failure must not blank what the
        // live stream has delivered.
      });
    return () => {
      cancelled = true;
    };
  }, [client, runId, streamedStatus, streamedPending]);

  const [tab, setTab] = useState<Tab>("diff");
  // The tab panel folds: clicking the ACTIVE tab hides its content (the
  // calls list under a long transcript is most of a screen), clicking any
  // tab shows it again. Not persisted — a diff hidden by yesterday's fold
  // is a diff unread before an accept.
  const [tabsFoldedChoice, setTabsFoldedChoice] = useState<boolean | null>(null);
  // The task's own words live in the pinned header, folded by default: what
  // was ASKED must be reachable from anywhere in a long transcript without
  // scrolling back, and must not spend the viewport on itself when it is not
  // being read.
  const [resumingCoordinator, setResumingCoordinator] = useState(false);
  const [coordinatorRecord, setCoordinatorRecord] = useState("");
  const [taskOpen, setTaskOpen] = useState(false);
  const tabPanelRef = useRef<HTMLDivElement | null>(null);
  // Explicit expand/collapse choices per turn identity. Held HERE
  // because the virtualiser unmounts off-screen turns — state inside the turn
  // would forget the reader's choice the moment they scrolled away.
  const [turnChoice, setTurnChoice] = useState<Record<string, boolean>>({});
  // The right rail folds away like the guide rail does: budget and gate are
  // glanced at, and on a small window they tax every line of transcript.
  const [railOpen, setRailOpen] = useState(() => localStorage.getItem("ducklab.runrail") !== "off");
  const runContainerRef = useRef<HTMLDivElement | null>(null);
  const lastCompact = useRef<boolean | null>(null);
  const [compactRun, setCompactRun] = useState(false);
  const toggleRail = () => {
    setRailOpen((v) => {
      if (v) localStorage.setItem("ducklab.runrail", "off");
      else localStorage.removeItem("ducklab.runrail");
      return !v;
    });
  };
  useEffect(() => {
    const element = runContainerRef.current;
    if (!element || typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(([entry]) => {
      if (!entry) return;
      const compact = entry.contentRect.width < 960;
      if (compact && lastCompact.current !== true) setRailOpen(false);
      lastCompact.current = compact;
      setCompactRun(compact);
    });
    observer.observe(element);
    return () => observer.disconnect();
  }, []);
  // A stage run's subject: the document it proposed. Fetched from the
  // artifact store once the run pauses at its gate, shown only when the
  // pending proposal is THIS run's — an older proposal would be someone
  // else's question.
  const [proposal, setProposal] = useState<{ markdown?: string; diff?: string } | null>(null);
  // Silence, measured. A stalled provider used to be indistinguishable from
  // a thinking model: the person watched nothing happen and aborted healthy
  // runs. Any signal — an event, a delta, a thought — resets the clock.
  const lastSignal = useRef(Date.now());
  const [nowTick, setNowTick] = useState(() => Date.now());
  useEffect(() => {
    lastSignal.current = Date.now();
  }, [events, deltas, reasoning, live]);
  const [diff, setDiff] = useState("");
  const [testHunks, setTestHunks] = useState("");
  const [verify, setVerify] = useState("");
  const [candidates, setCandidates] = useState<Candidate[]>([]);
  // What the models were actually sent. A prompt is assembled from a task, a
  // spec, a transcript and a toolbelt, and when an answer is wrong the question
  // is almost always where to look — which was reachable only by opening
  // llm.jsonl by hand.
  const [calls, setCalls] = useState<LLMCall[]>([]);
  const [answer, setAnswer] = useState("");
  // Standing doctor findings stay quiet unless this conversation is about configuration.
  const [dismissedConfigProposals, setDismissedConfigProposals] = useState<Set<string>>(() => new Set());
  // Follow the chain: accepting a watched test starts its build, and the
  // person watching should keep watching. Auto-navigate ONLY when the run
  // was waiting under their eyes — a historical test opened later gets a
  // link, never a hijack.
  const wasWaitingHere = useRef(false);
  const followedChain = useRef("");
  const [revisionRun, setRevisionRun] = useState<string | null>(null);
  // The fleet, for colours. A duckling's colour is a property of the duckling,
  // not of its position in this run's roster — otherwise the same model is blue
  // in one transcript and orange in the next.
  const [fleet, setFleet] = useState<Duckling[]>([]);
  // The same feeds the Board's launcher gets. Without them the relaunch panel
  // WAS the shared component and still behaved like a stranger — no saved
  // line-ups on mode change, no measured cost beside the modes — which reads,
  // correctly, as a second implementation.
  const [preferred, setPreferred] = useState<Record<string, string[]>>({});
  // The project's resolved roster for this run's mode: it seats a relaunch's
  // untouched positions (a tournament's contestants are not in the run
  // record) and labels provenance; the run's own seats stay the picks.
  const [relaunchRoster, setRelaunchRoster] = useState<RosterEntry[]>([]);
  const [estimates, setEstimates] = useState<ModeEstimates>({});
  // Measured spend per duckling, for the relaunch panel's seat chips.
  const [measured, setMeasured] = useState<MeasuredSpend>({});
  const [relaunched, setRelaunched] = useState<string | null>(null);
  // The task's own status, which is not the same question as this run's. A run
  // that failed and whose task was finished by a later run still reported
  // `accepted: false` — it was never accepted — so the relaunch panel sat on
  // every old failure in the project's history offering to redo finished work.
  const [task, setTask] = useState<Task | null>(null);
  const [taskBodyDraft, setTaskBodyDraft] = useState("");
  const [taskEditing, setTaskEditing] = useState(false);
  const [taskBodyBusy, setTaskBodyBusy] = useState(false);
  const [taskBodySaved, setTaskBodySaved] = useState(false);
  const [originTrace, setOriginTrace] = useState<TraceCrumb[] | null>(null);
  const [anyway, setAnyway] = useState(false);
  const [relaunchBusy, setRelaunchBusy] = useState(false);
  const [relaunchError, setRelaunchError] = useState<string | null>(null);
  const [escalationCandidate, setEscalationCandidate] = useState<string | null>(null);
  // Only ONE escalation suggestion card at a time, and once a decision is
  // taken the card must not linger. Which trigger a decision dismisses is
  // identified by the event's sequence, so a replacement suggestion arriving
  // before a decision on the previous one still shows — only a decision hides
  // the current card.
  const [dismissedEscalations, setDismissedEscalations] = useState<Set<string>>(() => new Set());
  const dismissEscalation = (event: DucklabEvent) =>
    setDismissedEscalations((current) => new Set(current).add(String(event.seq ?? "")));
  // The accept-and-fix chain: one click accepts the green work and starts a
  // follow-up run with the reviewer's findings riding its prompt.
  const [fixBusy, setFixBusy] = useState(false);
  const [fixError, setFixError] = useState<string | null>(null);
  // Findings filed as bugs — the click's answer, with the ids it created.
  const [filedBugs, setFiledBugs] = useState<string[] | null>(null);
  const [fileBusy, setFileBusy] = useState(false);
  const [fileError, setFileError] = useState<string | null>(null);
  // The document chain, continued in place: requirements → spec → plan is
  // one process, and its next step renders where the previous one was
  // accepted.
  const [stageBusy, setStageBusy] = useState(false);
  const [stageError, setStageError] = useState<string | null>(null);
  // Refetched when a run records image evidence (B-515): the chat composer
  // reads each duckling's vision_status from this list.
  const fleetEpoch = useRuns((s) => s.fleetEpoch);
  useEffect(() => {
    client.ducklings().then(setFleet).catch(() => setFleet([]));
  }, [client, fleetEpoch]);
  useEffect(() => {
    client
      .modeDefaults()
      .then((d) => setPreferred(d.ducklings ?? {}))
      .catch(() => setPreferred({}));
  }, [client]);
  const relaunchProject = run?.project_id ?? "";
  const relaunchMode = run?.mode ?? "";
  useEffect(() => {
    if (!relaunchProject || !relaunchMode || typeof client.roster !== "function") return;
    let live = true;
    client.roster(relaunchProject, relaunchMode)
      .then((r) => { if (live) setRelaunchRoster(r.entries); })
      .catch(() => { if (live) setRelaunchRoster([]); });
    return () => { live = false; };
  }, [client, relaunchProject, relaunchMode]);

  const projectId = run?.project_id ?? "";
  useEffect(() => {
    if (!projectId || typeof client.projectGet !== "function") return;
    let cancelled = false;
    client.projectGet(projectId).then((project) => {
      if (cancelled) return;
      const config = project.config ?? {};
      const remote = (config.remote ?? {}) as { name?: string; on_accept?: "nothing" | "push" | "pr" };
      const github = (config.github ?? {}) as { pr_base?: string };
      const git = (config.git ?? {}) as { base_branch?: string };
      setPublication({ policy: remote.on_accept ?? (remote.name ? "push" : "nothing"), remote: remote.name || "origin", base: github.pr_base || git.base_branch || project.base_branch || "main" });
    }).catch(() => {});
    return () => { cancelled = true; };
  }, [client, projectId]);
  useEffect(() => {
    if (!projectId) return;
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
      try {
        const rep = await client.report(projectId, "duckling");
        const m: MeasuredSpend = {};
        for (const row of rep.rows) m[row.key] = { usd: row.cost_usd, runs: row.runs };
        setMeasured(m);
      } catch {
        setMeasured({});
      }
    })();
  }, [client, projectId]);
  const taskId = run?.task_id ?? "";
  useEffect(() => {
    // A run with no task must CLEAR the previous run's — the early return
    // left T-076's card standing over a fresh chat, which reads as "this
    // chat is about T-076" when it is about nothing of the sort.
    if (!projectId || !taskId) {
      setTask(null);
      return;
    }
    client
      .tasks(projectId)
      .then((all) => {
        const found = all.find((t) => t.id === taskId) ?? null;
        setTask(found);
        if (!taskEditing) setTaskBodyDraft(taskProse(found?.body));
      })
      .catch(() => setTask(null));
  }, [client, projectId, taskId]);

  // traceShow returns one node at a time. Follow its upstream ids until the
  // requirement, then read the requirement artifact for the actual sentence.
  useEffect(() => {
    let live = true;
    if (!projectId || !taskId) {
      setOriginTrace([]);
      return () => { live = false; };
    }
    setOriginTrace(null);
    void (async () => {
      try {
        const seen = new Set<string>();
        const chain: TraceCrumb[] = [];
        let id: string | undefined = taskId;
        while (id && !seen.has(id) && chain.length < 20) {
          seen.add(id);
          const node = traceNode(await client.traceShow(projectId, id));
          if (!node) break;
          chain.push(node);
          if ((traceKind(node).includes("require") || traceKind(node) === "req") || node.id.toLowerCase().startsWith("req")) break;
          id = node.up?.[0];
        }
        const requirement = chain.find((crumb) => traceKind(crumb).includes("require") || traceKind(crumb) === "req" || crumb.id.toLowerCase().startsWith("req"));
        if (requirement && !requirement.body) {
          try {
            const artifact = await client.artifact(projectId, "requirements");
            const flatten = (sections: Section[] | null | undefined): Section[] => (sections ?? []).flatMap((section) => [section, ...flatten(section.children)]);
            const section = flatten(artifact.sections)?.find((candidate) => candidate.id === requirement.id);
            if (section) requirement.body = section.body;
          } catch { /* title remains an honest fallback when the document is unavailable */ }
        }
        if (live) setOriginTrace(chain.length > 1 ? chain.reverse() : []);
      } catch {
        if (live) setOriginTrace([]);
      }
    })();
    return () => { live = false; };
  }, [client, projectId, taskId]);

  useEffect(() => {
    client
      .runDiff(runId)
      .then((d) => {
        setDiff(d.diff);
        setTestHunks(d.tests);
      })
      .catch(() => {
        setDiff("");
        setTestHunks("");
      });
    client.runVerify(runId).then(setVerify).catch(() => setVerify(""));
    client.runCandidates(runId).then(setCandidates).catch(() => setCandidates([]));
    client
      .runLLM(runId)
      .then((cs) => {
        setCalls(cs);
        llmSeq.current = cs.reduce((m, c) => Math.max(m, c.seq), 0);
      })
      .catch(() => setCalls([]));
  }, [runId, client, run?.status]);

  // The calls panel used to load once and refresh only on a status change,
  // so during a run it froze while the timeline moved — the two looked like
  // different runs. New model calls are fetched incrementally (from_seq) as
  // events arrive; the full payloads are heavy, the increments are not.
  const llmSeq = useRef(0);
  const working = run?.status === "running" || run?.status === "queued";
  useEffect(() => {
    if (!working) return;
    const t = setTimeout(() => {
      client
        .runLLM(runId, llmSeq.current)
        .then((more) => {
          if (more.length === 0) return;
          llmSeq.current = more.reduce((m, c) => Math.max(m, c.seq), llmSeq.current);
          setCalls((prev) => [...prev, ...more.filter((c) => !prev.some((p) => p.seq === c.seq))]);
        })
        .catch(() => {});
    }, 800);
    return () => clearTimeout(t);
  }, [events.length, working, runId, client]);

  const chainBuild = chainedBuildId(events);
  useEffect(() => {
    wasWaitingHere.current = false;
    followedChain.current = "";
    // Dismissals are per-run: a sequence reused by a different run must not
    // hide that run's active escalation card. Clear on navigation.
    setDismissedEscalations(new Set());
    setEscalationCandidate(null);
  }, [runId]);
  useEffect(() => {
    if (run?.status === "paused") wasWaitingHere.current = true;
  }, [run?.status]);
  useEffect(() => {
    if (chainBuild && wasWaitingHere.current && followedChain.current !== chainBuild) {
      followedChain.current = chainBuild;
      location.hash = `#/runs/${chainBuild}`;
    }
  }, [chainBuild]);

  const stageKind =
    run?.stage === "intake" ? "requirements" : run?.stage === "spec" ? "spec" : run?.stage === "plan" ? "plan" : "";
  useEffect(() => {
    if (!stageKind || !run) {
      setProposal(null);
      return;
    }
    let live = true;
    client
      .artifact(run.project_id, stageKind)
      .then((a) => {
        if (!live) return;
        setProposal(
          a.proposal && a.proposal.run_id === runId
            ? { markdown: a.proposal.markdown, diff: a.proposal.diff }
            : null,
        );
      })
      .catch(() => {});
    return () => {
      live = false;
    };
    // Refetched when the run's status moves: the proposal lands exactly when
    // the run pauses at its gate.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [client, runId, stageKind, run?.status]);

  const liveNow = run?.status === "running" || run?.status === "queued";
  useEffect(() => {
    if (!liveNow) return;
    const t = setInterval(() => setNowTick(Date.now()), 5000);
    return () => clearInterval(t);
  }, [liveNow]);

  if (!run) return <p className="p-4 text-ink-muted">Loading run…</p>;

  const roster = Object.values(run.roster ?? {});
  const ducklingColors = assignDucklingColors(fleet);
  // Only the seats this mode actually uses, in speaking order; the record's
  // roster names every role, and a pair run showing seven chips read as
  // "my whole team is on this run".
  // Keyed by the run's MODE except where the stage IS the shape (triage,
  // release, chat): a spec run asked rolesForMode("spec"), got null, and
  // showed all seven chairs of a council that seats three.
  const seatRoles = rolesForMode(["triage", "release", "chat"].includes(run.stage) ? run.stage : run.mode);
  const rosterEntries = Object.entries(run.roster ?? {})
    .filter(([role]) => !seatRoles || seatRoles.includes(role))
    .sort(([a], [b]) => (seatRoles ? seatRoles.indexOf(a) - seatRoles.indexOf(b) : 0))
    .map(([role, duckling]) => ({
    role,
    // Tournament identities are intentionally hidden in the run view, including
    // the seat summary; exposing them here would defeat lane anonymisation.
    duckling: run.mode === "tournament" ? "" : duckling,
    provenance: run.roster_sources?.[role] ? `(${run.roster_sources[role]})` : undefined,
  }));
  // Everyone with a seat in this run, from the first frame. Rows used to
  // appear only as each model's first call landed, so a pair run opened
  // showing nobody and the line-up assembled itself over minutes. Spenders
  // sort first (biggest is who you would act on); the seated-but-silent
  // follow in seat order. seatsFromRoster keeps solo honest — the roster
  // names every role, but a solo run seats one model, so the one-row
  // breakdown stays hidden as before.
  const spend = live?.ducklings ?? run.spend ?? {};
  // Only the seats this run's MODE fields: the resolver fills every role
  // (terra is council's architect), and the spend line said "architect" on
  // the duckling that implemented this pair run.
  const modeRoles = rolesForMode(run.mode);
  const rolesByDuckling: Record<string, string[]> = {};
  for (const [role, id] of Object.entries(run.roster ?? {})) {
    if (id && (!modeRoles || modeRoles.includes(role))) (rolesByDuckling[id] ??= []).push(role);
  }
  const spenders = Object.keys(spend)
    .filter((id) => (spend[id]?.calls ?? 0) > 0)
    .sort((a, b) => (spend[b]?.tokens ?? 0) - (spend[a]?.tokens ?? 0));
  const perDuckling: [string, { calls: number; tokens: number; cost_usd: number; estimated?: boolean; reasoning_tokens?: number; content_tokens?: number } | undefined][] = [
    ...spenders,
    ...seatsFromRoster(run.mode, run.roster).filter((id) => id && !spenders.includes(id)),
  ].map((id) => [id, spend[id]]);
  // A judge's turns are anonymised; the mapping is dropped, not hidden.
  const anonymise = run.mode === "tournament";
  const turns = anonymiseTurns(buildTurns(events), anonymise);
  // Spend inside the CURRENT streaming call, estimated from the text that
  // has arrived (chars/4). Settled usage lands only when a call completes —
  // with long streams allowed to live, a ten-minute architect read as frozen
  // zeros while its words visibly flowed. Approximate on purpose, worn with
  // a ~: turns whose message has landed are excluded, their usage is real.
  const inFlightTokens = (() => {
    if (!liveNow) return 0;
    let chars = 0;
    for (const t of turns) {
      if (t.done || t.messageOnly) continue;
      const k = `${t.round}:${t.turn}`;
      chars += (deltas[k]?.length ?? 0) + (reasoning[k]?.length ?? 0);
    }
    return Math.round(chars / 4);
  })();
  const gate = buildGate(events);
  const deliverables = buildDeliverables(events);
  const pending = buildPending(events);
	const laneWidening = Array.isArray(run.pending_data?.lane_widening)
	  ? (run.pending_data!.lane_widening as string[])
	  : [];
	const laneFindings = Array.isArray(run.pending_data?.lane_findings)
	  ? (run.pending_data!.lane_findings as { file?: string; issue?: string }[])
	  : [];
  // Yolo resumes immediately, so its answer cannot remain in the paused
  // question card. Keep the recorded notification visible while work continues.
  const advisorAutoAnswers = events.filter(
    (event) => event.type === "notification" && event.data?.kind === "advisor_auto_answer",
  );
  // A green gate over an unconvinced reviewer must not be silent (T-028:
  // three straight request-changes verdicts under "tests passed").
  // B-501: a test-first's verdict is the gate's red, and its UNVERIFIED (the
  // suite was already red) still offers Accept — a standing objection is
  // owed to the person deciding either, framed as the oracle it would lock in.
  const testFirstRun = run.stage === "test";
  const dissentFound = run.verdict === "PASSED" || (testFirstRun && run.verdict === "UNVERIFIED")
    ? reviewerDissent(turns)
    : null;
  const dissent = dissentFound ? { ...dissentFound, testFirst: testFirstRun } : null;
  // Any final findings at all — an approval "with two minor findings" found
  // real work too; approval means "not worth blocking", not "not worth
  // remembering". Filing them as bugs puts them in the loop instead of in a
  // transcript a future testing phase re-discovers at full price.
  const lastVerdict = finalVerdict(turns);
  // Only CODE runs file findings as bugs: a bug is a claim about the
  // software, and a stage reviewer's findings are about a draft — their
  // destiny is a revision (request changes), not the bug board.
  const codeRun = run.stage === "build" || run.stage === "test";
  const finished = run.status !== "running" && run.status !== "queued" && run.status !== "paused";
  // The tab a non-code run actually shows: its bar offers only calls — and
  // once a finished run's diff moves up beside the verdict, the dock's own
  // default falls through to verify rather than pointing at a tab that is
  // no longer there.
  const shownTab: Tab = !codeRun ? "calls" : finished && (diff || testHunks) && tab === "diff" ? "verify" : tab;
  // A non-code run's only panel is the model-calls list — debugging
  // material, not the content — so it starts folded; a build's diff starts
  // open. The person's own click wins over either default.
  const tabsFolded = tabsFoldedChoice ?? !codeRun;
  const setTabsFolded = (v: boolean | ((cur: boolean) => boolean)) =>
    setTabsFoldedChoice(typeof v === "function" ? v(tabsFolded) : v);
  const fileable = codeRun && lastVerdict && lastVerdict.findings.length > 0 &&
    (run.status === "paused" || run.status === "done");
  // A stage proposal whose reviewer asked for changes, waiting at its gate:
  // the objections belong beside the decision, pointing at the action made
  // for them.
  const stageDissent = !codeRun && run.status === "paused" && run.pending_kind === "gate" &&
    lastVerdict && lastVerdict.verdict.toLowerCase().replace(/_/g, "-") !== "approve"
    ? lastVerdict
    : null;
  // B-435: the engine's warning restated the dissent the card already shows
  // ("post-composition reviewer requested changes with N finding(s)"). One
  // fact, one place: that segment is dropped while the dissent is on screen;
  // any other warning text still renders.
  const shownWarning = stripCompositionReviewWarning(run.warning, !!stageDissent);
  // Already filed, from the RECORD — local state only remembers this mount's
  // clicks, and a filed run re-visited offered to file again.
  const recordedFiling = findingsFiled(events);
  const filed = filedBugs ?? recordedFiling;
  const timeline = buildTimeline(events);
  const surveyInventory = events
    .filter((event) => event.type === "survey_inventory")
    .flatMap((event) => Array.isArray(event.data?.items) ? event.data.items as SurveyInventoryItem[] : []);
  const chatLive =
    run?.stage === "chat" &&
    (run.status === "running" || run.status === "paused" || run.status === "queued");
  const triage = buildTriage(events);
  const triageFailed = buildTriageFailures(events);
  // Suggestions are emitted at the pause boundary. Keep each one beside the
  // decision surface rather than burying it in the generic event timeline.
  const escalations = events.filter((event) => event.type === "escalation_suggestion");
  // Render at most one card, for the LATEST trigger — every historical
  // trigger stacking its own card is the defect this fixes. Earlier triggers
  // are superseded by the one that replaced them.
  const latestEscalation = [...escalations].sort((a, b) => (a.seq ?? 0) - (b.seq ?? 0)).at(-1);
  // Proposal events are advisory data emitted by the consultant/scribe; rendering
  // them never writes config. The card owns the one explicit human Apply action.
  const configProposals = events.filter((event) => event.type === "config_amendment");
  const structureFailure = [...events].reverse().find((event) => event.type === "structure_failed");
  const structureFailureData = structureFailure?.data ?? {};
  const configFailure = (run.status === "failed" || run.verdict === "FAILED") ? configProposals[0] : undefined;
  // A terminal configuration failure leads with understanding. Do not also
  // offer the mutation card for the same finding; amendments from chat or the
  // consultant remain actionable on non-failure runs.
  const chatTouchesConfiguration = run.stage === "chat" && turns.some((turn) =>
    /configur|setting|github|git hub|verify|dependenc|integration|node_modules|remote/i.test(turn.text),
  );
  const visibleChatConfigProposals = configProposals.filter((event) => {
    const id = String(event.seq ?? "");
    const data = event.data ?? {};
    return shouldShowConfigAmendment({
      touchesConfiguration: chatTouchesConfiguration,
      isNew: data.new_since_last_shown === true || data.is_new === true || data.old === "missing",
      dismissed: dismissedConfigProposals.has(id),
    });
  });
  // A terminal config failure is explained by its failure card. Otherwise a
  // standing finding belongs in the chat only when the conversation is about
  // configuration (or it is genuinely new); unrelated chats must not be
  // interrupted by the doctor's home-screen finding.
  const actionableConfigProposals = configFailure ? [] : run.stage === "chat" ? visibleChatConfigProposals : configProposals;
  // The live figures while the run is GOING, the recorded ones once it is
  // not — by status, not by which happens to exist. The last streamed budget
  // event can predate the final turn's accounting by a moment, and a paused
  // run kept wearing that stale frame over an exact record: the meter said 3
  // turns while state.json said 4, and the person audited the arithmetic.
  const runIsLive = run.status === "running" || run.status === "queued";
  const budget = runIsLive ? (live ?? run.budget) : (run.budget ?? live);
  // Drawn against the ceiling this run actually got. These were hardcoded, so a
  // run started with a raised limit showed a bar that looked full when it had
  // used a quarter of its budget.
  const limit = (runIsLive ? live?.limit : run.budget?.limit ?? live?.limit) ??
    run.budget?.limit ?? { tokens: 400000, usd: 2, turns: 24, wallclock_s: 3600 };
  // Wall clock is the operator's cost, not just another model budget. The
  // engine records it in milliseconds; while a run is live, use the start
  // timestamp so the spent figure does not wait for the terminal record.
  const recordedWallclockMs = run.wallclock_ms;
  const elapsedMs = runIsLive && run.started_at
    ? Math.max(0, nowTick - Date.parse(run.started_at))
    : Number.isFinite(recordedWallclockMs)
      ? Math.max(0, recordedWallclockMs ?? 0)
      : Number.isFinite(budget?.wallclock_s)
        ? Math.max(0, (budget?.wallclock_s ?? 0) * 1000)
        : run.ended_at
          ? Math.max(0, Date.parse(run.ended_at) - Date.parse(run.started_at))
          : 0;
  const elapsedLabel = `${Math.floor(elapsedMs / 60_000)}m`;
  const originSummary = originTrace?.length
    ? originTrace.length > 2
      ? `${originTrace[0]!.id} → … → ${originTrace[originTrace.length - 1]!.id}`
      : originTrace.map((crumb) => crumb.id).join(" → ")
    : "no document spine";
  const harnessSummary = run.harness_profile
    ? [
        ...(run.harness_profile.capabilities ?? []).slice(0, 2).map((capability) => capability.id),
        `${run.harness_profile.effective_gate.kind} gate`,
      ].join(" · ")
    : "";
  const harnessWarning = run.harness_profile
    ? run.harness_profile.detection_error || (!run.harness_profile.effective_gate.command ? "no executable project gate" : "")
    : "";

  // A run is still working while it runs or waits its turn, and while it is
  // paused — a pause is a waiting state, not an ending (01 §7.1).
  const isWorking = run.status === "running" || run.status === "queued" || run.status === "paused";
  // Caps can be lifted only once the budget exists: a queued run's budget is
  // created when it starts, and the engine refuses until then.
  const canLift = run.status === "running" || run.status === "paused";
  // The human gate is the one state where accepting or rejecting means
  // anything. A run paused on a question needs an answer instead: accepting
  // work that has not finished would commit a half-done change.
  // A stage run's gate is a decision about a document, so it has the third
  // answer the Cycle view has: send it back with a note. It appeared in only
  // one of the two places the same gate shows up, so someone watching the work
  // happen had to go and find another screen to say "almost".
  const stageToRevise = ["intake", "spec", "plan"].includes(run.stage) ? run.stage : "";
  const next = run.next ?? [];
  const decisionOpen = run.pending_kind !== "question" && run.pending_kind !== "chat" && (
    next.some((v) => ["accept", "reject", "resume", "request_changes"].includes(v)) ||
    (run.status === "paused" && next.includes("abort"))
  );
	const manualVerification = Array.isArray(run.pending_data?.human_verification)
	  ? (run.pending_data!.human_verification as { id: number; text: string }[])
	  : [];
  const documentProposal = !!stageToRevise && (next.includes("accept") || next.includes("request_changes"));
  // Composition findings are deterministic engine output, not another
  // reviewer opinion. Historical records did not always copy them into
  // proposal_blockers, so take the union and keep inherited debt separate.
  const inheritedProposalDebt = pendingStrings(run.pending_data?.proposal_structure_notices);
  const inheritedProposalDebtSet = new Set(inheritedProposalDebt);
  const proposalBlockers = pendingStrings([
    ...pendingStrings(run.pending_data?.proposal_blockers),
    ...pendingStrings(run.pending_data?.composition_mechanical_findings),
  ]).filter((finding) => !inheritedProposalDebtSet.has(finding));
  const requestChangesDraft = proposalBlockers.length > 0
    ? `Fix these deterministic proposal blockers:\n${proposalBlockers.map((finding) => `- ${finding}`).join("\n")}`
    : undefined;
  // Rejection deliberately keeps a stage proposal as the record of the
  // failed attempt. The Documents view already knows that fact and offers
  // its two doors; the run that produced the draft used to look terminal
  // and stranded it. Because proposal is filtered by run_id above, this
  // card can never claim or discard another run's draft.
  const rejectedDocumentDraft = !!stageToRevise && !!proposal && finished && !run.accepted;
  const materializedRebaseConflict = run.pending_kind === "gate" && run.pending_data?.rebase_in_progress === true;
  const rolledBackRebaseConflict = run.pending_kind === "gate" && run.pending_data?.rebase_aborted === true && Array.isArray(run.pending_data?.conflicting_files);
  // What accepting DOES, per kind. Three incidents were the person discovering
  // it after the click.
  // The engine says whether an approved document exists (approved_exists);
  // a project's first spec has nothing to "replace" (Jose, TI-36X). Older
  // runs lack the flag and keep the replacing wording.
  const firstDocument = run.pending_data?.approved_exists === false;
  const docLabel = documentLabel(run.stage, run.pending_data?.artifact);
  const consequence = run.pending_kind === "budget" && !next.includes("resume")
    ? "This run hit its own budget cap; its work is intact. Lift the binding cap on the meter below before Resume becomes available, or Abort to close the attempt."
    : next.includes("resume")
    ? run.pending_kind === "budget"
      ? "This run hit its own budget cap; its work is intact. Lift the binding cap on the meter below, then resume."
      : run.pending_kind === "provider"
        ? isRateLimited(run.failure)
          ? "The model's provider is rate-limiting requests and retries ran out; the work is intact. Resume in a few minutes, or abort."
          : "The model provider dropped the connection and retries ran out; the work is intact. Resume when the provider is reachable, or abort."
        : run.pending_kind === "error"
          ? "The run stopped on an error. Its work is intact; Resume retries from its last real checkpoint, while Abort closes the attempt. Technical details follow below."
          : "The engine restarted while this run was working; resuming re-enters it from its checkpoint."
    : materializedRebaseConflict
      ? "retries the same acceptance only after the rebase has been completed in the shown worktree; unresolved conflicts remain paused"
    : documentProposal && !next.includes("accept")
      // B-435: the reviewer blocked acceptance, so the line must describe
      // the two actions actually offered, not the effect of one that is not.
      ? `Request changes sends this ${docLabel} draft back for revision with your note; ${firstDocument ? `Discard draft leaves the project without a ${docLabel}` : `Discard draft keeps the approved ${docLabel} as it is`}`
    : documentProposal
      ? firstDocument
        ? `approves this as the project's first ${docLabel} and closes the run`
        : `replaces the approved ${docLabel} and closes the run`
      : run.stage === "triage"
      ? `applies ${triage.length || "the"} classification${triage.length === 1 ? "" : "s"} to the report${triage.length === 1 ? "" : "s"}`
        : !next.includes("accept")
          ? "nothing passed, so there is nothing to accept — reject discards this run's diff and frees the task to retry"
          : events.some((e) => e.type === "commit_withdrawn")
            ? "The last accept committed the diff, but it did not reproduce from a clean checkout, so the commit was taken back — the diff is still in the tree, uncommitted. Fix the tree and accept again (a new commit, verified again), or reject to restore the tree."
            : publication.policy === "push"
              ? `commits the diff and pushes to ${publication.remote}/${publication.base}`
              : publication.policy === "pr"
                ? `commits the diff, pushes a branch, and opens or updates a pull request into ${publication.base}`
                : "commits the diff locally without publishing it";
  const chatToolCalls = run.stage === "chat"
    ? turns.reduce((count, turn) => count + turn.toolCalls.length, 0)
    : 0;
  const outcome = (() => {
    if (isWorking) return "";
    if (run.stage === "chat") {
      return `conversation ended · ${chatToolCalls} tool call${chatToolCalls === 1 ? "" : "s"} · ${moneyOrZero(run.budget?.usd ?? 0)}`;
    }
    if (run.resolution === "landed") {
      return run.commit_sha ? `landed · ${run.commit_sha.slice(0, 7)}` : "landed";
    }
    if (run.accepted) {
      const badge = run.local_only ? " · local only" : "";
      return run.commit_sha ? `accepted · ${run.commit_sha.slice(0, 7)}${badge}` : `accepted${badge}`;
    }
    if (run.status === "failed" || run.verdict === "FAILED") return "not accepted";
    return "finished";
  })();
  const runState = run.stage === "triage" && run.accepted
    ? { label: `triaged ${triage.length || "the"} report${triage.length === 1 ? "" : "s"} · applied`, role: "good" as const }
    : run.stage === "triage" && isWorking
      ? { label: "triaging", role: "muted" as const }
      : run.stage === "chat" && isWorking
        ? { label: "conversing", role: "muted" as const }
        : run.stage === "chat"
          ? { label: "conversation ended", role: "muted" as const }
          : runStatePresentation(run);

  // Offered when a task run has ended without being accepted. Not for a run
  // still going — there is nothing to learn from yet — and not for a stage,
  // whose gate already has "request changes".
  const canRelaunch =
    !!run.task_id && !isWorking && !run.accepted && !stageToRevise;
  // Why this is not the obvious next step, if it is not. Both are about the
  // TASK, which is a different question from this run: a run that failed is
  // never accepted, so asking about the run offered a relaunch on every old
  // failure in the project's history.
  //
  // Re-running stays possible in both cases — a result can be regretted, and a
  // stuck run may be worth racing — but neither should be one click away.
  const relaunchCaveat =
    task?.status === "accepted"
      ? `${run.task_id} was finished by a later run and accepted. Running it again starts fresh work against something already committed.`
      : task?.status === "in_progress"
        ? `Another run is working on ${run.task_id} right now. A second one would edit the same tree at the same time.`
        : "";
  // The seats as THIS run filled them, positionally — the panel exists to
  // run it again. (The board's launcher opens on the Settings line-up
  // instead: a fresh launch and a re-run are different intents, and each
  // panel says which one it serves.)
  const relaunchDucklings = seatsFromRoster(run.mode, run.roster);
  // A stronger seat replaces the position of the ROLE the evidence is about;
  // shifting the list would move every other seat into a role it never had
  // (B-394), and assuming position 0 put a triager's replacement in an
  // implementer's chair (B-522). Participant modes seed nothing positional,
  // so the suggestion cannot ride there.
  const escalationRole = typeof latestEscalation?.data?.role === "string" && latestEscalation.data.role
    ? latestEscalation.data.role
    : "implementer";
  const escalationIndex = rolesForMode(run.mode)?.indexOf(escalationRole) ?? -1;
  const suggestedDucklings = escalationCandidate && escalationIndex >= 0 && relaunchDucklings.length
    ? Array.from({ length: Math.max(relaunchDucklings.length, escalationIndex + 1) }, (_, i) => relaunchDucklings[i] ?? "")
      .map((id, i) => (i === escalationIndex ? escalationCandidate : id === escalationCandidate ? "" : id))
    : relaunchDucklings;
  // B-522: a triage has its own relaunch door — the same bugs, the triager
  // the person picked, the earlier run ended by the engine first.
  const relaunchTriage = async (seat: string) => {
    setActionError(null);
    setRelaunchBusy(true);
    setRelaunchError(null);
    try {
      const started = await client.triageRelaunch(run.project_id, run.id, seat);
      setRelaunched(started.id);
    } catch (e) {
      setRelaunchError(e instanceof Error ? e.message : String(e));
    } finally {
      setRelaunchBusy(false);
    }
  };

  const retryTo = retryRoute(run);
  const relaunch = async (opts: LaunchOpts) => {
    setActionError(null);
    setRelaunchBusy(true);
    setRelaunchError(null);
    try {
      // A failed TEST relaunches as a TEST, chain included. This called
      // runStart unconditionally, so relaunching a failed test+build with a
      // different model quietly launched a bare build: the phase the person
      // watched die was skipped, and the chain they authorized vanished
      // (T-076). The launcher's picks drive the test phase; the promised
      // build keeps its own recorded settings.
      const chain = run.chain_build;
      const started =
        run.stage === "test"
          ? await client.testStart(run.project_id, run.task_id, "", {
              thenBuild: !!chain,
              testMode: opts.mode,
              // Role modes carry the launcher's picks keyed by role (B-394);
              // participant modes keep the positional list.
              testDucklings: opts.ducklings,
              testSeats: opts.seats,
              note: opts.note,
              mode: chain?.mode || "solo",
              ducklings: chain?.ducklings ?? [],
              seats: chain?.seats ?? roleSeats(chain?.mode || "solo", chain?.ducklings ?? []),
              maxTokens: chain?.budget?.max_tokens,
              agentTurns: chain?.agent_turns,
              // The relaunch panel already states the caveat when the task
              // was finished by a later run; clicking past it is the consent
              // the engine's accepted-task door asks for.
              redo: true,
            })
          : await client.runStart(run.project_id, run.task_id, { ...opts, redo: true });
      setRelaunched(started.id);
      return started.id;
    } catch (e) {
      setRelaunchError(e instanceof Error ? e.message : String(e));
      return undefined;
    } finally {
      setRelaunchBusy(false);
    }
  };
  // B-247: the task's work already landed under another accepted run. The
  // T-181 phantom re-run was accepted because nothing said so.
  const landedAs = run.task_id
    ? Object.values(allRuns).find((r) => r.id !== run.id && r.task_id === run.task_id && r.accepted && r.commit_sha)?.commit_sha
    : undefined;

  const requestChanges = async (text: string, split?: RevisionNote) => {
    setActionError(null);
    try {
      // A release's draft revises through its own door; the document stages
      // through theirs. Same button, same meaning: "almost".
      const started = await reviseRun(client, run, text, split);
      setRevisionRun(started.id);
    } catch (e) {
      useRuns.getState().failAccept(runId, e instanceof Error ? e.message : String(e));
    }
  };

  const acceptRun = async (
    resolveAdditiveConflicts = false,
    approvedLaneWidening: string[] = [],
  ) => {
    setActionError(null);
	if (manualVerification.some((item) => !humanVerified.includes(item.id))) {
	  setActionError("Confirm every manual verification item before accepting.");
	  return;
	}
    try {
      // Waits through an in_progress answer to the settled outcome (B-529);
      // the store carries the accept's state, errors included.
      const res = await acceptAndSettle(
        client,
        runId,
        "",
        resolveAdditiveConflicts,
        humanVerified,
        approvedLaneWidening,
      );
      // Accept responses also carry unrelated caveats (for example, the
      // benchmark's same-model self-review warning). Treating every warning
      // as a publication failure made a local-only accept claim that a push
      // had failed even though the engine recorded no remote action.
      const pushFailure = /push failed:\s*(.+)$/i.exec(res.warning ?? "");
      setPublicationFailure(pushFailure ? { sha: res.commit_sha, error: pushFailure[1]! } : null);
      setPublicationInfo(res.info ?? null);
    } catch {
      // Never show a commit the engine did not confirm (AC-34): the failure
      // is already the store's accept state, shown below.
    }
  };
  const onAccept = () => acceptRun(false);

  // The engine's legal actions are the primary fact whenever a run is
  // waiting. Build this once and place it directly below the sticky identity
  // header; transcript evidence and recovery suggestions follow it.
  const decisionSurface = decisionOpen ? (
    <section className="m-2 rounded-card border border-serious p-3" data-testid="run-decision">
      {(proposalBlockers.length > 0 || inheritedProposalDebt.length > 0) && (
        <div className="mb-3 rounded border border-warning p-2" data-testid="proposal-mechanical-findings">
          <div className="text-xs font-medium text-warning">Deterministic proposal checks</div>
          <p className="mt-1 text-sm text-ink">
            These findings come from Ducklab's mechanical checks, not from the reviewer's opinion.
          </p>
          {proposalBlockers.length > 0 && (
            <div className="mt-2" data-testid="proposal-blockers-introduced">
              <div className="text-xs font-medium text-ink">Introduced by this proposal — must be corrected</div>
              <ul className="mt-1 list-disc space-y-1 pl-5 text-sm text-ink-secondary">
                {proposalBlockers.map((finding) => <li key={finding}>{finding}</li>)}
              </ul>
            </div>
          )}
          {inheritedProposalDebt.length > 0 && (
            <div className="mt-2" data-testid="proposal-blockers-inherited">
              <div className="text-xs font-medium text-ink">Inherited from the accepted document</div>
              <ul className="mt-1 list-disc space-y-1 pl-5 text-sm text-ink-secondary">
                {inheritedProposalDebt.map((finding) => <li key={finding}>{finding}</li>)}
              </ul>
              {proposalBlockers.length === 0 && (
                <p className="mt-1 text-xs text-ink-muted">
                  Requesting the same proposal again cannot remove inherited debt. Repair or migrate the accepted document first; these notices do not describe reviewer dissent.
                </p>
              )}
            </div>
          )}
        </div>
      )}
	  {manualVerification.length > 0 && (
		<div className="mb-3 rounded border border-serious p-2" data-testid="human-verification">
		  <div className="text-xs font-medium text-serious">Verify in the live environment</div>
		  <p className="mt-1 text-sm text-ink-secondary">These checks require your observation; Ducklab did not count them as missing implementer work.</p>
		  {manualVerification.map((item) => (
			<label key={item.id} className="mt-2 flex items-start gap-2 text-sm text-ink">
			  <input type="checkbox" checked={humanVerified.includes(item.id)} onChange={(event) => setHumanVerified((current) => event.target.checked ? [...current, item.id] : current.filter((id) => id !== item.id))} />
			  <span>I verified acceptance slice {item.id}: {item.text}</span>
			</label>
		  ))}
		  <RunLiveApp key={run.id} client={client} runId={run.id} projectId={run.project_id} worktreePath={run.worktree_path} />
		</div>
	  )}
      <DecisionCard
        // The note editor and its seed belong to one run. App reuses this
        // view across runs without remounting, so the key scopes the card's
        // state to the run: navigating from a paused spec to a paused plan
        // must never carry the first run's text (or its prefilled findings)
        // into the second run's request. Late seeds within the same run
        // still compose without touching a human edit (B-430).
        key={runId}
        next={next}
        title={
          run.pending_kind === "error"
            ? "Run stopped on an error"
            : documentProposal ? "Proposal awaiting your decision" : "Waiting for your decision"
        }
        subtitle={`${run.stage} · ${run.task_id || run.id}`}
        consequence={consequence}
        cost={budget && budget.usd > 0 ? `${money(budget.usd)} · ${tokens(budget.tokens)} tokens` : undefined}
        accepting={acceptState.kind === "pending"}
        acceptingLabel={acceptingLabel(acceptState)}
        onAccept={onAccept}
        extraAction={(rolledBackRebaseConflict || laneWidening.length > 0) ? (
          <>
            {laneWidening.length > 0 && (
              <div data-testid="lane-widening-offer" className="rounded border border-serious p-2 text-left">
                <p className="text-xs text-ink-secondary">
                  Add {laneWidening.length === 1 ? laneWidening[0] : `${laneWidening.length} paths`} to {run.task_id || "this task"}&apos;s lane:
                </p>
                {laneWidening.length > 1 && (
                  <ul className="mt-1 list-disc pl-5 font-mono text-xs text-ink">
                    {laneWidening.map((path) => <li key={path}>{path}</li>)}
                  </ul>
                )}
                {laneFindings.length > 0 && (
                  <ul className="mt-1 list-disc pl-5 text-xs text-ink-muted">
                    {laneFindings.map((finding, index) => (
                      <li key={`${finding.file ?? "lane"}-${index}`}>{finding.issue ?? finding.file}</li>
                    ))}
                  </ul>
                )}
                <button
                  type="button"
                  data-testid="widen-lane-and-accept"
                  disabled={acceptState.kind === "pending"}
                  onClick={() => void acceptRun(false, laneWidening)}
                  className="mt-2 rounded border border-serious px-3 py-1 text-sm text-serious disabled:opacity-50"
                >
                  Widen lane, then accept
                </button>
              </div>
            )}
            {rolledBackRebaseConflict && (
              <button
                type="button"
                data-testid="accept-union-additive"
                disabled={acceptState.kind === "pending"}
                onClick={() => void acceptRun(true)}
                className="rounded border border-warning px-3 py-1 text-sm text-ink disabled:opacity-50"
              >
                Retry with additive merge
              </button>
            )}
          </>
        ) : undefined}
        onReject={() => {
          setActionError(null);
          void client.reject(runId).catch((e) => setActionError(e instanceof Error ? e.message : String(e)));
        }}
        onAbort={() => {
          setActionError(null);
          void client.abort(runId).catch((e) => setActionError(e instanceof Error ? e.message : String(e)));
        }}
        onRequestChanges={stageToRevise || run.stage === "release" ? requestChanges : undefined}
        requestChangesDraft={requestChangesDraft}
        onResume={(note) => {
          setActionError(null);
          void client.runResume(runId, note).then((r) => useRuns.getState().setRun(r)).catch((e) => setActionError(e instanceof Error ? e.message : String(e)));
        }}
        // B-493: the pauses whose cure is often something the person knows.
        // Document stages take their instruction as a revision; the engine
        // refuses a resume note there, so the field is not offered.
        resumeNote={["error", "budget", "provider"].includes(run.pending_kind ?? "") && (run.stage === "build" || run.stage === "test")}
        revisionRun={revisionRun}
        redoNote={run.redo_note}
        // B-517: a document stage's retry revises that stage; only a code
        // run with a task relaunches as code. No route, no button.
        onRetry={retryTo === null ? undefined : revisesDocument(run)
          ? (note, split) => void requestChanges(note, split)
          : (note) => void relaunch({ mode: run.mode, ducklings: relaunchDucklings, note })}
        documentGate={!!(documentProposal || run.stage === "release")}
        landedAs={landedAs}
        dissent={codeRun ? dissent : null}
        documentDissent={stageDissent ? { findings: stageDissent.findings, blocking: !next.includes("accept") } : null}
        acceptAndFix={codeRun && dissent && dissent.findings > 0 && next.includes("accept") ? {
          busy: fixBusy,
          error: fixError,
          mode: run.mode,
          spent: budget && budget.usd > 0 ? money(budget.usd) : undefined,
          onClick: () => {
            setFixBusy(true);
            setFixError(null);
            const note =
              "The previous run passed its gate but its reviewer requested changes. " +
              "Address these outstanding findings:\n" +
              dissent.notes.map((n) => `- ${n}`).join("\n");
            // The relaunch waits for the accept to land, not merely to be
            // answered: an in_progress accept has not committed (B-529).
            void acceptAndSettle(client, run.id)
              .then(() => relaunch({ mode: run.mode, ducklings: [], note }))
              .then((id) => {
                if (id) location.hash = `#/runs/${id}`;
              })
              .catch((e) => setFixError(e instanceof Error ? e.message : String(e)))
              .finally(() => setFixBusy(false));
          },
        } : undefined}
        fileFindings={fileable ? {
          items: lastVerdict!.findings,
          filed,
          busy: fileBusy,
          error: fileError,
          boardHref: routeHref({ name: "board", tab: "bugs" }),
          onFile: () => {
            setFileBusy(true);
            setFileError(null);
            void client
              .runFileFindings(run.id)
              .then((r) => setFiledBugs(r.items.map((b) => b.id)))
              .catch((e) => setFileError(e instanceof Error ? e.message : String(e)))
              .finally(() => setFileBusy(false));
          },
        } : undefined}
      />
      <SurveyCoverageLine run={run} testId="proposal-unaccounted" />
      {(() => {
        const unread = (run.pending_data?.unread_refs as string[] | undefined) ?? [];
        if (unread.length === 0) return null;
        return (
          <p data-testid="run-unread-refs" className="mt-2 text-xs text-warning">
            ⚠ {unread.length} reference document{unread.length === 1 ? " was" : "s were"} digested
            but never opened during this run: {unread.map((r) => r.split("/").pop()).join(", ")} — the draft may miss their detail.
          </p>
        );
      })()}
      {(() => {
        if (run.pending_kind !== "provider" && run.pending_kind !== "error") return null;
        if (!next.includes("resume")) return null;
        for (let i = events.length - 1; i >= 0; i--) {
          const event = events[i]!;
          if (event.type !== "provider_retry") continue;
          const from = (event.data as { duckling?: string }).duckling ?? "";
          const to = fleet.find((duckling) => duckling.id === from)?.fallback;
          if (!from || !to) return null;
          return (
            <div className="mt-2 flex items-center gap-2" data-testid="reseat-offer">
              <button
                type="button"
                data-testid="reseat-button"
                onClick={() => {
                  setActionError(null);
                  void client.runReseat(runId, from, to).catch((e) => setActionError(e instanceof Error ? e.message : String(e)));
                }}
                className="rounded border border-hairline px-2 py-1 text-sm"
              >
                {to === "auto" ? "Reseat automatically & resume" : `Reseat to ${to} & resume`}
              </button>
              <span className="text-xs text-ink-muted">
                {from} is unreachable; {to === "auto"
                  ? "Ducklab will select an eligible duckling using the current Flock criteria"
                  : `${to} is its declared fallback and inherits the work`}
              </span>
            </div>
          );
        }
        return null;
      })()}
    </section>
  ) : null;

  // Not a fixed-height layout. The run view stacks four regions of unbounded
  // content — gate, conversation, tool timeline, diff — and forcing them into
  // one viewport made flex shrink the ones below their content while their
  // children kept painting, so a finished run drew its diff on top of its own
  // conversation. The page scrolls; only the conversation is bounded, and the
  // nav stays visible because the app shell holds the scroll, not this view.
  const documentChat = run.stage === "chat" ? /^chat about document ((?:INT|REQ|SPEC|M|T)-\d+)$/i.exec(run.note ?? "")?.[1] : undefined;
  const documentStage = documentChat?.startsWith("INT-") ? "intent" : documentChat?.startsWith("REQ-") ? "intake" : documentChat?.startsWith("SPEC-") ? "spec" : documentChat ? "plan" : undefined;
  const jumpTo = (testId: string) => {
    document.querySelector<HTMLElement>(`[data-testid="${testId}"]`)?.scrollIntoView?.({ behavior: "smooth", block: "start" });
  };
  const coordinated = run.stage === "chat" && !!run.roster?.coordinator;
  if (coordinated && coordinatorRecord !== run.id) {
    const plan = events.filter(e => e.type === "message" && e.data?.plan_path).at(-1);
    const latest = events.filter(e => e.type === "message" && e.data?.role === "coordinator" && !e.data?.plan_path).at(-1);
    return <main className="mx-auto max-w-5xl space-y-3 p-4" data-testid="coordinator-session">
      <header className="flex items-center justify-between">
        <div><h2 className="text-lg font-medium">Project coordinator</h2>
          <p role="status" className="text-sm font-semibold">{coordinatorStatus(run, events)}</p>
          <p className="text-xs text-ink-secondary">Coordinator · {run.roster?.coordinator}
            {"  ·  Implementers · "}{Array.from(new Set(Object.entries(run.roster ?? {}).filter(([role]) => role.startsWith("implementer")).map(([, id]) => id))).join(", ") || "Pending"}</p>
        </div>
        <button type="button" onClick={() => setCoordinatorRecord(run.id)} className="text-sm underline">Run details</button>
      </header>
      {run.next?.includes("resume") && <button type="button" disabled={resumingCoordinator} className="rounded border border-hairline px-3 py-1 text-sm" onClick={async () => {
        setResumingCoordinator(true);
        setActionError(null);
        try {
          useRuns.getState().setRun(await client.runResume(run.id));
        } catch (e) {
          setActionError(e instanceof Error ? e.message : String(e));
        } finally {
          setResumingCoordinator(false);
        }
      }}>{resumingCoordinator ? "Resuming…" : "Resume coordinator"}</button>}
      {actionError && <p role="alert" className="text-sm text-critical">{actionError}</p>}
      {plan && <details className="rounded border border-hairline p-3">
        <summary className="cursor-pointer text-sm font-medium">Project implementation plan</summary>
        <p className="mt-2 text-xs text-ink-muted">{String(plan.data?.plan_path)}</p>
        <pre className="mt-2 whitespace-pre-wrap text-sm">{String(plan.data?.content ?? "")}</pre>
      </details>}
      <CoordinatorPreview client={client} run={run} />
      {latest && <p className="whitespace-pre-wrap text-sm">{String(latest.data?.content ?? "")}</p>}
      {run.failure && <p role="alert" className="text-sm text-critical">{run.failure}</p>}
      {chatLive && <ChatComposer client={client} run={run} ducklings={fleet} waiting={run.status === "paused" && run.pending_kind === "chat"} />}
    </main>;
  }
  return (
    <div ref={runContainerRef} data-testid="run-view">
      {/* Pinned while the transcript scrolls: the header is the run's
          identity — what is being built, where in the cycle, and the one
          control that stops it — and losing it to the scroll meant reading
          a wall of tool calls with no way to tell WHOSE they were, or to
          abort without scrolling back up. Opaque so the lanes pass under
          it, not through it. */}
      <header className="sticky top-0 z-20 border-b border-hairline bg-page px-4 py-3">
        {coordinated && <button type="button" onClick={() => setCoordinatorRecord("")} className="mb-2 text-sm underline">Back to prototype</button>}
        {documentChat && documentStage && <a data-testid="chat-document-return" href={routeHref({ name: "cycle", stage: documentStage, section: documentChat })} className="mb-2 inline-block text-xs font-medium text-ink-muted underline hover:text-ink">← Back to {documentChat}</a>}
        <div className="flex flex-wrap items-center gap-3">
        {/* A run with no task showed nothing at all: the header of a triage or
            a stage opened with an empty space where its name should be. The
            same fallback the runs list uses — task, else stage, else id. */}
        <span className="text-md">{runLabel(run)}</span>
        {/* B-514: this page is the conversation's record; the conversation
            itself lives in the consultant pane, beside whatever is read. */}
        {run.stage === "chat" && (
          <button
            type="button"
            data-testid="open-in-consultant-pane"
            onClick={() => useConsultant.getState().openChat(run.id, run.project_id)}
            className="rounded border border-hairline px-2 py-0.5 text-xs text-ink-muted hover:text-ink"
          >
            Open in the consultant pane
          </button>
        )}
        {/* B-521: a revision continues its parent's job and, for intake, the
            person's intention — the header names both, so a chain of
            revisions reads as one request, not several. */}
        {(run.intent || run.revises_run) && (
          <span data-testid="run-revision-chain" className="flex flex-wrap items-center gap-2 text-xs text-ink-muted">
            {run.revision ? <span>Revision {run.revision}</span> : null}
            {run.revises_run && <a className="underline hover:text-ink" href={routeHref({ name: "run", id: run.revises_run })}>of {run.revises_run}</a>}
            {run.intent && (
              <a className="rounded border border-hairline px-2 py-0.5 text-ink underline" href={routeHref({ name: "cycle", stage: "intent", section: run.intent })}>
                {run.revises_run ? "continues" : "records"} {run.intent}
              </a>
            )}
          </span>
        )}
        {run.bug_id && (
          <a
            href={routeHref({ name: "board", tab: "bugs" })}
            data-testid="run-origin-bug"
            className="rounded border border-hairline px-2 py-0.5 text-xs text-ink underline"
          >
            Fixes {run.bug_id}
          </a>
        )}
        {/* The task's title beside its id: the header answers "what is being
            built" without a trip down to the card. Truncated; the card and
            the hover carry the whole of it. */}
        {task?.title && (
          <button
            type="button"
            className="flex max-w-md items-center gap-1 text-sm text-ink-muted hover:text-ink"
            data-testid="run-task-toggle"
            aria-expanded={taskOpen}
            aria-controls="run-task-card"
            title={taskOpen ? "fold the task" : "read the task"}
            onClick={() => setTaskOpen((v) => !v)}
          >
            <span aria-hidden="true" className="text-xs">{taskOpen ? "▾" : "▸"}</span>
            <span className="truncate" data-testid="run-task-title" title={task.title}>— {task.title}</span>
          </button>
        )}
        <span className="text-ink-secondary" title={run.mode_source ? `mode source: ${run.mode_source}` : undefined}>{run.mode}{run.mode_source ? ` (${run.mode_source})` : ""}</span>
        {isWorking && run.worktree_path && (
          <span data-testid="worktree-badge" className="rounded border border-hairline px-2 py-0.5 font-mono text-xs text-ink-secondary" title={run.worktree_path}>
            worktree · {run.branch ?? "branch"} · {run.worktree_path}
          </span>
        )}
        {/* The cycle map places a stage run in its pipeline; a triage or a
            chat is not IN the pipeline, and "unverified" is its loudest chip
            for what is simply a run with no gate by design. Their headers
            say what the run did instead. */}
        <span data-testid="run-state"><StatusChip role={runState.role} label={runState.label} /></span>
        {run.stage !== "triage" && run.stage !== "chat" && <CycleMap stage={run.stage} />}
        {/* WHO is working, said where it cannot scroll away: a triager's
            forty searches took the turn header off screen and nothing else
            named the hands. Live runs only — a finished run's header talks
            about the outcome. */}
        {liveNow && (() => {
          const active = [...turns].reverse().find((t) => !t.done && t.duckling) ?? [...turns].reverse().find((t) => t.duckling);
          return active ? (
            <span className="flex items-center gap-1 text-sm" data-testid="run-active-duckling">
              <span aria-hidden="true" className="animate-pulse text-xs">▸</span>
              <span style={{ color: ducklingColors[active.duckling] }} className="font-medium">{active.duckling}</span>
              <span className="text-ink-muted">{active.role}</span>
            </span>
          ) : null;
        })()}
        {run.stage !== "triage" && run.stage !== "chat" && run.verdict && (
          <StatusChip role={verdictStatus(run.verdict as Verdict)} label={`gate · ${run.acceptance_gate?.green ? `${evidencedVerdictLabel(run)} · reproduced green at accept` : evidencedVerdictLabel(run)}`} />
        )}
        {run.no_changes && <span className="text-sm text-ink-secondary">no changes — already in the tree</span>}
        {run.resolution === "landed" && <span className="text-sm text-ink-secondary">landed</span>}
        <div className="ml-auto flex items-center gap-2">
          {/* A decision that has been made is not still open. These used to be
              shown on every run whatever its state, so an accepted run went on
              offering Accept, Reject and Abort as if nothing had happened —
              and clicking one would have asked the engine to redo a decision
              that was already recorded. */}
          {/* From the engine's list, not this view's opinion of the state:
              the decision itself lives in the card below, the header keeps
              only the one control that stops work in flight. */}
          {next.includes("abort") && !decisionOpen && (
            <button
              type="button"
              onClick={() => {
                setActionError(null);
                void client.abort(runId).catch((e) => setActionError(e instanceof Error ? e.message : String(e)));
              }}
              data-testid="abort-button"
              className="rounded border border-hairline px-2 py-1 text-sm"
            >
              Abort
            </button>
          )}
          {outcome && (
            // What became of it, in the space the buttons used to occupy: the
            // question "is there anything for me to do here" is answered
            // either way, never by an absence.
            run.accepted || run.resolution === "landed" ? (
              <span data-testid="run-outcome"><StatusChip role="good" label={outcome} /></span>
            ) : (
              <span className="text-sm text-ink-secondary" data-testid="run-outcome">
                {outcome}
              </span>
            )
          )}
          {run.status === "done" && !run.accepted && run.resolution !== "landed" && landingOffer && (
            <section className="basis-full rounded-card border border-good p-3" data-testid="landing-offer">
              <div className="text-sm text-ink">This run’s work appears on the default branch as <code className="font-mono">{landingOffer.commit_sha}</code>.</div>
              <div className="mt-1 text-xs text-ink-secondary">Evidence: {landingOffer.evidence}</div>
              <button
                type="button"
                className="mt-2 rounded border border-good px-2 py-1 text-xs text-good"
                onClick={() => {
                  setActionError(null);
                  void client.land(runId, landingOffer.commit_sha, "trailer match")
                    .then(() => client.run(runId))
                    .then((detail) => { setLandingOffer(detail.landing_offer ?? null); useRuns.getState().resyncRun(detail.run, detail.events as DucklabEvent[]); })
                    .catch((e) => setActionError(e instanceof Error ? e.message : String(e)));
                }}
              >Mark landed</button>
            </section>
          )}
          {run.status === "done" && !run.accepted && run.resolution !== "landed" && (
            <details className="basis-full text-xs" data-testid="landing-more-actions-door" onToggle={(event) => setLandingManualOpen(event.currentTarget.open)}>
              <summary className="cursor-pointer text-ink-secondary">more actions</summary>
              {landingManualOpen && <form
                data-testid="landing-more-actions"
                className="mt-2 flex flex-wrap items-center gap-1"
                onSubmit={(event) => {
                  event.preventDefault();
                  setActionError(null);
                  void client.land(runId, landingSHA, landingNote)
                    .then(() => client.run(runId))
                    .then((detail) => { setLandingOffer(detail.landing_offer ?? null); useRuns.getState().resyncRun(detail.run, detail.events as DucklabEvent[]); })
                    .catch((e) => setActionError(e instanceof Error ? e.message : String(e)));
                }}
              >
                <input aria-label="landing commit sha" value={landingSHA} onChange={(event) => setLandingSHA(event.target.value)} placeholder="commit SHA reachable from the default branch" required className="w-56 rounded border border-hairline bg-surface2 px-2 py-1 text-xs font-mono" />
                <input aria-label="landing note" value={landingNote} onChange={(event) => setLandingNote(event.target.value)} placeholder="why this landed without a Ducklab-Run trailer" className="w-56 rounded border border-hairline bg-surface2 px-2 py-1 text-xs" />
                <button type="submit" className="rounded border border-good px-2 py-1 text-xs text-good">Mark landed manually</button>
              </form>}
              <p className="mt-1 text-ink-muted">Use this only when the landing has no Ducklab-Run trailer. The commit must exist and be reachable from the default branch.</p>
            </details>
          )}
          {liveNow && nowTick - lastSignal.current > 30000 && (
            <span className="text-xs text-ink-muted" data-testid="quiet-chip" title="no events, tokens or thinking since then — a slow model is normal; provider retries land in the lane as they happen">
              quiet {Math.round((nowTick - lastSignal.current) / 1000)}s
            </span>
          )}
        </div>
        </div>
        <nav className="mt-2 flex flex-wrap items-center gap-1 border-t border-hairline pt-2 text-xs" aria-label="Run sections" data-testid="run-section-nav">
          <span className="mr-1 text-ink-muted">Jump to</span>
          <button type="button" onClick={() => jumpTo("conversation")} className="rounded px-2 py-1 text-ink-secondary hover:bg-surface2 hover:text-ink">Conversation</button>
          <button type="button" onClick={() => jumpTo("bottom-dock")} className="rounded px-2 py-1 text-ink-secondary hover:bg-surface2 hover:text-ink">Evidence</button>
          {finished && codeRun && (diff || testHunks) && <button type="button" onClick={() => jumpTo("diff-inline")} className="rounded px-2 py-1 text-ink-secondary hover:bg-surface2 hover:text-ink">Changes</button>}
          {decisionOpen && <button type="button" onClick={() => jumpTo("decision-card")} className="rounded px-2 py-1 font-medium text-accent hover:bg-surface2">Decision</button>}
          <button type="button" onClick={() => { if (!railOpen) toggleRail(); requestAnimationFrame(() => jumpTo("run-rail")); }} className="ml-auto rounded px-2 py-1 text-ink-secondary hover:bg-surface2 hover:text-ink">Run details</button>
        </nav>
        <StageRequestCard request={run.stage_request} />
        {/* The task's own words, unfolded from the pinned title: judging a
            run means reading what it did against what was ASKED, and the ask
            used to sit in a card that the transcript scrolled away. Bounded:
            a long body scrolls inside its own box, never the page. */}
        {task && taskOpen && (
          <section
            id="run-task-card"
            data-testid="run-task-card"
            className="mt-3 rounded-card border border-hairline p-3"
          >
          <div className="text-sm text-ink">
            <span className="text-ink-muted">the task · </span>
            {task.id} — {task.title}
          </div>
          {/* Shown even bodiless — ESPECIALLY bodiless. Gating the card on
              task.body hid it for exactly the malformed task whose actions
              (remove, chat) the person was hunting: the phantom with a title
              and nothing else. An empty brief is a fact worth stating. */}
          {task.spec_debt ? (
            <p className="mt-1 text-xs text-warning" data-testid="task-spec-debt">
              spec-debt — no spec section covers this task; it settles into the spec after its build is accepted
            </p>
          ) : (task.implements?.length ?? 0) > 0 ? (
            <p className="mt-1 text-xs text-ink-muted" data-testid="task-coverage">
              covered by {task.implements!.join(", ")}
            </p>
          ) : null}
          {taskEditing ? (
            <textarea aria-label="task body" value={taskBodyDraft} onChange={(event) => setTaskBodyDraft(event.target.value)} className="mt-2 min-h-32 w-full rounded border border-hairline bg-surface2 p-2 text-sm" />
          ) : task.body ? (
            <div className="mt-1 max-h-36 overflow-y-auto overscroll-contain text-sm">
              <Prose body={task.body} />
            </div>
          ) : (
            <p className="mt-1 text-xs text-warning" data-testid="task-empty-body">
              this task has no body — a model working it would have to guess what it means
            </p>
          )}
          <div className="mt-2 flex flex-wrap gap-2 text-sm" data-testid="task-scope-actions">
            {taskEditing ? <>
              <button type="button" disabled={taskBodyBusy} onClick={() => {
                setTaskBodyBusy(true); setActionError(null);
                void client.taskBodyUpdate(run.project_id, task.id, taskBodyDraft).then((updated) => {
                  setTask(updated); setTaskEditing(false); setTaskBodySaved(true);
                }).catch((e) => setActionError(e instanceof Error ? e.message : String(e))).finally(() => setTaskBodyBusy(false));
              }} className="rounded border border-hairline px-2 py-1">{taskBodyBusy ? "Proposing…" : "Propose amended body"}</button>
              <span className="self-center text-xs text-ink-muted">Changes the approved plan only after you accept its amendment; lanes stay fixed.</span>
              <button type="button" disabled={taskBodyBusy} onClick={() => { setTaskEditing(false); setTaskBodyDraft(task.body ?? ""); }} className="rounded border border-hairline px-2 py-1">Cancel</button>
            </> : <><button type="button" onClick={() => { setTaskBodyDraft(taskProse(task.body)); setTaskEditing(true); setTaskBodySaved(false); }} className="rounded border border-hairline px-2 py-1">Improve the task body</button><span className="self-center text-xs text-ink-muted">Refine the ask before another model guesses; metadata and lanes stay fixed.</span></>}
            <button type="button" onClick={() => { void client.stageStart(run.project_id, "plan", { splitTask: task.id }).then((started) => { window.location.hash = routeHref({ name: "run", id: started.id }); }).catch((e) => setActionError(e instanceof Error ? e.message : String(e))); }} className="rounded border border-hairline px-2 py-1">Split this task</button>
            <span className="self-center text-xs text-ink-muted">Starts an amendment proposal: it must preview two sections with disjoint Owns lanes before the plan changes.</span>
          </div>
          {taskBodySaved && <div className="mt-2 rounded border border-warning p-2 text-sm" data-testid="task-relaunch-offer">
            <p>This click accepts the amendment, aborts this run, then starts a new attributed run against the amended body. Relaunch re-rolls the dice; the spent {money(run.budget?.usd ?? 0)} stays on the record.</p>
            <button type="button" disabled={taskBodyBusy} className="mt-2 rounded border border-hairline px-2 py-1" onClick={() => {
              setTaskBodyBusy(true); setActionError(null);
              void client.promote(run.project_id, "plan", "human")
                .then(() => client.abort(runId))
                .then(() => client.runStart(run.project_id, task.id, {
                  mode: run.mode,
                  // The recorded seats travel keyed by role; a positional
                  // echo of the roster is redundant for role modes and, for
                  // a tournament or split, would name every role a
                  // participant (B-394).
                  ducklings: [],
                  seats: run.roster,
                  note: `Relaunched by human after amending ${task.id}'s task body from ${runId}.`,
                  redo: true,
                }))
                .then((started) => { window.location.hash = routeHref({ name: "run", id: started.id }); })
                .catch((e) => setActionError(e instanceof Error ? e.message : String(e)))
                .finally(() => setTaskBodyBusy(false));
            }}>{taskBodyBusy ? "Relaunching…" : "Accept amendment and relaunch"}</button>
            <a className="ml-2 inline-block rounded border border-hairline px-2 py-1" href="#/cycle/plan">Review amendment only</a>
          </div>}
          {/* Every legal manipulation, offered where the task is on screen:
              the person reading this run's failure should not have to hunt
              the task down on the board to act on what they just learned. */}
          {task.next?.includes("remove") && (
            <div className="mt-2">
              <RemoveTask
                task={task}
                client={client}
                projectId={run.project_id}
                onDone={() => setTask(null)}
              />
            </div>
          )}
          <div className="mt-2">
            <ChatAbout client={client} projectId={run.project_id} aboutKind="task" aboutId={task.id} ducklings={fleet} />
          </div>
          </section>
        )}
      </header>

      {decisionSurface}

      {/* B-530: what agents asked the person to decide on this run — pending
          ones with Approve/Decline, decided ones with how they ended. */}
      {!!run.approval_requests?.length && (
        <div className="m-2 rounded-card border border-hairline p-3">
          <ApprovalRequests client={client} run={run} />
        </div>
      )}

      {/* Breathing room so the first card clears the pinned header's shadow
          instead of peeking out cut in half. */}
      <div className="pt-1" />
      {/* The rail is metadata of the WHOLE run — budget, spend, gate — so it
          docks at the right edge for the whole read, not just the stretch of
          page its old grid column happened to span. The wrapper holds every
          scrolling region (cards, transcript, dock, diff), which is what
          lets the aside's sticky keep its grip from the first card to the
          last hunk of the diff instead of drowning when the grid ended. */}
      <div className={compactRun ? "block" : "flex items-start"}>
        {/* While the run lives the column takes the viewport's height and the
            dock rides its bottom edge (mt-auto): a short transcript used to
            leave the dock adrift with dead space beneath it. */}
        <div className={finished ? "min-w-0 flex-1" : compactRun ? "min-w-0 flex-1" : "flex min-h-[calc(100vh-8rem)] min-w-0 flex-1 flex-col"}>

      {/* The moment you most want to change a setting and go again is while
          looking at the run that just failed. Doing it meant leaving for the
          board and finding the task by hand, which is enough friction that a
          re-run tends to carry the settings that just failed. */}
      {latestEscalation && !dismissedEscalations.has(String(latestEscalation.seq ?? "")) && (
        <EscalationSuggestionCard
          key={latestEscalation.seq ?? "escalation"}
          event={latestEscalation}
          state={escalationState(latestEscalation, events, run)}
          hasTask={!!run.task_id}
          stage={run.stage}
          seatChoices={fleet.map((duckling) => duckling.id)}
          onRelaunch={run.stage === "triage"
            ? (seat) => {
              dismissEscalation(latestEscalation);
              void relaunchTriage(seat);
            }
            : run.task_id
              ? (candidate) => {
                // A decision dispatches the card: choose the candidate AND drop the
                // suggestion from the run view so it does not remain visible.
                setEscalationCandidate(candidate);
                dismissEscalation(latestEscalation);
              }
              : undefined}
          onOpenTask={() => {
            setTaskOpen(true);
            dismissEscalation(latestEscalation);
          }}
          onContinue={() => {
            dismissEscalation(latestEscalation);
            // Only a paused run has anything to resume. On a run that kept
            // working, "continue" is the person agreeing with that — resuming
            // a running run only errors.
            if (run.status !== "paused") return;
            void client.runResume(runId).then((r) => useRuns.getState().setRun(r)).catch((e) => setActionError(e instanceof Error ? e.message : String(e)));
          }}
          onAbort={() => {
            dismissEscalation(latestEscalation);
            void client.abort(runId).catch((e) => setActionError(e instanceof Error ? e.message : String(e)));
          }}
          secondary={!runIsLive || decisionOpen || !!run.failure}
        />
      )}
      {run.stage === "triage" && (relaunchBusy || relaunched || relaunchError) && (
        <section data-testid="triage-relaunch" className="m-2 rounded-card border border-hairline p-3 text-sm">
          {relaunchBusy && <p>Relaunching triage…</p>}
          {relaunched && (
            <a href={`#/runs/${relaunched}`} data-testid="relaunch-link" className="text-ink underline">
              started {relaunched}
            </a>
          )}
          {relaunchError && <p className="text-critical" data-testid="relaunch-error">{relaunchError}</p>}
        </section>
      )}
      {run.stage !== "chat" && configFailure && (() => {
        const data = configFailure.data ?? {};
        const key = typeof data.key === "string" ? data.key : "";
        const proposed = typeof data.new === "string" ? data.new : typeof data.proposed === "string" ? data.proposed : "";
        const reason = typeof data.why === "string" ? data.why : typeof data.reason === "string" ? data.reason : "";
        return key ? <ConfigFailureCard client={client} projectId={run.project_id} ducklings={fleet} finding={{ key, proposed, reason }} /> : null;
      })()}
      {run.stage !== "chat" && actionableConfigProposals.map((event, index) => {
        const data = event.data ?? {};
        const key = typeof data.key === "string" ? data.key : "";
        const proposed = typeof data.new === "string" ? data.new : typeof data.proposed === "string" ? data.proposed : "";
        const reason = typeof data.why === "string" ? data.why : typeof data.reason === "string" ? data.reason : "";
        if (!key) return null;
        return <ConfigAmendmentCard
          key={event.seq ?? index}
          client={client}
          projectId={run.project_id}
          finding={{ key, proposed, reason }}
          old={typeof data.old === "string" ? data.old : ""}
          why={reason}
          onDismiss={run.stage === "chat" ? () => setDismissedConfigProposals((current) => {
            const next = new Set(current);
            next.add(String(event.seq ?? index));
            return next;
          }) : undefined}
        />;
      })}

      {(canRelaunch || escalationCandidate !== null) && (
        <section
          data-testid="relaunch"
          className="m-2 rounded-card border border-hairline p-3"
        >
          <h2 className="text-sm font-medium text-ink mb-2">
            {run.stage === "test"
              ? `Retry test ${run.task_id}${run.chain_build ? " → then build" : ""}`
              : `Retry ${run.task_id}`}
          </h2>
          {relaunchCaveat && !anyway ? (
            <p className="text-sm text-ink-muted" data-testid="relaunch-done">
              {relaunchCaveat}{" "}
              {/* Says what it does: it UNFOLDS the launcher — mode, seats,
                  and the note that carries the new expectations. Labelled
                  "run it anyway" it read as fire-without-setup, so the person
                  who most needed the note never clicked to find it. */}
              <button
                type="button"
                onClick={() => setAnyway(true)}
                data-testid="relaunch-anyway"
                className="text-ink underline"
              >
                set up the rerun →
              </button>
            </p>
          ) : (
          <>
          <RunLauncher
            measured={measured}
            // Remounted when the mode arrives: the run reaches the store in two
            // steps (a run_start event, then the resync), and a launcher that
            // read initialMode from the first was offering "solo" to relaunch a
            // pair — the read-a-prop-once disease, again.
            key={`${run.id}:${run.mode}:${escalationCandidate ?? ""}`}
            ducklings={fleet}
            initialMode={run.mode}
            initialDucklings={suggestedDucklings}
            roster={relaunchRoster}
            preferred={preferred}
            estimates={estimates}
            label="Run again"
            busy={relaunchBusy}
            onLaunch={relaunch}
            variant="rerun"
            setupHint={fixedSeats(relaunchMode) > 0
              ? "Seated as this run ran — the board launches with your Flock line-up."
              // Tournament/split runs record one implementer, not the
              // contestants; the rerun seats from the project roster instead.
              : "Seated from the current project roster — this run's participants were not recorded by seat."}
          />
          </>
          )}
          {relaunched && (
            <p className="mt-2 text-sm">
              <a href={`#/runs/${relaunched}`} data-testid="relaunch-link" className="text-ink underline">
                started {relaunched}
              </a>
            </p>
          )}
          {relaunchError && (
            <p className="mt-2 text-sm text-critical" data-testid="relaunch-error">
              {relaunchError}
            </p>
          )}
        </section>
      )}

      {/* A failed run used to show FAILED and nothing else — the reason went to
          an `error` event that no view rendered, so the only way to learn why
          was to open events.jsonl. Some of these messages exist to be acted on:
          split refuses a decomposition with the exact file two subtasks both
          claimed. */}
      {/* B-261: while a decision is open, the dissent lives INSIDE the decision
          card. Once decided, it stays here as history for whoever reads the run. */}
      {dissent && !decisionOpen && (
        <section
          data-testid="reviewer-dissent"
          className="m-2 rounded-card border border-serious p-3"
        >
          <StatusChip role="serious" label={dissent.testFirst ? "red test, reviewer still requests changes" : "green gate, unconvinced reviewer"} />
          <p className="mt-1 text-sm text-ink">
            {dissent.testFirst ? "The test fails as a specification should, but" : "The tests pass, but"} the reviewer's last verdict was “{dissent.verdict}”
            {dissent.findings > 0 &&
              ` with ${dissent.findings} finding${dissent.findings === 1 ? "" : "s"}`}
            {" "}and its rounds ran out. {dissent.testFirst
              ? "An accepted test-first test is the build's oracle; these objections were not resolved:"
              : "The gate decides the verdict; the reviewer only advises:"}
          </p>
          <ul className="mt-2 space-y-1 text-sm" data-testid="dissent-findings-list">
            {dissent.notes.map((n, i) => (
              <li key={i} className="text-ink-secondary">{n}</li>
            ))}
          </ul>
        </section>
      )}
      {/* The transition proposes in place: the accept that just moved this
          task's ladder shows the door it opened, here, instead of leaving
          the person to find it on Now or the board. */}
      {run.accepted && run.task_id && journey && journey.door && !(run.stage === "test" && chainBuild) && (
        <section data-testid="next-door" className="m-2 rounded-card border border-good p-3">
          <JourneyRail journey={journey} testId="run-journey" />
          <a href="#/board" className="mt-1 inline-block text-xs text-good underline" data-testid="next-door-link">
            open {run.task_id} on the board
          </a>
        </section>
      )}
      {run.stage === "test" && run.accepted && chainBuild && (
        <section data-testid="chain-followed" className="m-2 rounded-card border border-good p-3">
          <p className="text-sm text-ink">
            The red test was committed and the chained build took over —{" "}
            <a href={`#/runs/${chainBuild}`} className="text-good underline">watch {chainBuild}</a>
          </p>
        </section>
      )}
      {run.stage === "plan" && run.accepted && (
        <section data-testid="plan-landed" className="m-2 rounded-card border border-good p-3">
          <p className="text-sm text-ink">
            The plan landed — its tasks are on the board, ready to launch.{" "}
            <a href={routeHref({ name: "board" })} className="text-good underline">see the tasks</a>
          </p>
        </section>
      )}
      {(next.includes("run_spec") || next.includes("run_plan")) && (
        <section data-testid="next-stage" className="m-2 rounded-card border border-good p-3">
          <p className="text-sm text-ink">
            {next.includes("run_spec")
              ? "The requirements landed. The next step of the same process is extending the spec against them."
              : "The spec landed. The next step of the same process is extending the plan against it."}
          </p>
          <button
            type="button"
            data-testid="run-next-stage"
            disabled={stageBusy}
            onClick={() => {
              setStageBusy(true);
              setStageError(null);
              const stage = next.includes("run_spec") ? "spec" : "plan";
              void client
                .stageStart(run.project_id, stage)
                .then((r) => {
                  location.hash = `#/runs/${r.id}`;
                })
                .catch((e) => setStageError(e instanceof Error ? e.message : String(e)))
                .finally(() => setStageBusy(false));
            }}
            className="mt-2 rounded border border-good px-3 py-1.5 text-sm text-good disabled:opacity-40"
          >
            {stageBusy
              ? "Starting…"
              : next.includes("run_spec")
                ? "Extend the spec"
                : "Extend the plan"}
          </button>
          {stageError && (
            <p className="mt-1 text-xs text-critical" data-testid="next-stage-error">{stageError}</p>
          )}
        </section>
      )}
      {stageDissent && !decisionOpen && (
        <section data-testid="stage-dissent" className="m-2 rounded-card border border-serious p-3">
          <StatusChip role="serious" label={`the reviewer asked for changes — ${stageDissent.findings.length} finding${stageDissent.findings.length === 1 ? "" : "s"}`} />
          <ul className="mt-2 space-y-1 text-sm" data-testid="stage-dissent-list">
            {stageDissent.findings.map((f, i) => (
              <li key={i} className="text-ink-secondary">
                {f.severity && <span className="mr-1 text-xs uppercase text-ink-muted">[{f.severity}]</span>}
                {f.issue}
              </li>
            ))}
          </ul>
        </section>
      )}
      {fileable && !decisionOpen && (
        <section data-testid="file-findings" className="m-2 rounded-card border border-hairline p-3">
          <p className="text-sm text-ink">
            The reviewer's last verdict ({lastVerdict!.verdict}) carries{" "}
            {lastVerdict!.findings.length} finding{lastVerdict!.findings.length === 1 ? "" : "s"}.
            {" "}Filed as bugs they enter the loop — triage, promote, fix — instead of waiting
            in this transcript for a future testing phase to re-find them.
          </p>
          {/* The findings themselves, where the decision is. Announcing "1
              finding" and making the person scroll to the transcript and back
              up to act on it is a treasure hunt with one treasure. */}
          <ul className="mt-2 space-y-1 text-sm" data-testid="file-findings-list">
            {lastVerdict!.findings.map((f, i) => (
              <li key={i} className="text-ink-secondary">
                {/* Clamped: the card is a decision surface, not the reading
                    copy — the whole finding is one click away in the verdict. */}
                <div className="line-clamp-3" title={`${f.issue}${f.fix ? ` · fix: ${f.fix}` : ""}`}>
                  {f.severity && <span className="mr-1 text-xs uppercase text-ink-muted">[{f.severity}]</span>}
                  {f.issue}
                  {f.file && (
                    <span className="text-ink-muted"> — {f.file}{f.line ? `:${f.line}` : ""}</span>
                  )}
                  {f.fix && <span className="text-ink-muted"> · fix: {f.fix}</span>}
                </div>
              </li>
            ))}
          </ul>
          <div className="mt-2">
            {filed ? (
              <p className="text-sm text-good" data-testid="file-findings-done">
                filed as {filed.join(", ")} —{" "}
                <a href={routeHref({ name: "board", tab: "bugs" })} className="underline">see the bugs board</a>
              </p>
            ) : (
              <button
                type="button"
                data-testid="file-findings-button"
                disabled={fileBusy}
                onClick={() => {
                  setFileBusy(true);
                  setFileError(null);
                  void client
                    .runFileFindings(run.id)
                    .then((r) => setFiledBugs(r.items.map((b) => b.id)))
                    .catch((e) => setFileError(e instanceof Error ? e.message : String(e)))
                    .finally(() => setFileBusy(false));
                }}
                className="rounded border border-hairline px-2 py-1 text-sm"
              >
                {fileBusy ? "Filing…" : `File ${lastVerdict!.findings.length} finding${lastVerdict!.findings.length === 1 ? "" : "s"} as bugs`}
              </button>
            )}
            {fileError && (
              <p className="mt-1 text-xs text-critical" data-testid="file-findings-error">{fileError}</p>
            )}
          </div>
        </section>
      )}
      <SurveyInventory items={surveyInventory} />

      {/* A governance edit is one TOML line in a possibly huge diff: said in
          plain words at the decision, or it rides through unseen (B-138). */}
      {run.pending_kind === "gate" && Array.isArray(run.pending_data?.governance_callouts) && (
        <section data-testid="governance-callouts" className="m-2 rounded-card border border-serious p-3">
          <h2 className="text-sm font-medium text-serious">Governance change</h2>
          <ul className="mt-1 list-disc pl-5 text-sm text-ink">
            {(run.pending_data?.governance_callouts as unknown[]).map((c, i) => <li key={i}>{String(c)}</li>)}
          </ul>
          <p className="mt-2 text-sm text-ink-muted">Project settings change through PATCH /v1/projects, not a task diff — accepting this run commits them.</p>
        </section>
      )}
      {run.pending_kind === "gate" && Array.isArray(run.pending_data?.conflicting_files) && (
        <section data-testid="worktree-conflict" className="m-2 rounded-card border border-serious p-3">
          <h2 className="text-sm font-medium text-serious">Rebase conflict</h2>
          <p className="mt-1 text-sm text-ink">The failed rebase was rolled back at <code>{String(run.pending_data?.worktree ?? run.worktree_path ?? "the worktree")}</code>. The run commit is intact; retry Accept to use the latest default branch.</p>
          <p className="mt-1 font-mono text-xs text-ink-muted">base {String(run.pending_data?.base_sha ?? "—")} · default {String(run.pending_data?.default_sha ?? "—")}</p>
          <ul className="mt-2 list-disc pl-5 font-mono text-sm text-ink-secondary">
            {(run.pending_data?.conflicting_files as unknown[]).map((file) => <li key={String(file)}>{String(file)}</li>)}
          </ul>
          <p className="mt-2 text-sm text-ink-muted">Lawful options: retry acceptance unchanged, explicitly try an additive-only union followed by the full gate, or reject. Edits and deletions are never auto-resolved.</p>
        </section>
      )}
      {shownWarning && (
        <section data-testid="run-warning" className="m-2 rounded-card border border-serious p-3">
          <h2 className="mb-1 text-sm font-medium" style={{ color: "var(--status-serious)" }}>Warning</h2>
          <p className="whitespace-pre-wrap break-words text-sm text-ink">{shownWarning}</p>
        </section>
      )}
      {run.failure && (
        <section
          data-testid="run-failure"
          className={`m-2 rounded-card border p-3 ${run.status === "failed" ? "border-critical" : "border-hairline"}`}
        >
          <h2 className={`mb-1 text-sm font-medium ${run.status === "failed" ? "text-critical" : "text-ink"}`}>
            {run.status === "failed" ? "Why it failed" : "Why it stopped"}
          </h2>
          <p className="text-sm text-ink" data-testid="run-failure-summary">{plainFailure(run.failure, run)}</p>
          <details className="mt-2 text-sm" data-testid="run-failure-details">
            <summary className="cursor-pointer text-xs text-ink-muted">Technical details</summary>
            <pre className="mt-1 max-h-48 overflow-auto whitespace-pre-wrap break-words rounded bg-surface2 p-2 text-xs text-ink-secondary">{run.failure}</pre>
            {structureFailure && (
              <p className="mt-2 text-sm text-ink-secondary" data-testid="structure-failure-detail">
                {String(structureFailureData.reason ?? "structure guard stopped") === "stalled"
                  ? String(structureFailureData.stall_cause ?? "") === "repeated_findings"
                    ? `Stopped early at repair ${Number(structureFailureData.attempt ?? 0)}/${Number(structureFailureData.max_attempts ?? 0)} because the exact finding set repeated; the best checkpoint has ${Number(structureFailureData.best_problem_count ?? 0)} findings.`
                    : `Stopped early at repair ${Number(structureFailureData.attempt ?? 0)}/${Number(structureFailureData.max_attempts ?? 0)}: ${Number(structureFailureData.stagnant_attempts ?? 0)}/${Number(structureFailureData.stagnation_limit ?? 0)} consecutive patches did not improve the best checkpoint (${Number(structureFailureData.best_problem_count ?? 0)} findings).`
                  : `Exhausted ${Number(structureFailureData.attempt ?? 0)}/${Number(structureFailureData.max_attempts ?? 0)} structure repair attempts; the best checkpoint still has ${Number(structureFailureData.best_problem_count ?? 0)} findings.`}
              </p>
            )}
          </details>
          {run.stage === "test" && /retire-test|working tree is dirty|commit or clean/i.test(run.failure) && (
            <a className="mt-2 inline-block text-sm underline" href={routeHref({ name: "projects" })}>Clean or commit the workspace</a>
          )}
          {run.local_only && <RecoveryControls client={client} projectId={run.project_id} commitSHA={run.commit_sha} />}
          <div className="mt-2" data-testid="run-failure-consultant">
            <ChatAbout
              key={run.id}
              client={client}
              projectId={run.project_id}
              aboutKind="run"
              aboutId={run.id}
              ducklings={fleet}
              label={`Ask the consultant about this ${run.status === "failed" ? "failure" : "stop"}`}
              placeholder="What do you want to understand about this run?"
              initialMessage={`Please explain why this run ${run.status === "failed" ? "failed" : "stopped"}. Distinguish the root cause from downstream symptoms and recommend the safest next action in Ducklab.`}
            />
          </div>
        </section>
      )}

      {rejectedDocumentDraft && (
        <section data-testid="run-rejected-draft" className="m-2 rounded-card border border-hairline p-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <h2 className="text-sm font-medium text-ink">This rejected draft is still on disk</h2>
              <p className="text-xs text-ink-muted">
                Open its document to reuse the original brief, or discard this exact draft here.
              </p>
            </div>
            <div className="flex items-center gap-2">
              <a
                data-testid="run-draft-controls"
                href={routeHref({ name: "cycle", stage: stageToRevise })}
                className="rounded border border-hairline px-2 py-1 text-xs"
              >
                Open draft controls
              </a>
              <button
                type="button"
                data-testid="run-discard-draft"
                onClick={() => {
                  setActionError(null);
                  void client
                    .artifactDiscard(run.project_id, stageKind)
                    .then(() => setProposal(null))
                    .catch((e) => setActionError(e instanceof Error ? e.message : String(e)));
                }}
                className="rounded border border-hairline px-2 py-1 text-xs"
              >
                Discard draft
              </button>
            </div>
          </div>
        </section>
      )}

      {/* WHAT CHANGED, where the reading order wants it: verdict, findings,
          then the diff — a finished build's deliverable lived at the very
          bottom of the page, "open by default" and never seen. The bottom
          tab bar drops its diff tab while this section owns it. */}
      {finished && codeRun && (diff || testHunks) && (
        <section className="m-2 rounded-card border border-hairline p-3" data-testid="diff-inline">
          <h2 className="mb-2 text-sm font-medium text-ink">what changed</h2>
          {testHunks && (
            <section className="mb-3 rounded-card border border-serious p-2" data-testid="tests-modified">
              <p className="mb-2 text-sm text-serious">
                this change edits tests; read these hunks before accepting
              </p>
              <DiffView files={parseDiff(testHunks)} />
            </section>
          )}
          {diff && <DiffView files={parseDiff(diff)} />}
        </section>
      )}

      {/* The stage run's subject IS a document. The lanes show the council
          arguing; this is the thing being decided, rendered where the
          decision happens — before this, a spec run paused at its gate
          offering Accept over a diff tab that is empty by design. */}
      {proposal && (proposal.markdown || proposal.diff) && (
        <section data-testid="stage-proposal" className="m-2 rounded-card border border-hairline p-3">
          <h2 className="text-sm text-ink-muted">the proposal — what Accept would approve</h2>
          {proposal.markdown && (
            <div className="mt-2 max-h-[50vh] overflow-y-auto overscroll-contain">
              <Prose body={proposal.markdown} suppress={[]} className="space-y-2 text-sm text-ink-secondary" />
            </div>
          )}
          {proposal.diff && proposal.diff.trim() !== "" && (
            <details className="mt-2">
              <summary className="cursor-pointer text-xs text-ink-muted">
                what changed against the approved document
              </summary>
              <div className="mt-1">
                <DiffView files={parseDiff(proposal.diff)} />
              </div>
            </details>
          )}
        </section>
      )}

      {/* What the gate is actually asking about. The proposals were written to
          the event stream in full and nothing rendered them, so a triage run
          paused offering Accept and Reject with the thing being decided nowhere
          on screen. */}
      {/* One bad report does not poison the others: the batch carries on and
          the failure is written down. Nothing rendered it, so a run that
          triaged two of three looked exactly like one that triaged two, and the
          third stayed open with no explanation anywhere a person would look. */}
      {/* The triage's RESULT, as a card — it used to live only as the raw
          JSON tail of the transcript. Severity, duplicate, component and the
          proposed task, per report; the reasoning stays in the transcript. */}
      {run.stage === "triage" && triage.length > 0 && (
        <section data-testid="triage-results" className="m-2 rounded-card border border-hairline p-3">
          <h2 className="mb-2 text-sm font-medium text-ink">triaged {triage.length} report{triage.length === 1 ? "" : "s"}</h2>
          <ul className="space-y-2 text-sm">
            {triage.map((t) => (
              <li key={t.bug} data-testid={`triage-result-${t.bug}`}>
                <div className="flex flex-wrap items-baseline gap-2">
                  <span className="font-mono text-xs text-ink-muted">{t.bug}</span>
                  {t.severity && <span className="text-xs" style={{ color: `var(--status-${t.severity === "critical" ? "critical" : t.severity === "high" ? "serious" : t.severity === "low" ? "good" : "warning"})` }}>{t.severity}</span>}
                  <span className="text-xs text-ink-muted">{t.duplicate_of ? `duplicate of ${t.duplicate_of}` : "not a duplicate"}</span>
                  {t.component && <span className="text-xs text-ink-muted">· {t.component}</span>}
                  {t.reproducible !== undefined && <span className="text-xs text-ink-muted">· {t.reproducible ? "reproducible" : "not reproducible"}</span>}
                </div>
                {t.task_title && <div className="mt-0.5 text-ink">→ {t.task_title}</div>}
                {t.reason && <p className="mt-0.5 line-clamp-2 text-xs text-ink-muted" title={t.reason}>{t.reason}</p>}
                {(t.suspected_files ?? []).length > 0 && (
                  <div className="mt-0.5 flex flex-wrap gap-1">{t.suspected_files!.map((f) => <span key={f} className="rounded border border-hairline px-1 font-mono text-[11px] text-ink-muted">{f}</span>)}</div>
                )}
              </li>
            ))}
          </ul>
        </section>
      )}
      {triageFailed.length > 0 && (
        <section
          data-testid="triage-failures"
          className="m-2 rounded-card border border-critical p-3"
        >
          <h2 className="text-sm font-medium text-critical mb-2">
            Could not classify · {triageFailed.length} report
            {triageFailed.length === 1 ? "" : "s"}
          </h2>
          <ul className="space-y-1 text-sm">
            {triageFailed.map((f) => (
              <li key={f.bug} data-testid="triage-failure">
                <span className="font-mono text-ink">{f.bug}</span>{" "}
                <span className="text-ink-secondary">{f.error}</span>
              </li>
            ))}
          </ul>
          <p className="mt-2 text-xs text-ink-muted">
            These stay open. Accepting this run applies only the ones above.
          </p>
        </section>
      )}

      {triage.length > 0 && (
        <section
          data-testid="triage-proposals"
          className="m-2 rounded-card border border-hairline p-3"
        >
          <h2 className="text-sm font-medium text-ink mb-2">
            Proposed classification · {triage.length} report
            {triage.length === 1 ? "" : "s"}
          </h2>
          <ul className="space-y-3">
            {triage.map((t) => (
              <li key={t.bug} data-testid="triage-proposal" className="text-sm">
                <div className="flex flex-wrap items-baseline gap-2">
                  <span className="font-mono text-ink">{t.bug}</span>
                  {t.severity && <StatusChip role="warning" label={t.severity} />}
                  {t.component && <span className="text-ink-secondary">{t.component}</span>}
                  {t.duplicate_of && (
                    <span className="text-ink-muted">duplicate of {t.duplicate_of}</span>
                  )}
                </div>
                {t.task_title && (
                  <div className="mt-1 text-ink">
                    would become a task: <span className="text-ink-secondary">{t.task_title}</span>
                  </div>
                )}
                {t.reason && (
                  <p className="mt-1 whitespace-pre-wrap text-ink-secondary">{t.reason}</p>
                )}
                {t.suspected_files && t.suspected_files.length > 0 && (
                  <p className="mt-1 font-mono text-xs text-ink-muted">
                    {t.suspected_files.join(" · ")}
                  </p>
                )}
                {(t.proposal ?? []).length > 0 && (
                  <ol className="mt-1 space-y-1 text-xs" data-testid="triage-proposal-split">
                    {t.proposal!.map((p, i) => (
                      <li key={i}>
                        <span className="text-ink">{i + 1}. {p.title}</span>
                        {(p.acceptance ?? []).length > 0 && (
                          <span className="text-ink-secondary"> — {p.acceptance!.join("; ")}</span>
                        )}
                        {(p.owns ?? []).length > 0 && (
                          <span className="font-mono text-ink-muted"> · owns {p.owns!.join(", ")}</span>
                        )}
                      </li>
                    ))}
                  </ol>
                )}
                {t.proposal_repair && (
                  <p className="mt-1 text-xs text-ink-muted" data-testid="triage-proposal-repair">{t.proposal_repair}</p>
                )}
                {/* B-523: B-014's gate looked green, and promote then refused
                    the split three times. The refusal belongs here, where the
                    decision is made, with what to do about it. */}
                {t.promote_blocker && (
                  <div role="alert" data-testid="triage-promote-blocker" className="mt-1 rounded border border-critical p-2 text-xs">
                    <p className="font-medium text-critical">promote will refuse this split as written</p>
                    <p className="mt-0.5 whitespace-pre-wrap text-ink-secondary">{t.promote_blocker}</p>
                    {t.promote_fix && <p className="mt-0.5 whitespace-pre-wrap text-ink">fix: {t.promote_fix}</p>}
                  </div>
                )}
              </li>
            ))}
          </ul>
        </section>
      )}


      {(actionError || relaunchError) && (
        <p className="m-2 text-critical" role="alert" data-testid={actionError ? "abort-error" : "action-error"}>
          action failed: {actionError ?? relaunchError}
        </p>
      )}
      {acceptState.kind === "error" && (
        <p className={`m-2 ${acceptState.interrupted ? "text-warning" : "text-critical"}`} data-testid="accept-error">
          {acceptState.interrupted ? "accept interrupted — nothing was decided" : "accept failed"}: {acceptState.message}
        </p>
      )}
      {acceptState.kind === "pending" && acceptState.verifying && (
        <p className="m-2 text-ink-secondary" data-testid="accept-verifying">
          {acceptingLabel(acceptState)} — the engine continues on its own; the outcome appears here
        </p>
      )}
      {acceptState.kind === "committed" && !publicationFailure && !effectivePublicationInfo && (
        <p className="m-2 text-good" data-testid="accept-committed">
          committed {acceptState.sha.slice(0, 8)}
        </p>
      )}
      {effectivePublicationInfo && !publicationFailure && (
        <p className="m-2 text-ink-secondary" data-testid="publication-local-only">{effectivePublicationInfo}</p>
      )}
      {publicationFailure && (
        <section className="m-2 rounded-card border border-warning p-3" data-testid="publication-failure">
          <p className="text-sm text-ink">committed locally as {publicationFailure.sha}; push failed: {publicationFailure.error}</p>
          <button type="button" data-testid="retry-publication" className="mt-2 rounded border border-hairline px-2 py-1 text-sm" onClick={() => {
            void client.projectPush(projectId).then(() => setPublicationFailure(null)).catch((e) => setPublicationFailure((current) => current ? { ...current, error: e instanceof Error ? e.message : String(e) } : current));
          }}>Retry push to {publication.remote}/{publication.base}</button>
        </section>
      )}

      {/* Yolo resumes immediately after an advisor answer. This is deliberately
          not a human question card: it records who answered and leaves the
          question and answer visible for the operator to inspect. */}
      {advisorAutoAnswers.map((event) => {
        const data = event.data ?? {};
        const author = String(data.author ?? "advisor").replace(/^advisor:/, "").replace(" (yolo)", "");
        return (
          <section key={`${event.seq ?? ""}:${String(data.question_id ?? "")}`} className="m-2 rounded-card border border-warning p-3" data-testid="advisor-auto-answer">
            <StatusChip role="warning" label={`answered by ${author} under yolo`} />
            <p className="mt-2 text-sm text-ink">{String(data.question ?? "")}</p>
            <p className="mt-1 whitespace-pre-wrap text-sm text-ink-secondary">{String(data.answer ?? "")}</p>
          </section>
        );
      })}

      {/* The chat's composer does NOT live here: it is pinned to the bottom
          of the view, where the conversation grows toward it — the reply box
          at the top had the person scrolling down to read and back up to
          answer, on every turn. */}
      {/* B-261: a plain gate's "waiting for you" strip duplicated the decision
          card. The strip stays for pauses that carry a question or a reason. */}
      {pending && pending.kind !== "chat" && !decisionOpen && (
        <section className="m-2 rounded-card border border-hairline p-3" data-testid="pending-human">
          <StatusChip role="serious" label={`waiting for you — ${pending.kind}`} />
          {pending.detail && !pending.question && (
            <p className="mt-1 whitespace-pre-wrap break-words text-sm text-ink" data-testid="pending-detail">
              {pending.detail}
            </p>
          )}
          {/* When Abort is the only door, say so — "waiting for you" over a
              provider pause read as a missing Resume button. */}
          {["provider", "error", "budget"].includes(pending.kind) && !next.includes("resume") && (
            <p className="mt-1 text-sm text-ink-muted" data-testid="pending-abort-only">
              A {run.stage} run cannot be resumed once stopped — Abort is the only door, and it loses
              nothing: {run.stage === "release" ? "Draft next release rewrites the notes from the record" : "starting it again rebuilds from the record"}.
            </p>
          )}
          {pending.question && (
            <div className="mt-2">
              <p className="text-ink">{pending.question}</p>
              <QuestionOptions
                options={pending.options ?? questionOptions(run.pending_data?.options)}
                onChoose={(option) => client.answer(runId, pending.questionId ?? "", option).catch(() => {})}
                testId="question-option"
              />
              {pending.advisorPending && (
                <p className="mt-1 text-sm text-ink-muted" data-testid="advisor-pending"><span className="cog-turn" aria-hidden="true">⚙</span> {pending.advisorPending} is preparing a recommendation</p>
              )}
              {pending.detail && pending.kind === "question" && !pending.advice && (
                <p className="mt-1 text-sm text-critical" data-testid="advice-failed">Advisor recommendation failed: {pending.detail}</p>
              )}
              {pending.advice && (
                <div className="mt-2 rounded border border-hairline p-2" data-testid="advice">
                  <p className="text-xs text-ink-muted">
                    {pending.advisor ?? "the advisor"} recommends:
                  </p>
                  <p className="mt-1 whitespace-pre-wrap text-sm text-ink">{pending.advice}</p>
                  <button
                    type="button"
                    data-testid="advice-use"
                    onClick={() =>
                      client.answer(runId, pending.questionId ?? "", pending.advice!).catch(() => {})
                    }
                    className="mt-2 rounded border border-good px-2 py-1 text-sm text-good"
                  >
                    Answer with this
                  </button>
                </div>
              )}
              <div className="mt-1 flex gap-2">
                <input
                  aria-label="answer"
                  value={answer}
                  onChange={(e) => setAnswer(e.target.value)}
                  className="flex-1 rounded border border-hairline bg-surface2 px-2 py-1"
                />
                <button
                  type="button"
                  data-testid="answer-button"
                  onClick={() => client.answer(runId, pending.questionId ?? "", answer).catch(() => {})}
                  className="rounded border border-hairline px-2 py-1 text-sm"
                >
                  Answer
                </button>
              </div>
			  {laneWidening.length > 0 && (
				<div className="mt-2 rounded border border-serious p-2" data-testid="lane-widening-offer">
				  <p className="text-sm text-ink">This question names work outside the task's approved lane:</p>
				  <p className="mt-1 font-mono text-xs text-ink-secondary">{laneWidening.join(", ")}</p>
				  <button
					type="button"
					data-testid="widen-lane-and-resume"
					onClick={() => client.answer(runId, pending.questionId ?? "", `Approved lane amendment: ${laneWidening.join(", ")}`, laneWidening).catch(() => {})}
					className="mt-2 rounded border border-serious px-2 py-1 text-sm text-serious"
				  >
					Widen lane and resume
				  </button>
				</div>
			  )}
            </div>
          )}
        </section>
      )}

      <div className="p-4">
        {/* min-w-0: a flex/grid column will not shrink below its content
            without it, so one long unbroken thinking line forced the column
            wide and shoved the rail off the window's edge on resize. */}
        <section data-testid="conversation" className="min-w-0">
          {rosterEntries.length > 0 && (
            <div className="mb-3" data-testid="run-seat-chips">
              <SeatChips entries={rosterEntries} fleet={fleet} measured={measured} activeDuckling={pending?.advisorPending} />
            </div>
          )}
          {/* Viewport-relative, so it adapts to the window without depending on
              a chain of parent heights resolving — which is what broke. */}
          <VirtualList items={turns} height="60vh" followTail={liveNow} getItemKey={(turn) => turn.key}>
            {(t, i) => {
              // A finished turn folds to its summary; the LIVE turn and the
              // last one stay open — that is where the reader's eyes are.
              // Human chat messages never fold: they are short and they ARE
              // the conversation.
              // A role is part of a turn's identity: a round can contain
              // multiple actors at the same coordinates. `t.key` also keeps
              // synthetic transcript entries distinct from model turns.
              const turnKey = `${t.role}:${t.key}`;
              const foldable = t.done && !t.messageOnly;
              const isCollapsed = foldable && !(turnChoice[turnKey] ?? i === turns.length - 1);
              return (
                <ConversationTurn
                  block={t}
                  roster={roster}
                  color={ducklingColors[t.duckling]}
                  streamed={t.messageOnly || !t.streamKey ? undefined : deltas[t.streamKey]}
                  reasoning={t.messageOnly || !t.streamKey ? t.reasoning : (reasoning[t.streamKey] ?? t.reasoning)}
                  collapsed={isCollapsed}
                  deliverableTexts={deliverables?.lines.map((l) => l.text)}
                  deliverableMeasured={deliverables?.measured}
                  onToggle={
                    foldable
                      ? () => setTurnChoice((c) => ({ ...c, [turnKey]: isCollapsed }))
                      : undefined
                  }
                />
              );
            }}
          </VirtualList>
          {/* Configuration diagnosis is a companion to a chat answer, not a
              replacement for it. Keep this note in the conversation column,
              after the transcript, so a doctor finding cannot cover the
              consultant's reply or make an unanswered question look answered
              by a card. */}
          {run.stage === "chat" && visibleChatConfigProposals.length > 0 && (
            <section className="m-2 rounded-card border border-warning p-3" data-testid="chat-config-amendments">
              <p className="text-sm text-ink-secondary">
                the doctor also found {visibleChatConfigProposals.length} configuration finding{visibleChatConfigProposals.length === 1 ? "" : "s"} — review {visibleChatConfigProposals.length === 1 ? "it" : "them"} below
              </p>
              {visibleChatConfigProposals.map((event, index) => {
                const data = event.data ?? {};
                const key = typeof data.key === "string" ? data.key : "";
                const proposed = typeof data.new === "string" ? data.new : typeof data.proposed === "string" ? data.proposed : "";
                const reason = typeof data.why === "string" ? data.why : typeof data.reason === "string" ? data.reason : "";
                if (!key) return null;
                return <ConfigAmendmentCard key={event.seq ?? index} client={client} projectId={run.project_id} finding={{ key, proposed, reason }} old={typeof data.old === "string" ? data.old : ""} why={reason} onDismiss={() => setDismissedConfigProposals((current) => new Set(current).add(String(event.seq ?? index)))} />;
              })}
            </section>
          )}
      {/* The chat composer, attached to the conversation box itself: the
          transcript scrolls INSIDE the list above, so sitting right under it
          keeps the reply box in reach without floating over the timeline and
          the model-calls dock, which a viewport-sticky composer did. */}
      {chatLive && (
        <ChatComposer client={client} run={run} ducklings={fleet} waiting={pending?.kind === "chat"} />
      )}
        </section>

      </div>


      {/* The bottom dock: timeline and tab bar pinned together to the
          viewport's bottom edge while the transcript scrolls — the same
          "consulted, not read" contract as the rail. The tab bar lived below
          a build's long diff and went unseen: calls looked absent from build
          runs when it was one unscrolled click away. Except in a live chat:
          the composer owns the bottom edge there. */}
      {/* Sticky only while the run works: mid-transcript the dock is
          consulted, not read. On a finished run the reading is top-to-bottom
          — verdict, findings, what changed — and a dock pinned to the
          viewport under an empty stretch read as another page's footer. */}
      <div
        className={finished ? "border-t border-hairline" : chatLive ? "border-t border-hairline" : "mt-auto sticky bottom-0 z-10 border-t border-hairline bg-page"}
        data-testid="bottom-dock"
      >
        <div className={codeRun ? "px-4 pt-2" : "flex flex-wrap items-center gap-x-4 px-4 pt-1"}>
          <ToolTimeline calls={timeline} />
        </div>

        {/* A tab with nothing in it is dimmed and counted, so an empty one
            reads as "there was none" rather than "something failed to load".
            A run with no candidates is not a broken run — solo, pair and
            split never have any. */}
        <nav className={codeRun ? "mt-1 flex gap-2 px-4" : "flex gap-2 px-4 pb-1"}>
        {(codeRun
          ? (([
              ["diff", testHunks ? "edits tests" : diff ? undefined : "empty"],
              ["verify", verify ? undefined : "no output"],
              ["candidates", candidates.length ? String(candidates.length) : "none"],
              ["calls", calls.length ? String(calls.length) : "none"],
            ] as [Tab, string | undefined][])
              // A section that is empty BY DESIGN is not announced on a
              // finished run: "candidates none" on every solo build taught
              // the eye to skip the bar — and the diff moves up beside the
              // verdict once the run ends, so its tab goes with it.
              .filter(([t, note]) => !(finished && t === "candidates" && note === "none"))
              .filter(([t]) => !(t === "diff" && finished && (diff || testHunks))))
          : // A document, triage or chat run has no diff, no gate output and
            // no candidates BY DESIGN — three dimmed tabs whose empty states
            // all truthfully said "none" taught the eye to skip the bar
            // entirely, including the one tab that mattered.
            ([["calls", calls.length ? String(calls.length) : "none"]] as [Tab, string | undefined][])
        ).map(([t, note]) => (
          <button
            key={t}
            type="button"
            onClick={() => {
              if (shownTab === t) {
                setTabsFolded((v) => !v);
              } else {
                setTab(t);
                setTabsFolded(false);
              }
              // The panel sits below the dock's natural position; a click
              // from mid-transcript must land the reader on the content.
              requestAnimationFrame(() =>
                tabPanelRef.current?.scrollIntoView?.({ behavior: "smooth", block: "start" }),
              );
            }}
            data-testid={`tab-${t}`}
            className={`px-2 py-1 text-sm ${shownTab === t && !tabsFolded ? "text-ink" : "text-ink-muted"}`}
          >
            {shownTab === t && (
              <span aria-hidden="true" className="mr-1 text-xs">
                {tabsFolded ? "›" : "⌄"}
              </span>
            )}
            {/* The timeline above counts TOOL calls; this tab counts calls
                to the MODEL. Two counters labelled alike read as one broken
                counter. */}
            {t === "calls" ? "model calls" : t}
            {note && <span className="ml-1 text-xs text-ink-muted">{note}</span>}
          </button>
        ))}
        </nav>
      </div>

      {!tabsFolded && (
      <div className="p-2" ref={tabPanelRef}>
        {/* The test hunks come first, above the rest of the diff, because the
            whole point is that they are read before the decision and not
            after. Not a blocker — sometimes a test is genuinely wrong (05
            §5.3) — so the Accept button stays exactly where it was. */}
        {shownTab === "diff" && !(finished && (diff || testHunks)) && testHunks && (
          <section
            className="mb-3 rounded-card border border-serious p-2"
            data-testid="tests-modified"
          >
            <p className="mb-2 text-sm text-serious">
              this change edits tests; read these hunks before accepting
            </p>
            <DiffView files={parseDiff(testHunks)} />
          </section>
        )}
        {shownTab === "diff" && !(finished && (diff || testHunks)) &&
          (diff ? (
            <DiffView files={parseDiff(diff)} />
          ) : (
            <p className="p-2 text-sm text-ink-muted" data-testid="diff-empty">
              {run.status === "running"
                ? "Nothing written yet."
                : "This run changed no files."}
            </p>
          ))}
        {shownTab === "verify" &&
          (verify ? (
            <pre className="overflow-x-auto bg-surface2 p-2 font-mono text-xs">{verify}</pre>
          ) : (
            <p className="p-2 text-sm text-ink-muted" data-testid="verify-empty">
              {gate?.unverified
                ? "No gate could run, so nothing was verified."
                : "The gate ran and printed nothing, which is what passing looks like."}
            </p>
          ))}
        {shownTab === "candidates" &&
          (candidates.length === 0 ? (
            <p className="p-2 text-sm text-ink-muted">
              Only a tournament produces candidates; this run is {run.mode}.
            </p>
          ) : (
            <div className="flex flex-col gap-2">
              {candidates.map((c) => (
                <CandidateCard key={c.label} candidate={c} applied={c.gate === "green"} />
              ))}
            </div>
          ))}

        {shownTab === "calls" &&
          (calls.length === 0 ? (
            <p className="text-sm text-ink-muted" data-testid="calls-empty">
              No model calls recorded for this run.
            </p>
          ) : (
            <ul className="flex flex-col gap-2" data-testid="calls">
              {calls.map((c) => (
                <LLMCallRow key={c.seq} call={c} color={ducklingColors[c.duckling]} />
              ))}
            </ul>
          ))}
      </div>
      )}
        </div>

        {railOpen && compactRun && <button type="button" aria-label="Close run details" className="fixed inset-0 z-40 bg-ink/20" onClick={toggleRail} />}
        {railOpen ? (
        <aside
          data-testid="run-rail"
          role={compactRun ? "dialog" : undefined}
          aria-modal={compactRun ? "true" : undefined}
          aria-label={compactRun ? "Run details" : undefined}
          // overscroll-contain: the dock's scroll ends AT the dock. Without
          // it, reaching its bottom chained the wheel into the page scroller
          // and the transcript crawled away under a rail that felt "linked".
          className={compactRun
            ? "fixed inset-y-0 right-0 z-50 flex h-full w-full max-w-md flex-col gap-3 overflow-y-auto overscroll-contain border-l border-hairline bg-page p-4 shadow-2xl"
            : `sticky top-14 flex w-72 shrink-0 flex-col gap-3 self-start overflow-y-auto overscroll-contain border-l border-hairline p-4 ${finished ? "max-h-[calc(100vh-12rem)]" : "h-[calc(100vh-12rem)]"}`}
        >
          <button
            type="button"
            data-testid="run-rail-hide"
            onClick={toggleRail}
            title="hide the rail (a strip stays to bring it back)"
            className="self-end text-xs text-ink-muted underline"
          >
            hide
          </button>
          {budget && finished && (
            /* A finished run's meters measure nothing any more; one line of
               what it actually spent, spenders beneath. */
            <div className="rounded-card border border-hairline p-3" data-testid="spent-line">
              <div className="text-sm text-ink-muted">spent</div>
              <div className="mt-1 text-sm text-ink tabular-nums" data-testid="spent-header">{money(budget.usd)} · {tokens(budget.tokens)} tokens · {Math.round(budget.turns)} turn{Math.round(budget.turns) === 1 ? "" : "s"} · {elapsedLabel}</div>
              <dl className="mt-2 border-t border-hairline pt-2 text-xs" data-testid="spend-by-duckling-done">
                {perDuckling.filter(([, v]) => (v?.calls ?? 0) > 0).map(([id, v]) => (
                  <div key={id} className="flex justify-between gap-2">
                    <dt className="truncate"><span style={{ color: ducklingColors[id] }}>{id}</span>{rolesByDuckling[id] && <span className="ml-1.5 text-ink-muted">{rolesByDuckling[id].join(" · ")}</span>}</dt>
                    <dd className="shrink-0 tabular-nums text-ink-muted">{tokens(v?.tokens ?? 0)} · {money(v?.cost_usd ?? 0)}</dd>
                  </div>
                ))}
              </dl>
            </div>
          )}
          {budget && !finished && (
            <div className="rounded-card border border-hairline p-3">
              <div className="text-sm text-ink-muted">budget</div>
              <div className="mt-1 text-sm text-ink tabular-nums" data-testid="budget-header">{money(budget.usd)} · {tokens(budget.tokens)} tokens · {Math.round(budget.turns)} turn{Math.round(budget.turns) === 1 ? "" : "s"} · {elapsedLabel}</div>
              <div className="mt-2 flex flex-col gap-2">
                {/* While the run lives, each cap carries its own "no cap"
                    checkbox: a run near a ceiling gets headroom in place —
                    per-cap, one-way, recorded — instead of dying at the limit
                    and losing the work. The engine's budget event refreshes
                    the meter the moment the lift lands. */}
                <BudgetMeter
                  label="tokens" used={budget.tokens} limit={limit.tokens} format={tokens}
                  inFlight={inFlightTokens}
                  lift={canLift ? { onLift: () => void client.runBudgetLift(run.id, "tokens").then((r) => useRuns.getState().setRun(r)).catch(() => {}) } : undefined}
                />
                <BudgetMeter
                  label="cost" used={budget.usd} limit={limit.usd} format={money}
                  lift={canLift ? { onLift: () => void client.runBudgetLift(run.id, "usd").then((r) => useRuns.getState().setRun(r)).catch(() => {}) } : undefined}
                />
                <BudgetMeter
                  label="turns"
                  used={budget.turns}
                  limit={limit.turns}
                  format={(n) => String(Math.round(n))}
                  lift={canLift ? { onLift: () => void client.runBudgetLift(run.id, "turns").then((r) => useRuns.getState().setRun(r)).catch(() => {}) } : undefined}
                />
                <BudgetMeter
                  label="wallclock"
                  used={budget.wallclock_s}
                  limit={limit.wallclock_s}
                  format={(seconds) => duration(seconds * 1000)}
                  lift={canLift ? { onLift: () => void client.runBudgetLift(run.id, "wallclock").then((r) => useRuns.getState().setRun(r)).catch(() => {}) } : undefined}
                />
                {/* Not a meter — the per-reply call cap inside the agent
                    loop, the ceiling a reviewer once died on at exactly call
                    one hundred. The lift lands mid-reply: every live loop
                    consults it before its next call. */}
                <div
                  className="flex items-baseline justify-between gap-2 text-sm text-ink-secondary"
                  data-testid="calls-cap"
                >
                  <span>calls / reply</span>
                  <span className="flex items-baseline gap-2">
                    {/* The last observed reply against its real cap, live or
                        archived, from the loop's own count — the only source
                        that knows both requested and effective values. */}
                    <span className="tabular-nums" data-testid="calls-cap-value">
                      {(() => {
                        for (let i = events.length - 1; i >= 0; i--) {
                          const e = events[i]!;
                          if (e.type === "reply_call") {
                            const d = e.data as { n?: number; max?: number; source?: string; requested?: number; ceiling?: number; ceiling_source?: string; reserve?: number; reserve_source?: string; reserve_duckling?: string; reserve_lifted?: boolean };
                            const max = d.max ?? 0;
                            const count = `${d.n ?? "?"} / ${max >= 10000 ? "no cap" : max}`;
                            if (d.ceiling && d.requested && d.requested > max) {
                              const requested = d.requested >= 10000 ? "no cap" : d.requested;
                              return `${count} · ${d.ceiling_source ?? "hard ceiling"} (${d.source ?? "default"} requested ${requested})`;
                            }
                            if (d.reserve) {
                              const owner = d.reserve_duckling ? ` for ${d.reserve_duckling}` : "";
                              return `${count} · ${d.source ?? "default"} · ${d.reserve_source ?? "pair reserve"} ${d.reserve}${owner}${d.reserve_lifted ? " lifted" : ""}`;
                            }
                            return d.source ? `${count} · ${d.source}` : count;
                          }
                        }
                        return run.agent_turns === -1 ? "no cap" : run.agent_turns ? String(run.agent_turns) : "default";
                      })()}
                    </span>
                    {canLift && (
                      <label
                        className="flex items-center gap-1 text-xs text-ink-muted"
                        title={
                          run.agent_turns === -1
                            ? "no cap on calls per reply — the budgets still guard"
                            : "remove the per-reply call cap now, mid-flight (cannot be undone)"
                        }
                      >
                        <input
                          type="checkbox"
                          data-testid="lift-calls"
                          checked={run.agent_turns === -1}
                          disabled={run.agent_turns === -1}
                          onChange={() => void client.runBudgetLift(run.id, "calls").then((r) => useRuns.getState().setRun(r)).catch(() => {})}
                        />
                        no cap
                      </label>
                    )}
                  </span>
                </div>
                {events.some((e) => e.type === "reply_call" && Boolean((e.data as { reserve_lifted?: boolean }).reserve_lifted)) && (
                  <p className="text-xs text-warning" data-testid="pair-reserve-warning">
                    The small-seat pair reserve was lifted; the independent reviewer's slot may starve before review begins.
                  </p>
                )}
              </div>
              {/* One tracker serves every duckling and every turn, so the run's
                  total cannot say which model is burning it. In a mode with two
                  models that is usually the only question worth asking. */}
              {/* Even a solo run's one row earns its place: it is the answer
                  to "who is doing this" once the turn header has scrolled
                  away, with the live share beside the name. */}
              {perDuckling.length > 0 && (
                <dl className="mt-3 border-t border-hairline pt-2 text-xs" data-testid="spend-by-duckling">
                  {perDuckling.map(([id, d]) => (
                    <div key={id} className="flex justify-between gap-2">
                      <dt className="min-w-0 truncate">
                        <span style={{ color: ducklingColors[id] }}>{id}</span>
                        {rolesByDuckling[id] && (
                          <span className="ml-1.5 text-ink-muted">{rolesByDuckling[id].join(" · ")}</span>
                        )}
                      </dt>
                      {d && d.calls > 0 ? (
                        <dd className="shrink-0 tabular-nums text-ink-secondary">
                          {tokens(d.tokens)} · {money(d.cost_usd)} · {d.calls} call
                          {d.calls === 1 ? "" : "s"}
                          {(d.reasoning_tokens ?? 0) > 0 && (d.content_tokens ?? 0) === 0 && (
                            <span className="ml-1 text-warning" data-testid={`reasoning-ratio-${id}`} title={`${tokens(d.reasoning_tokens ?? 0)} reasoning tokens and no visible-content tokens`}>
                              · thinking-only
                            </span>
                          )}
                          {(d.content_tokens ?? 0) > 0 && (d.reasoning_tokens ?? 0) >= reasoningContentRatioWarning * (d.content_tokens ?? 0) && (
                            <span className="ml-1 text-warning" data-testid={`reasoning-ratio-${id}`} title={`${tokens(d.reasoning_tokens ?? 0)} reasoning tokens vs ${tokens(d.content_tokens ?? 0)} visible-content tokens`}>
                              · {Math.round((d.reasoning_tokens ?? 0) / (d.content_tokens ?? 1))}× thinking/content
                            </span>
                          )}
                        </dd>
                      ) : (
                        <dd className="shrink-0 text-ink-muted">
                          {runIsLive ? "no calls yet" : "never called"}
                        </dd>
                      )}
                    </div>
                  ))}
                </dl>
              )}
            </div>
          )}
          {originTrace !== null && (
            <details className="rounded-card border border-hairline p-3" data-testid="run-origin-panel">
              <summary className="cursor-pointer select-none text-ink">
                <span className="ml-1 text-sm font-medium">why this run exists</span>
                <span className="mt-1 block truncate pl-4 text-xs text-ink-muted" data-testid="run-origin-summary">{originSummary}</span>
              </summary>
              <div className="mt-3 border-t border-hairline pt-3">
                {originTrace.length === 0 ? (
                  <p className="text-sm text-ink-muted" data-testid="run-origin-none">this run has no document behind it — worth knowing</p>
                ) : (() => {
                  const requirement = originTrace.find((crumb) => {
                    const kind = traceKind(crumb);
                    return kind.includes("require") || kind === "req" || crumb.id.toLowerCase().startsWith("req");
                  }) ?? originTrace[originTrace.length - 1];
                  const sentence = (requirement?.body ?? requirement?.title ?? "").trim();
                  const firstSentence = sentence.match(/^.*?[.!?](?:\s|$)/)?.[0]?.trim() || sentence;
                  return (
                    <>
                      {firstSentence && <blockquote className="text-sm italic text-ink" data-testid="run-origin-requirement">“{firstSentence}”</blockquote>}
                      <nav className="mt-3 flex flex-wrap items-center gap-1 text-xs" aria-label="document chain" data-testid="run-origin-breadcrumb">
                        {originTrace.map((crumb, index) => (
                          <span key={crumb.id} className="flex items-center gap-1">
                            {index > 0 && <span className="text-ink-muted" aria-hidden="true">←</span>}
                            <a className="text-ink-secondary underline decoration-hairline underline-offset-2" href={traceHref(crumb)}>{crumb.title || crumb.id}</a>
                          </span>
                        ))}
                      </nav>
                    </>
                  );
                })()}
              </div>
            </details>
          )}
          {(run.context_scopes?.length ?? 0) > 1 && (
            <section className="rounded-card border border-hairline p-3" data-testid="run-diagnostic-scopes">
              <h2 className="text-sm font-medium text-ink">diagnostic scope</h2>
              <p className="mt-1 text-xs text-ink-muted">The consultant may compare these recorded project revisions; support scopes are read-only.</p>
              <dl className="mt-2 space-y-2 text-xs">
                {run.context_scopes!.map((scope) => (
                  <div key={scope.name}>
                    <dt className="font-medium text-ink">{scope.name}: {scope.project}</dt>
                    <dd className="font-mono text-ink-muted">{scope.project_id} · {scope.revision || "unversioned"}</dd>
                  </div>
                ))}
              </dl>
              <p className="mt-2 text-xs text-ink-secondary">
                bug destination: {run.context_scopes!.find((scope) => scope.project_id === run.bug_target_project_id)?.project || run.bug_target_project_id || run.project_id}
              </p>
            </section>
          )}
          {run.harness_profile && (
            <details className="rounded-card border border-hairline p-3" data-testid="run-harness-profile">
              <summary className="cursor-pointer select-none text-ink">
                <span className="ml-1 text-sm font-medium">project harness</span>
                <span className="mt-1 block truncate pl-4 text-xs text-ink-muted" data-testid="run-harness-summary">{harnessSummary}</span>
                {harnessWarning && (
                  <span className="mt-1 block truncate pl-4 text-xs text-warning" data-testid="run-harness-warning" title={harnessWarning}>⚠ {harnessWarning}</span>
                )}
              </summary>
              <div className="mt-3 border-t border-hairline pt-3">
                {(run.harness_profile.capabilities?.length ?? 0) > 0 && (
                  <dl className="space-y-1 text-xs">
                    {run.harness_profile.capabilities!.map((capability) => (
                      <div key={capability.id}>
                        <dt className="font-medium text-ink">{capability.id}</dt>
                        <dd className="break-words text-ink-muted">{capability.evidence?.join(", ") || "explicitly enabled"}</dd>
                      </div>
                    ))}
                  </dl>
                )}
                <div className="mt-2 border-t border-hairline pt-2 text-xs">
                  <div className="text-ink-secondary">
                    gate · {run.harness_profile.effective_gate.kind}
                    {run.harness_profile.effective_gate.source ? ` (${run.harness_profile.effective_gate.source})` : ""}
                  </div>
                  {run.harness_profile.effective_gate.command ? (
                    <code className="mt-1 block whitespace-pre-wrap break-words font-mono text-ink" data-testid="run-harness-gate">{run.harness_profile.effective_gate.command}</code>
                  ) : (
                    <p className="mt-1 text-ink-muted">no executable project gate</p>
                  )}
                </div>
                {run.harness_profile.task_verification && (
                  <div className="mt-2 border-t border-hairline pt-2 text-xs">
                    <div className="text-ink-secondary">task verification · authoritative</div>
                    <code className="mt-1 block whitespace-pre-wrap break-words font-mono text-ink" data-testid="run-harness-task-gate">{run.harness_profile.task_verification}</code>
                  </div>
                )}
                {(run.harness_profile.diagnostics?.length ?? 0) > 0 && (
                  <div className="mt-2 border-t border-hairline pt-2 text-xs">
                    <div className="text-ink-secondary">additional diagnostics</div>
                    {run.harness_profile.diagnostics!.map((diagnostic) => (
                      <div key={`${diagnostic.capability}:${diagnostic.name}`} className="mt-1">
                        <span className="text-ink-muted">{diagnostic.capability} · {diagnostic.enforcement}</span>
                        <code className="block whitespace-pre-wrap break-words font-mono text-ink">{diagnostic.command}</code>
                      </div>
                    ))}
                  </div>
                )}
                {run.harness_profile.detection_error && <p className="mt-2 text-xs text-warning">{run.harness_profile.detection_error}</p>}
              </div>
            </details>
          )}
          {run.review_evidence && (
            <section className="rounded-card border border-hairline p-3" data-testid="run-review-evidence">
              <h2 className="text-sm font-medium text-ink">semantic review</h2>
              {run.review_evidence.status === "not_seated" ? (
                <p className="mt-1 text-xs text-warning">No reviewer was seated. A green gate proves only that the configured commands passed.</p>
              ) : (
                <>
                  <p className="mt-1 text-xs text-ink-secondary">
                    {run.review_evidence.independence === "independent" ? "independent" : "self-consistency"} · {run.review_evidence.verdict || run.review_evidence.status}
                    {run.review_evidence.findings ? ` · ${run.review_evidence.findings} finding(s)` : ""}
                  </p>
                  {run.review_evidence.implementer && run.review_evidence.reviewer && (
                    <p className="mt-1 text-xs text-ink-muted">{run.review_evidence.implementer} → {run.review_evidence.reviewer}</p>
                  )}
                </>
              )}
            </section>
          )}
          {(run.gate_coverage?.length ?? 0) > 0 && (
            <section className={`rounded-card border p-3 ${run.gate_coverage!.some((finding) => finding.enforcement === "required") ? "border-critical" : "border-warning"}`} data-testid="run-gate-coverage">
              <h2 className={`text-sm font-medium ${run.gate_coverage!.some((finding) => finding.enforcement === "required") ? "text-critical" : "text-warning"}`}>
                {run.gate_coverage!.some((finding) => finding.enforcement === "required") ? "gate coverage failure" : "gate coverage caveat"}
              </h2>
              {run.gate_coverage!.map((finding) => (
                <div className="mt-1 text-xs" key={`${finding.capability}:${finding.kind}`}>
                  <p className="text-ink">{finding.detail}</p>
                  {(finding.files?.length ?? 0) > 0 && <code className="mt-1 block whitespace-pre-wrap break-words font-mono text-ink-muted">{finding.files!.join("\n")}</code>}
                </div>
              ))}
            </section>
          )}
          {run.visual && <VisualCheck run={run} captureClient={client} />}
          {/* The gate on a finished run is already said once, in the turn
              list and the header; the box earned its place only while the
              command is still to run. */}
          {!finished && <GateCard gate={gate} stage={run.stage} />}
        </aside>
        ) : (
          <button
            type="button"
            data-testid="run-rail-pill"
            onClick={toggleRail}
            title="show budget and gate"
            // mr-3 keeps the pill out of the overlay scrollbar's lane: flush
            // against the window edge, every click landed on the scrollbar
            // and the collapsed rail could never be reopened. A full border
            // now that it floats free of the edge it used to hug.
            className={`${compactRun ? "hidden" : "sticky top-14"} mr-3 self-start rounded border border-hairline px-2 py-2 text-xs text-ink-muted`}
          >
            ‹
          </button>
        )}
      </div>
    </div>
  );
}

export function runElapsed(run: Run, now: Date = new Date()): string {
  const started = Date.parse(run.started_at);
  if (Number.isNaN(started)) return "0s";
  const end = run.ended_at ? Date.parse(run.ended_at) : now.getTime();
  return duration(Math.max(0, end - started));
}

/** One model call, folded. What was sent is usually thousands of lines, and the
 * reason to open a call is almost always a specific one. */
function LLMCallRow({ call, color }: { call: LLMCall; color?: string }) {
  const usage = call.usage ?? {};
  const inTok = usage.prompt_tokens ?? usage.input_tokens ?? 0;
  const outTok = usage.completion_tokens ?? usage.output_tokens ?? 0;
  const reasoning = usage.reasoning_tokens ?? 0;
  return (
    <li data-testid="call-row" className="rounded border border-hairline">
      <details>
        <summary className="flex cursor-pointer flex-wrap items-baseline gap-2 px-2 py-1 text-xs">
          <span className="font-mono text-ink-muted">#{call.seq}</span>
          <span style={{ color }}>{call.duckling}</span>
          <span className="text-ink-muted">{call.role}</span>
          {call.upstream && <span className="text-ink-muted">via {call.upstream}</span>}
          <span className="tabular-nums text-ink-secondary">
            {tokens(inTok)} in · {tokens(outTok)} out
            {/* Part of the output, not on top of it. Shown apart because a
                budget spent on thinking and one spent on an answer call for
                different actions. */}
            {reasoning > 0 && <> · {tokens(reasoning)} thinking</>}
          </span>
          <span className="tabular-nums text-ink-secondary">{money(call.cost_usd)}</span>
          {call.estimated && <StatusChip role="warning" label="estimated" />}
          {call.finish_reason && call.finish_reason !== "stop" && (
            <StatusChip role="serious" label={call.finish_reason} />
          )}
          <span className="ml-auto tabular-nums text-ink-muted">{duration(call.latency_ms / 1000)}</span>
        </summary>
        <div className="grid gap-2 border-t border-hairline p-2 md:grid-cols-2">
          <div>
            <div className="mb-1 text-xs text-ink-muted">sent</div>
            <pre className="max-h-72 overflow-auto whitespace-pre-wrap break-words font-mono text-xs text-ink-secondary">
              {JSON.stringify(call.request ?? {}, null, 2)}
            </pre>
          </div>
          <div>
            <div className="mb-1 text-xs text-ink-muted">came back</div>
            <pre className="max-h-72 overflow-auto whitespace-pre-wrap break-words font-mono text-xs text-ink-secondary">
              {JSON.stringify(call.response ?? {}, null, 2)}
            </pre>
          </div>
        </div>
      </details>
    </li>
  );
}

/** The composition-review segment of run.warning duplicates the dissent
 * block; strip it when that block is shown, keep everything else. */
export function stripCompositionReviewWarning(warning: string | undefined, dissentShown: boolean): string {
  if (!warning) return "";
  if (!dissentShown) return warning;
  const kept = warning
    .split(" · ")
    .filter((segment) => !segment.startsWith("post-composition reviewer requested changes"));
  return kept.join(" · ");
}
