/**
 * Typed client for the engine API.
 *
 * Hand-written for v0.3; `make api` will regenerate it from the engine's
 * OpenAPI document, at which point this file becomes generated and must not
 * be hand-edited (07 §7.3). The shapes below mirror the engine's DTOs exactly
 * so that swap is mechanical.
 */

/** Publication policy applied after an accepted commit. */
export type OnAcceptPolicy = "nothing" | "push" | "pr";

/** Durable outcome of an explicit or policy-driven remote publication. */
export interface RemoteReceipt {
  action: string;
  actor?: string;
  remote?: string;
  branch?: string;
  status: string;
  detail?: string;
  prompt?: string;
  compare_url?: string;
  pr_url?: string;
  body?: string;
  /** The exact retryable remote failure, when status is failed. */
  error?: string;
}

/** Publication settings persisted in a project's [remote] section. */
export interface ConfigRemote {
  name?: string;
  on_accept?: OnAcceptPolicy;
}

/** GitHub publication settings persisted with the project. */
export interface ConfigGitHub {
  /** Base branch used when on_accept is pr. */
  pr_base?: string;
}

/** Typed project configuration returned by the project API. */
export interface ConfigProject {
  // Settings also reads configuration sections not modeled by this client.
  [key: string]: unknown;
  /** Legacy flattened base branch returned by older project responses. */
  base_branch?: string;
  remote?: ConfigRemote;
  git?: { base_branch?: string };
  github?: ConfigGitHub;
}

/** Publication divergence reported by GET project status. */
export interface ProjectStatus {
  /** Commits on the local branch not yet present on its configured remote. */
  ahead?: number;
  /** Commits present on the configured remote but absent locally. */
  behind?: number;
  /** The whole road for the project (B-461). Mirrors service.Lifecycle. */
  lifecycle?: ProjectLifecycle;
}

/** Mirrors service.Lifecycle: stages, the current one, whether code exists. */
export interface ProjectLifecycle {
  stages: { id: string; label: string; state: "done" | "decision" | "current" | "pending" }[];
  current: string;
  code_exists: boolean;
  tasks_accepted: number;
  tasks_total: number;
  unreleased_work: number;
  next: string;
}

/** Mirrors service.ProjectPreset. */
export interface ProjectPreset {
  id: string;
  label: string;
  summary: string;
}

/** Mirrors service.ProjectDefaultsView. */
export interface ProjectDefaultsView {
  projects_dir: string;
  effective: string;
}

/** Mirrors service.StageRef: a plain path is a background reference; an
 * object with role "scope" marks a reference that describes what to build. */
export type StageRef = string | { path: string; role?: "scope" | "background" };

/** Mirrors service.ProjectStartRequest. */
export interface ProjectStartRequest {
  name: string;
  /** Absolute folder; empty means ~/Ducklab/<name-slug>. */
  path?: string;
  brief: string;
  coordinate?: boolean;
  coordinator?: string;
  /** Plain path = background; {path, role: "scope"} = describes what to build (B-520). */
  refs?: StageRef[];
  /** A kind of project to set up (B-459); empty sets nothing up. */
  preset?: string;
  git_name?: string;
  git_email?: string;
}

/** Mirrors service.ProjectStartResult. */
export interface ProjectStartResult {
  project: Project;
  run_id?: string;
  intake_error?: string;
}

/** The committed acceptance and its independently retryable publication outcome. */
export interface AcceptResult {
  commit_sha: string;
  /** Publication failure does not revoke this committed acceptance. */
  warning?: string;
  /** Non-warning publication consequence, such as a repository with no remote. */
  info?: string;
  /** The accept outlived the request (B-529): still verifying, nothing
   * decided, commit_sha empty. Its outcome arrives as accept_settled. */
  in_progress?: boolean;
  /** The accept attempt this answer is about; accept_settled and
   * last_accept carry the same id. */
  attempt?: string;
}

export interface Project {
  id: string;
  path: string;
  name: string;
  /** Current checked-out branch when supplied by the engine. */
  branch?: string;
  /** Project's configured base branch, when supplied by the engine. */
  base_branch?: string;
  gate?: string;
  autonomy?: string;
  /** The directory is gone. Selecting one of these silently produced an empty
   * board that read as "no tasks" rather than "this project is not there". */
  missing?: boolean;
  /** The tree holds committed files beyond .ducklab: a codebase to adopt,
   * not an idea to interview. Decides the Cycle empty state's doors. */
  has_code?: boolean;
  /** Current project configuration, returned by project open/update. */
  config?: ConfigProject;
}

/** A deterministic, read-only configuration diagnosis. */
export type ConfigFinding = { key: string; proposed: string; reason: string };

/** Read-only host checks for the project's configured remote tooling. */
export type ConfigDiagnostics = { remote_reachable: string; gh_auth: string; credential_helper: string };

/** A gate that was actually run. Mirrors service.GateResult. */
export type GateResult = {
  gate: string;
  command: string;
  exit_code: number;
  output: string;
  duration_s: number;
  green: boolean;
};

/** A project's gate, and what could be. Mirrors service.GateStatus. */
export type GateStatus = {
  mode: string;
  command: string;
  link_deps?: string[];
  setup?: string;
  detected: string;
  detected_command?: string;
  /** Detection found something the project is not using — the only case worth
   * acting on. */
  adoptable: boolean;
  /** What runs currently produce at best. Spelled out because "none" does not
   * obviously mean "nothing can ever pass". */
  best_verdict: string;
};

/** Mirrors service.AppStatus: the running system as a first-class object. */
export interface AppStatus {
  configured: boolean;
  command?: string;
  smoke?: string;
  /** Effective post-gate smoke command and the field that supplied it. */
  smoke_command?: string;
  smoke_source?: "run.smoke" | "run.command";
  /** Whether success means clean exit or surviving the observation window. */
  smoke_expectation: "exit" | "live";
  smoke_timeout_s: number;
  url?: string;
  /** "run.url" when configured; "output" when the app printed its own local address (B-553). */
  url_source?: "run.url" | "output";
  running: boolean;
  pid?: number;
  started_at?: string;
  health?: string;
  preflight?: string;
  requires?: string;
  exit_error?: string;
  stopped_by?: string;
  stop_signal?: string;
  log_tail?: string;
  built_sha?: string;
  built_at?: string;
  /** The run whose worktree the managed process serves; absent for main (B-552). */
  run_id?: string;
  root?: string;
  suggestions?: { command: string; capability: string; evidence: string }[];
}

export interface LandingOffer { commit_sha: string; evidence: string }

export interface HarnessProfile {
  capabilities?: { id: string; evidence?: string[] }[];
  detected_gate?: { kind: string; command?: string; source?: string };
  effective_gate: { kind: string; command?: string; source?: string };
  task_verification?: string;
  diagnostics?: { capability: string; name: string; command: string; enforcement: string }[];
  detection_error?: string;
}

export interface ReviewEvidence {
  status: "not_seated" | "approved" | "dissent";
  independence: "none" | "self" | "independent";
  implementer?: string;
  reviewer?: string;
  verdict?: string;
  findings?: number;
}

// Desktop capability: "GET", `/v1/runs/${runId}/captures/${name}` (implemented as a blob URL).
export async function runCaptureUrl(baseUrl: string, runId: string, name: string, token = ""): Promise<string> {
  const response = await fetch(`${baseUrl}/v1/runs/${encodeURIComponent(runId)}/captures/${encodeURIComponent(name)}`, {
    headers: token ? { Authorization: `Bearer ${token}` } : undefined,
  });
  if (!response.ok) throw new Error(`capture request failed: ${response.status}`);
  return URL.createObjectURL(await response.blob());
}

/** A stored reference image the requirements can cite (REF-IMG-…). */
export interface ReferenceImageInfo {
  id: string;
  stored: string;
  bytes: number;
  width?: number;
  height?: number;
}

/** One comparison the visual gate runs. */
export interface RenderCompare {
  capture: string;
  reference: string;
  /** Fraction of pixels allowed to differ; absent means 0.02. */
  tolerance?: number;
  threshold?: number;
}

/** The visual gate's configuration and its building blocks (B-460). */
export interface VisualCheckView {
  configured: boolean;
  command: string;
  effective_command: string;
  artifacts: string;
  scenes?: string[];
  viewport?: string;
  enforcement: "diagnostic" | "required";
  compare: RenderCompare[];
  recent_captures?: string[];
  recent_run_id?: string;
  references: ReferenceImageInfo[];
}

export interface VisualCheckSetRequest {
  command: string;
  artifacts?: string;
  enforcement: "diagnostic" | "required";
  compare: RenderCompare[];
}

/** One capture held against one reference image. */
export interface VisualCompare {
  capture: string;
  reference: string;
  reference_capture?: string;
  diff_capture?: string;
  mismatch: number;
  tolerance: number;
  threshold: number;
  width?: number;
  height?: number;
  scaled_from?: string;
  passed: boolean;
  error?: string;
}

export interface VisualGate {
  enforcement: "diagnostic" | "required";
  passed: boolean;
  results: VisualCompare[];
}

/** The retry note the engine offers on a failed run. B-485: `origin` is who
 * wrote `draft` — "ducklab" when the engine assembled it from the run record,
 * "advisor" when an advisor seat did (then `advisor` names it). `reason` is
 * why the run failed, shown beside the editable draft. */
export interface RedoNote {
  draft: string;
  origin?: string;
  advisor?: string;
  reason?: string;
  editable: boolean;
}

/** An agent's ask that the person make a decision only a person may make
 * (B-530). The person approves or declines it; approved, the decision runs as
 * the person's and the record keeps both actors. */
export interface ApprovalRequest {
  id: string;
  /** "accept", "answer" or "budget_lift". */
  action: string;
  /** The agent's why — typically what the person agreed to in chat. */
  reason: string;
  pending_kind: string;
  pending_since?: string;
  message?: string;
  lane_widening?: string[];
  human_verified?: number[];
  question_id?: string;
  answer?: string;
  widen_lane?: string[];
  /** budget_lift: the cap to lift (B-541). */
  budget_kind?: string;
  requested_by: string;
  requested_at: string;
  /** pending | approved (decision in flight) | declined | landed | failed | superseded | interrupted */
  status: string;
  decided_by?: string;
  decided_at?: string;
  decline_reason?: string;
  outcome?: string;
}

export interface ApprovalDecision {
  request: ApprovalRequest;
  accept?: AcceptResult;
}

export interface Run {
  id: string;
  project_id: string;
  /** Projects the consultant could inspect, pinned when the chat opened. */
  context_scopes?: { name: string; project_id: string; project: string; revision?: string }[];
  /** Human-fixed destination for bug_file during this chat. */
  bug_target_project_id?: string;
  stage: string;
  mode: string;
  /** How the mode was resolved: request, settings, project, or fallback. */
  mode_source?: string;
  task_id: string;
  /** Report whose promotion created this task run. */
  bug_id?: string;
  status: "running" | "queued" | "paused" | "done" | "failed";
  /** Engine explanation for why a queued run has not been seated. */
  queued_reason?: string;
  verdict: string;
  /** Stack facts and verification contributions fixed at run launch. */
  harness_profile?: HarnessProfile;
  /** Whether a semantic reviewer actually judged the proposal. */
  review_evidence?: ReviewEvidence;
  /** Stack-adapter findings about whether the project gate exercised changes. */
  gate_coverage?: { capability: string; kind: string; detail: string; files?: string[]; enforcement?: "required" | "diagnostic" }[];
  /** Clean-checkout gate result recorded when the accepted commit was proven. */
  acceptance_gate?: GateResult;
  accepted?: boolean;
  commit_sha?: string;
  /** An accept is running for this run (B-529). Set on a run read
   * (GET /v1/runs/{id}), absent from lists. */
  accept_in_progress?: boolean;
  /** The open accept attempt and who it decides as, until its
   * accept_settled (B-529; B-543 reads them for an accept started elsewhere). */
  accept_attempt?: string;
  accept_actor?: string;
  /** The newest accept_settled payload: outcome accepted | refused |
   * interrupted, with commit_sha or error. Set on a run read. */
  last_accept?: { attempt?: string; outcome?: string; commit_sha?: string; error?: string; warning?: string; info?: string };
  /** Accepted commit is absent from all configured remote refs. */
  local_only?: boolean;
  /** Publication receipts, including retryable policy-push failures. */
  remote_receipts?: RemoteReceipt[];
  /** Isolated checkout retained until this run's terminal decision. */
  branch?: string;
  worktree_path?: string;
  /** Set when an accepted test-first's commit was later retired (reverted). */
  revert_sha?: string;
  /** What a taskless run was about — the bug(s) a triage read. */
  subject?: string;
  /** Durable launch context; chat runs use it to identify their subject. */
  note?: string;
  /** Exact persisted request that drove an intake/spec/plan run. */
  stage_request?: Record<string, unknown>;
  /** B-521: the intention (INT-NNN) an intake run serves — its own brief or,
   * for a revision, the intent the chain continues. */
  intent?: string;
  /** The run whose draft this document revision changes, and its place in
   * the chain (1 for the first revision). */
  revises_run?: string;
  revision?: number;
  /** The run finished without touching a file: the work was already in the
   * tree. Wears FAILED in the metrics on purpose; the UI says this instead. */
  no_changes?: boolean;
  started_at: string;
  ended_at?: string;
  /** Recorded wall-clock duration of the run, in milliseconds. */
  wallclock_ms?: number;
  roster?: Record<string, string>;
  /** Where each seated role came from: project, settings, request, or spread. */
  roster_sources?: Record<string, string>;
  pending_kind?: string;
  pending_since?: string;
  pending_data?: Record<string, unknown>;
  captures?: string[];
  /** The visual gate: captures held against reference images (B-460). */
  visual?: VisualGate;
  resolution?: string;
  warning?: string;
  /** Why the run failed, in the engine's words. Some of these are written to be
   * acted on — split names the file two subtasks both claimed. */
  failure?: string;
  /** Editable retry recommendation for failed runs; `origin` says who wrote it. */
  redo_note?: RedoNote;
  /** What the person added when resuming a paused run, oldest first; it rides
   * the run's prompt beside the launch note (B-493). */
  resume_notes?: { note: string; actor?: string; pending_kind?: string; at: string }[];
  /** Agents' asks for the person's decision on this run, oldest first (B-530). */
  approval_requests?: ApprovalRequest[];
  /** The actions a person may legally take on this run, in the order to offer
   * them. Stated by the engine; clients render buttons from this list and never
   * encode the loop's rules themselves (docs/ux-evaluation.md §5.4). */
  next?: string[];
  /** True when any call's token count was estimated rather than reported by
   * the provider: the run's cost is then an estimate too, and every view
   * marks it ~ (04 §7). */
  tokens_estimated?: boolean;
  /** The run's own cap on model calls per reply: absent/0 the configured
   * defaults, positive a per-run override, -1 lifted (at launch or live). */
  agent_turns?: number;
  /** A test-first's pre-authorized build, straight off the record — what a
   * relaunch must carry so the chain survives the retry. */
  chain_build?: { mode?: string; ducklings?: string[]; seats?: Record<string, string>; agent_turns?: number; budget?: { max_tokens?: number } };
  /** Per-duckling spend, attributed as each call lands. Served live for an
   * active run, so a view opened mid-run starts from the truth instead of
   * zeros. */
  spend?: Record<string, { calls: number; tokens: number; cost_usd: number; estimated?: boolean; reasoning_tokens?: number; content_tokens?: number }>;
  budget?: {
    usd: number;
    tokens: number;
    turns: number;
    wallclock_s: number;
    /** What this run was actually given. The meter used to hardcode 400000, so a
     * run started with a raised ceiling was drawn against a limit it did not
     * have. */
    limit?: { usd: number; tokens: number; turns: number; wallclock_s: number };
  };
}

/** How the model is asked to generate. The engine has always accepted these;
 * the desktop form sent none of them, so max_tokens and disable_thinking were
 * reachable only by hand-editing config.toml — and because the form posted an
 * empty `params`, editing a duckling in the UI wiped whatever was there. */
export interface SamplingParams {
  temperature?: number | null;
  top_p?: number | null;
  max_tokens?: number | null;
  disable_thinking?: boolean;
  stop?: string[] | null;
}

/** The default run budget. Mirrors service.BudgetView.
 *
 * max_tokens counts prompt AND completion, every round. Each model call
 * re-sends the whole conversation, so the same context is counted again on each
 * one — a run can spend most of its budget on input without writing much. */
export interface EngineDefaultsView {
  max_concurrent_runs: number;
  cpu_ceiling: number;
}

/** The registered project that can be mounted read-only beside another
 * project's consultant chat. Paths never cross this API boundary. */
export interface DiagnosticDefaultsView {
  harness_project_id: string;
  harness_project_name?: string;
  available: boolean;
}

export interface BudgetView {
  max_usd: number;
  max_tokens: number;
  max_turns: number;
  max_wallclock_s: number;
  wallclock_escalation_multiplier: number;
}

/** Mirrors service.ModeDefaultsView.
 *
 * Two different limits. `rounds` bounds the conversation — how many times a
 * reviewer gets to push back. `agent_max_turns` bounds ONE participant's turn:
 * the model calling tools, reading results, calling again. A run whose
 * implementer works in circles is stopped by the second, not the first. */
export interface ModeDefaultsView {
  rounds: Record<string, number>;
  agent_max_turns: number;
  /** Configured floor for one non-streaming contract-repair call. */
  http_timeout_s?: number;
  /** In-band tool calls tolerated from a no-tools seat before direct conclusion. */
  narrated_tool_limit?: number;
  /** Warn when hidden reasoning tokens reach this multiple of visible output. */
  reasoning_content_ratio_warning?: number;
  /** Contextual implementer default for a small seat in pair mode. More-specific role/run choices may cross it. */
  small_seat_pair_reserve?: number;
  /** What each mode does when nothing overrides it, so a client can show the
   * real number instead of an empty box. */
  script_rounds?: Record<string, number>;
  /** The duckling line-up to use for each mode when a run names none, in order.
   * A combination that works is a finding, and re-ticking the same boxes on
   * every run is how a finding gets lost. */
  ducklings?: Record<string, string[]>;
  /** How many model calls one turn of a role may chain. A reviewer gets fewer
   * than an implementer on purpose: reviewing is reading and giving a verdict,
   * not iterating. */
  role_turns?: Record<string, number>;
  /** Build/test implementer defaults sit between the global fallback and role overrides. */
  phase_turns?: Record<string, number>;
  script_role_turns?: Record<string, number>;
  /** Hard script ceilings, derived by the engine (for example pair.reviewer). */
  turn_ceilings?: Record<string, number>;
  /** How many ducklings each mode can seat — zero or absent means as many as
   * are ticked. Rendered as disabled checkboxes, so a full mode says "no more
   * chairs" at the box instead of failing at Save. */
  seats?: Record<string, number>;
  /** The modes launchers open on: the person who always builds in pair and
   * tests in solo should not re-pick both on every task. */
  build_mode?: string;
  test_mode?: string;
}

export interface Duckling {
	id: string;
	provider: string;
	model: string;
  /** Concrete OpenRouter endpoint tag; absent keeps OpenRouter routing. */
  openrouter_provider?: string;
  /** Declared model capacity; never inferred from provider locality. */
  tier?: "small" | "large";
  roles?: string[];
  notes?: string;
  params?: SamplingParams;
  /** Which of the eight series slots to draw this duckling in, or absent to let
   * the fleet order decide. A slot number and never a hex, so the palette keeps
   * its light and dark variants. */
  color?: number;
  caps?: {
    native_tools: boolean;
    json_mode?: boolean;
    context_tokens: number;
    vision?: boolean;
    /** Observed endpoint answer to reasoning.enabled=false. */
    thinking_control?: "disabled" | "mandatory" | "unknown";
    thinking_control_note?: string;
  };
  cost?: { input_per_mtok: number; output_per_mtok: number };
  /** The declared stand-in for provider weather, or `auto` to select from
   * the Flock criteria at reseat time. */
  fallback?: string;
  /** The chat's own image rule, computed by the engine's listing (B-512):
   * verified = declared and an image test passed; declared = declared, the
   * first screenshot checks it; refuted = declared but the server rejected
   * an image; none = text only. Older engines omit it. */
  vision_status?: "verified" | "declared" | "refuted" | "none";
}

export interface ModelEndpoint {
  provider_name: string;
  tag: string;
  quantization?: string;
  input_per_mtok: number;
  output_per_mtok: number;
  context_tokens?: number;
  max_output_tokens?: number;
  zero_data_retention?: boolean;
  data_retention?: string;
  prompt_training?: boolean;
  moderated?: boolean;
}

/** One numbered item in an artifact: a REQ, a SPEC, a milestone. */
export interface Section {
  id: string;
  title: string;
  body: string;
  implements?: string[];
  fields?: Record<string, string>;
  children?: Section[];
}

export interface ArtifactLintDiagnostic {
  section?: string;
  field?: string;
  offending_token?: string;
  canonical?: string;
  code?: string;
  detail?: string;
  message: string;
  related_ids?: string[];
}

export interface ArtifactLintResult {
  kind: string;
  valid: boolean;
  errors: ArtifactLintDiagnostic[];
  notices: ArtifactLintDiagnostic[];
}

export interface Artifact {
  kind: string;
  version: number;
  approved: boolean;
  markdown: string;
  sections: Section[] | null;
  /** The run that produced this document, so a client can fetch what it was
   * asked for. */
  run_id?: string;
  /** Present only while a stage's output is awaiting the human gate. */
  proposal?: {
    diff: string;
    /** The proposed document itself. A first draft has nothing to diff
     * against, so this is what a person actually reads to decide. */
    markdown?: string;
    sections?: Section[] | null;
    run_id?: string;
    ducklings?: string[];
    /** Digest-mode references no seat ever opened with ref_read — the gate
     * names them so "considered" is a checked claim, not an assumed one. */
    unread_refs?: string[];
  };
}

/** A break in the traceability spine. Produced deterministically, never by a
 * model, so the UI can state these as fact rather than opinion. */
export interface TraceError {
  kind: string;
  id: string;
  detail: string;
}

/** Mirrors service.TaskView. Status is derived from run records, never stored
 * on the task — a model rewriting the plan must not be able to mark its own
 * work accepted. That is why the board has no drag-to-move. */
/** One step of the project guide: what to do, why it is next, where to act.
 * The action names the outcome first and the harness term second — new users
 * do not share the vocabulary yet. */
export interface NextStep {
  id: string;
  action: string;
  reason: string;
  kind: "run" | "task" | "bug" | "stage" | "project" | "release";
  ref?: string;
  /** Every object a grouped step covers ("Verify 3 fixed bugs" → the ids). */
  refs?: string[];
}

export interface Task {
  id: string;
  title: string;
  milestone: string;
  status: string;
  implements?: string[];
  complexity?: string;
  depends_on?: string[];
  body?: string;
  /** Why the work stopped, when status is "blocked". */
  blocked?: string;
  /** What an in-progress task's run is paused on when it is not a gate. */
  waiting?: string;
  /** A committed failing test already defines done: the natural next act is
   * the build that makes it pass. */
  test_ready?: boolean;
  /** No spec section covers this task — the plan amendment's toll, worn
   * until the scribe teaches the spec what was built. */
  spec_debt?: boolean;
  /** The triager judged this fix unverifiable by automated test: the front
   * door is the build, the honest reviewer is eyes. One click overrules. */
  build_only?: boolean;
  /** The actions a person may legally start from this task, stated by the
   * engine — run, test_first, review, land, remove. */
  next?: string[];
}

/** One role and the duckling that will play it. Mirrors service.RosterEntry. */
export type RosterEntry = {
  role: string;
  duckling: string;
  ducklings?: string[];
  /** "project" when project.toml declares it, "default" when the engine chose.
   * A person needs to know which assignments are theirs. */
  source: string;
  /** Global fallback when this project overrides the role. */
  default?: string;
  candidates?: { id: string; why: string }[];
};

/** A configured endpoint. Mirrors service.ProviderView.
 *
 * There is no key field and there never will be: a provider records the name
 * of an environment variable, and the engine reads the value at call time. */
export type Scorecard = {
  id: string;
  provider: string;
  model: string;
  locality?: string;
  cost?: { input_per_mtok?: number; output_per_mtok?: number };
  caps?: { context_tokens?: number; vision?: boolean; native_tools?: boolean };
  measured?: { runs?: number; pass_rate?: number; avg_cost_usd?: number; avg_wallclock_s?: number };
  /** The same evidence split by the seat the duckling held. */
  measured_by_role?: Record<string, { runs?: number; pass_rate?: number; avg_cost_usd?: number; avg_wallclock_s?: number }>;
  bench?: Record<string, { score?: number }>;
  /** Mirrors config.ExternalIndex: coding_score (declared by hand or fetched
   *  from OpenRouter's benchmarks endpoint), with source and as_of. */
  index?: { coding_score?: number; intelligence_score?: number; agentic_score?: number; source?: string; as_of?: string };
};

export type ProviderView = {
  id: string;
  kind: string;
  base_url: string;
  api_key_env?: string;
  /** Whether that variable is set in the engine's environment. */
  key_present: boolean;
  /** Maximum concurrent runs; absent or zero uses the engine's local/remote default. */
  max_concurrent?: number;
  /** Ducklings that would break if this provider went away. */
  in_use?: string[];
  /** A subscription provider's sign-in (kind codex), where a keyed provider
   *  has key_present. Never a token. */
  sign_in?: { signed_in: boolean; plan?: string; email?: string; problem?: string };
};

/** A subscription sign-in. Mirrors service.ProviderLoginView. */
export type ProviderLogin = {
  status: "pending" | "signed_in" | "failed" | "none";
  verification_url?: string;
  user_code?: string;
  error?: string;
  sign_in?: ProviderView["sign_in"];
};

/** One project a per-agent token may reach (B-550). */
export type AgentGrant = { project: string; level: "read-only" | "full" };

/** A per-agent token as the engine shows it. Mirrors agenttoken.View; the
 *  secret is never part of it. */
export type AgentToken = {
  id: string;
  name: string;
  actor: string;
  hint: string;
  created_at: string;
  last_used_at?: string;
  revoked_at?: string;
  grants: AgentGrant[] | null;
};

export type AgentTokenList = { items: AgentToken[] | null; total: number; legacy_enabled: boolean };

/** One past bench run. Mirrors service.BenchSummary. */
export type BenchSummary = {
  suite: string;
  suite_version: number;
  started_at: string;
  stamp: string;
  cells: number;
  passed: number;
  errors: number;
};

/** One (task, duckling, mode) measurement. Mirrors bench.Cell. */
export type BenchCell = {
  task: string;
  duckling: string;
  mode: string;
  run_id: string;
  verdict: string;
  tokens: number;
  estimated: boolean;
  cost_usd: number;
  wallclock_ms: number;
  /** Set when the harness could not run the cell, which is not the same as a
   * task the model failed. */
  error?: string;
};

/** A whole bench invocation. Mirrors bench.Result. */
export type BenchResult = {
  suite: string;
  suite_version: number;
  started_at: string;
  ducklings: string[];
  modes: string[];
  cells: BenchCell[];
};

/** One aggregated group in a report. Mirrors report.Row. */
export type ReportRow = {
  key: string;
  runs: number;
  passed: number;
  unverified: number;
  failed: number;
  tokens: number;
  cost_usd: number;
  wallclock_ms: number;
  /** True when any run in the group had token counts by estimate. Never
   * summed with measured counts without saying so (04 §7). */
  estimated: boolean;
};

/** One mode measured against the solo baseline. Mirrors report.Delta. */
export type ReportDelta = {
  key: string;
  pass_rate: number;
  points_vs_baseline: number;
  n: number;
};

/** One report in the operate loop. Mirrors bug.Bug. */
export interface Bug {
  id: string;
  title: string;
  body?: string;
  severity: string;
  status: string;
  duplicate_of?: string;
  task_id?: string;
  source: string;
  reporter?: string;
  created_at: string;
  updated_at: string;
  /** The statuses this bug may legally move to, as the engine computes them.
   * Not worked out here: the loop's rules live in the engine, and a UI that
   * hardcoded them would drift the first time one changed — or leave a bug in a
   * state it happens not to handle with nothing to click on it. */
  next?: string[];  /** Attached files, screenshots mostly, by name. */
  attachments?: string[];
  /** The audit trail: every status transition, signed by who made it. */
  history?: BugAuditEntry[];
  /** A reopened report must receive a fresh contract before it can become a
   * new task; the previous contract described the fix that failed. */
  needs_triage?: boolean;
  /** The split on the table: the portions "make it a task" will turn into one
   * task each. A triager recommends one; the person writes, corrects or
   * discards it through bugEdit until promote consumes it. */
  proposal?: BugPortion[];
  /** Every task the report was promoted into, with the status the runs give
   * each. task_id names only the first task of the current promotion; a split
   * report (TI-36X B-003: T-014 + T-015) is waiting on all of them. */
  tasks?: BugTask[];
  /** Sent back after its last fix, with nothing promoted since. A reopen
   * returns the bug to triaged; in_progress alone never means this. */
  reopened?: boolean;
}

/** One task a report was promoted into. `current` marks the latest
 * promotion; earlier tasks were consumed by a reopen and are provenance. */
export interface BugTask {
  id: string;
  /** todo | blocked | in_progress | review | accepted, as the board shows it. */
  status: string;
  current?: boolean;
}

/** One lane of a split proposal: a task title, the 1-2 acceptance criteria it
 * reports against, and the files only that task may touch. */
export interface BugPortion {
  title: string;
  acceptance: string[];
  owns: string[];
}

/** One signed status transition from the bug's audit trail. */
export interface BugAuditEntry {
  ts: string;
  bug: string;
  from: string;
  to: string;
  /** "human", "mcp:elena", "autopilot", "engine" */
  actor: string;
  /** move | promote | triage | task-accepted | task-removed */
  via: string;
  note?: string;
}

/** One filed review, enough to list without reading the body. */
export interface ReviewSummary {
  task_id: string;
  verdict: string;
  findings: number;
  commit?: string;
  mode?: string;
  reviewed_at?: string;
}

export interface ReleaseSummary {
  version: string;
  since?: string;
  tasks: number;
  unverified?: number;
  /** Which accepted changes had no gate result. */
  unverified_tasks?: string[];
  /** Still awaiting a person. A draft and a cut release are not the same
   * claim, and showing them alike would let an unapproved one read as
   * shipped. */
  drafted: boolean;
  tagged: boolean;
}

/** One model call, as recorded in llm.jsonl. */
/** Mirrors service.CandidateCriteriaView. */
export interface SkillSummary {
  name?: string;
  description?: string;
  version?: number;
  scope?: string;
  runnable?: boolean;
  pending?: boolean;
  problems?: string[];
  args?: { name?: string; type?: string; required?: boolean }[];
}

export interface SkillDetail extends SkillSummary {
  entry?: string;
  body?: string;
  /** The whole SKILL.md, frontmatter included — what the editor edits. */
  raw?: string;
  /** Where the skill lives on disk. */
  dir?: string;
}

export interface CandidateCriteriaView {
  criteria: Record<string, string[]>;
  configured: string[];
  defaults: Record<string, string[]>;
  catalog: { key: string; label: string; direction: "asc" | "desc"; source: string }[];
}

export interface AutopilotDefaultsView {
  max_tasks: number;
  max_fails: number;
  autonomy: string;
  path: "test-first" | "build";
}

export interface AutopilotState {
  on: boolean;
  max_tasks: number;
  started: number;
  consecutive_fails: number;
  last_action?: string;
  stopped_reason?: string;
}

export interface LLMCall {
  seq: number;
  ts: string;
  duckling: string;
  provider: string;
  /** The pool member OpenRouter routed this call to, when it says. */
  upstream?: string;
  model: string;
  role: string;
  request?: Record<string, unknown>;
  response?: Record<string, unknown>;
  usage?: Record<string, number>;
  cost_usd: number;
  latency_ms: number;
  estimated?: boolean;
  finish_reason?: string;
}

/** A tournament candidate. There is no author field, by design (I7). */
export interface Candidate {
  label: string;
  diff: string;
  gate?: string;
}

export class ApiError extends Error {
  constructor(
    message: string,
    readonly status: number,
    readonly code?: string,
    /** Request context is diagnostic detail, not part of the user-facing sentence. */
    readonly method?: string,
    readonly path?: string,
  ) {
    super(message);
    this.name = "ApiError";
  }

  /** String coercion is used by a few legacy call sites; never expose the JS error label. */
  override toString() {
    return this.message;
  }
}

/** How a connection went stale: "older" — the engine predates this app and
 * must be restarted; "restarted" — the engine was replaced outside the app
 * and this window only needs to reconnect. */
export type StaleKind = "older" | "restarted";

export interface ClientOptions {
  baseUrl: string;
  token: string;
  version?: string;
  fetchFn?: typeof fetch;
  /** Called when a response reveals a stale connection — the signal the
   * banner listens for, with which remedy applies. The error still throws;
   * this is how the shell learns without every call site reporting upward. */
  onStale?: (kind: StaleKind, detail?: { method?: string; path?: string }) => void;
  reconnect?: () => Promise<{ baseUrl: string; token: string }>;
  /** Called after a previously stale binding has been repaired. */
  onRecovered?: () => void;
}

export class EngineClient {
  private stale: StaleKind | false = false;

  constructor(private opts: ClientOptions) {}

  /** Mutating requests must never be accepted while the binding is known dead.
   * A failed click is retried only as part of the recovery that detected it;
   * later clicks are rejected locally until the shell has re-injected a live
   * binding. */
  private async request<T>(method: string, path: string, body?: unknown, retried = false): Promise<T> {
    if (this.stale === "restarted" && method !== "GET") {
      throw new ApiError("action unavailable: the engine connection is stale; reconnect first", 0);
    }
    const f = this.opts.fetchFn ?? fetch;
    const headers: Record<string, string> = {
      Authorization: `Bearer ${this.opts.token}`,
    };
    if (this.opts.version) headers["X-Ducklab-Client"] = this.opts.version;
    if (body !== undefined) headers["Content-Type"] = "application/json";

    let res: Response;
    try {
      res = await f(`${this.opts.baseUrl}${path}`, {
        method,
        headers,
        body: body === undefined ? undefined : JSON.stringify(body),
      });
    } catch (firstError) {
      if (!this.opts.reconnect) {
        this.stale = "restarted";
        this.opts.onStale?.("restarted", { method, path });
        throw firstError;
      }
      // A thrown fetch means the browser never got an answer: the engine is
      // gone, OR the request was refused before it left the window (CORS,
      // a proxy, the network). Only the binding says which. Re-read it: a
      // different engine is a restart; the same engine means the request
      // was blocked, and saying "restarted" then sent people restarting a
      // healthy engine and losing the edit they had just typed (B-399).
      const before = { baseUrl: this.opts.baseUrl, token: this.opts.token };
      let sameEngine = false;
      try {
        const fresh = await this.opts.reconnect();
        sameEngine = fresh.baseUrl === before.baseUrl && fresh.token === before.token;
        this.opts.baseUrl = fresh.baseUrl;
        this.opts.token = fresh.token;
        this.stale = false;
        this.opts.onRecovered?.();
        headers.Authorization = `Bearer ${fresh.token}`;
      } catch (reconnectError) {
        this.stale = "restarted";
        this.opts.onStale?.("restarted", { method, path });
        throw reconnectError;
      }
      try {
        res = await f(`${this.opts.baseUrl}${path}`, {
          method,
          headers,
          body: body === undefined ? undefined : JSON.stringify(body),
        });
      } catch (retryError) {
        if (sameEngine) {
          throw new ApiError(
            `request blocked before it reached the engine: ${method} ${path} — the engine is still running; ` +
              "the browser or a proxy refused the request (CORS or network). Nothing was saved.",
            0,
            "request_blocked",
            method,
            path,
          );
        }
        this.stale = "restarted";
        this.opts.onStale?.("restarted", { method, path });
        throw retryError;
      }
    }

    if (res.status === 204) return undefined as T;
    const text = await res.text();
    let parsed: unknown = undefined;
    if (text) {
      try {
        parsed = JSON.parse(text);
      } catch {
        parsed = undefined;
      }
    }

    if (!res.ok) {
      const err = (parsed as { error?: { code?: string; message?: string } })?.error;
      // Only the mux may declare that a route is unknown. Resource/data 404s
      // are ordinary application errors and must never brick the desktop. The
      // marker is deliberately an explicit engine signal rather than an
      // inference from status (or from a plain-text response).
      const unknownRoute =
        res.headers.get("X-Ducklab-Unknown-Route") === "true" ||
        (parsed as { error?: { unknown_route?: boolean } })?.error?.unknown_route === true ||
        // Compatibility with older muxes: Go's default unmatched-route body is
        // a precise, unmistakable marker. Do not broaden this to arbitrary
        // text/plain 404s, which may be data/resource failures.
        (res.status === 404 && text.trim() === "404 page not found");
      if (unknownRoute) {
        this.stale = "older";
        this.opts.onStale?.("older", { method, path });
        throw new ApiError(
          "it is older than this app. Restart the engine.",
          res.status,
          undefined,
          method,
          path,
        );
      }
      // The inverse: the engine was restarted OUTSIDE the app, this window's
      // token died with the old process, and every request 401s. Twice this
      // month that state wore fifteen Load Errors and no explanation — the
      // classifier only knew the older-engine case. Same banner, other
      // remedy: reconnect (re-read the daemon's connection file), no restart
      // needed.
      if (res.status === 401) {
        // A rotated token means the engine was replaced, not that the action was
        // rejected. Re-read the binding and retry once so an already-open
        // desktop heals without making the person repeat the click. If the
        // repair fails, retain the stale guard and surface the original action.
        if (!retried && method !== "GET" && this.opts.reconnect) {
          try {
            const fresh = await this.opts.reconnect();
            this.opts.baseUrl = fresh.baseUrl;
            this.opts.token = fresh.token;
            this.stale = false;
            this.opts.onRecovered?.();
            return this.request<T>(method, path, body, true);
          } catch (reconnectError) {
            this.stale = "restarted";
            this.opts.onStale?.("restarted", { method, path });
            throw reconnectError;
          }
        }
        this.stale = "restarted";
        this.opts.onStale?.("restarted", { method, path });
        throw new ApiError(
          "the engine no longer recognizes this window's session — it was restarted outside the app. Reconnect.",
          res.status,
        );
      }
      throw new ApiError(
        err?.message ?? (text ? `${text.slice(0, 120)} (${res.status})` : `The engine could not complete that request. (${res.status})`),
        res.status,
        err?.code,
        method,
        path,
      );
    }
    return parsed as T;
  }

  health() {
    return this.request<{
      ok: boolean;
      version: string;
      /** The engine was built from a source tree with uncommitted changes. */
      dirty?: boolean;
      /** The run queue's live counters — what explains a run sitting queued. */
      queue?: { running: number; waiting: number; limit: number };
    }>("GET", "/v1/health");
  }
  projects() {
    return this.request<{ items: Project[] }>("GET", "/v1/projects").then((r) => r.items ?? []);
  }
  /** Create or adopt a project at a path. A folder that is already a project
   * is opened rather than refused, so pointing at an existing one is not a
   * mistake the person has to undo. */
  /** Start a project from an idea (B-456): create it, git included, and start
   * the intake run. A machine with no git identity answers ApiError code
   * `git_identity_required`; send git_name and git_email to continue. */
  projectStart(req: ProjectStartRequest) {
    return this.request<ProjectStartResult>("POST", "/v1/projects/start", req);
  }
  /** The kinds of project the start flow can set up (B-459). */
  projectPresets() {
    return this.request<{ items: ProjectPreset[] }>("GET", "/v1/project-presets").then((r) => r.items ?? []);
  }
  projectInit(path: string, name: string, gitInit: boolean) {
    return this.request<Project>("POST", "/v1/projects", {
      path,
      name,
      git_init: gitInit,
    });
  }
  /** Read a project's current configuration for pre-filled settings drafts. */
  projectGet(id: string) {
    return this.request<Project>("GET", `/v1/projects/${id}`);
  }
  /** Change what the engine records about a project. Keys are the same ones
   * `ducklab project set` takes. */
  /** source records the human affordance that requested this explicit update. */
  projectUpdate(id: string, keys: Record<string, string>, source?: string) {
    return this.request<Project>("PATCH", `/v1/projects/${id}`, source ? { ...keys, _source: source } : keys);
  }
  /** Read-only doctor findings; amendments still require projectUpdate. */
  configDoctor(id: string) {
    return this.request<ConfigFinding[]>("GET", `/v1/projects/${id}/doctor`);
  }
  /** Read-only host diagnostics. This route deliberately has no setter. */
  configDiagnostics(id: string) {
    return this.request<ConfigDiagnostics>("GET", `/v1/projects/${id}/diagnostics`);
  }
  /** Explicit remote actions: callers must name an actor; the engine refuses autopilot/yolo. */
  projectPull(id: string, actor = "desktop") {
    return this.request<{ status: string; prompt?: string }>("POST", `/v1/projects/${id}/pull`, { actor });
  }
  projectPush(id: string, branch = "", actor = "desktop") {
    return this.request<{ status: string; branch: string }>("POST", `/v1/projects/${id}/push`, { actor, branch });
  }
  projectPR(id: string, title = "", branch = "", actor = "desktop") {
    return this.request<{ status: string; pr_url?: string; compare_url?: string }>("POST", `/v1/projects/${id}/pr`, { actor, title, branch });
  }
  /** Start a build run. Returns immediately; the work is watched on the run. */
  runStart(
    projectId: string,
    taskId: string,
    opts: {
      mode?: string;
      ducklings?: string[];
      seats?: Record<string, string>;
      rounds?: number;
      yes?: boolean;
      /** Raise this one run's token ceiling above the configured default,
       * without changing the default for everything else. */
      maxTokens?: number;
      /** A run-specific instruction from the human, riding the prompt — the
       * channel for "address the previous reviewer's findings". */
      note?: string;
      /** Override how many model calls one reply may chain, for every role in
       * this run. The default cap exists to stop circling; a hard task can
       * need more looking. */
      agentTurns?: number;
      /** Explicit consent to redo a task that was already accepted; without
       * it the engine refuses to relaunch finished work. */
      redo?: boolean;
    } = {},
  ) {
    return this.request<Run>("POST", `/v1/projects/${projectId}/runs`, {
      task_id: taskId,
      // Empty means "let the engine resolve the configured build mode". Do
      // not invent solo here: the engine owns fallback and records whether
      // the choice came from Settings, the project, or its final fallback.
      ...(opts.mode ? { mode: opts.mode } : {}),
      ducklings: opts.ducklings ?? [],
      seats: opts.seats ?? {},
      rounds: opts.rounds ?? 0,
      note: opts.note || undefined,
      agent_turns: opts.agentTurns || undefined,
      autonomy: opts.yes ? "yolo" : "",
      redo: opts.redo || undefined,
      // Omitted rather than zeroed: the engine fills every unset limit from the
      // defaults, and a zero would be a ceiling of zero.
      ...(opts.maxTokens ? { budget: { max_tokens: opts.maxTokens } } : {}),
    });
  }

  /** Write the failing test for a task, before the code exists.
   *
   * thenBuild chains the person's whole intent into one click: when the test
   * lands red it is committed — pre-authorized by this request — and the
   * build starts against it with the given options. One decision per task,
   * at the build's gate, with the committed test in the diff. */
  testStart(
    projectId: string,
    taskId: string,
    duckling = "",
    chain?: {
      thenBuild: boolean;
      /** The TEST phase's own mode and seats — independent of the build's,
       * because a person who pairs the build does not owe the test a pair. */
      testMode?: string;
      testDucklings?: string[];
      testSeats?: Record<string, string>;
      mode?: string;
      ducklings?: string[];
      seats?: Record<string, string>;
      maxTokens?: number;
      agentTurns?: number;
      /** A run-specific instruction carried into the build retry. */
      note?: string;
      /** Explicit consent to redo a task that was already accepted. */
      redo?: boolean;
    },
  ) {
    return this.request<Run>("POST", `/v1/projects/${projectId}/tests`, {
      task_id: taskId,
      duckling,
      mode: chain?.testMode ?? "",
      ducklings: chain?.testDucklings ?? [],
      seats: chain?.testSeats ?? {},
      then_build: chain?.thenBuild ?? false,
      note: chain?.note || undefined,
      redo: chain?.redo || undefined,
      build: chain?.thenBuild
        ? {
            task_id: taskId,
            ...(chain.mode ? { mode: chain.mode } : {}),
            ducklings: chain.ducklings ?? [],
            seats: chain.seats ?? {},
            ...(chain.maxTokens ? { budget: { max_tokens: chain.maxTokens } } : {}),
            ...(chain.agentTurns ? { agent_turns: chain.agentTurns } : {}),
          }
        : undefined,
    });
  }

  /** Withdraw a committed failing test: the engine reverts its commit —
   * deterministic, no model — freeing the task and the project's queue. The
   * other exit from a broken chain, beside building until green. */
  testRetire(projectId: string, taskId: string) {
    return this.request<Run>(
      "POST",
      `/v1/projects/${projectId}/tasks/${encodeURIComponent(taskId)}/retire-test`,
    );
  }

  /** Start a conversation with a chosen duckling about a bug or task — its
   * history rides as context, its tools are read-only, the run view is the
   * chat panel. */
  chatStart(projectId: string, req: {
    duckling: string;
    aboutKind: string;
    aboutId: string;
    message: string;
    images?: string[];
    diagnosticScope?: "subject" | "subject+harness";
    bugTarget?: "subject" | "harness";
  }) {
    return this.request<Run>("POST", `/v1/projects/${projectId}/chats`, {
      duckling: req.duckling, about_kind: req.aboutKind, about_id: req.aboutId, message: req.message,
      ...(req.images?.length ? { images: req.images } : {}),
      ...(req.diagnosticScope ? { diagnostic_scope: req.diagnosticScope } : {}),
      ...(req.bugTarget ? { bug_target: req.bugTarget } : {}),
    });
  }
  /** Send the next message in a paused chat. */
  chatSend(runId: string, message: string, images?: string[], duckling?: string) {
    return this.request<Run>("POST", `/v1/runs/${runId}/chat`, {
      message,
      ...(images?.length ? { images } : {}),
      // Switches the consultant first; this message goes to the new one.
      ...(duckling ? { duckling } : {}),
    });
  }
  /** Switch a waiting chat's consultant duckling (B-513). The next reply comes
   * from the new duckling with the whole conversation so far; refused while
   * the consultant is still answering. */
  chatSwitch(runId: string, duckling: string) {
    return this.request<Run>("POST", `/v1/runs/${runId}/chat/consultant`, { duckling });
  }
  /** End a chat as finished — a done consultation is not an abort. */
  chatEnd(runId: string) {
    return this.request<Run>("POST", `/v1/runs/${runId}/chat/end`);
  }

  /** The app's run configuration and managed-process state. */
  appStatus(projectId: string) {
    return this.request<AppStatus>("GET", `/v1/projects/${projectId}/app`);
  }
  /** Start the app via run.command as an engine-managed process. */
  appStart(projectId: string) {
    return this.request<AppStatus>("POST", `/v1/projects/${projectId}/app/start`);
  }
  /** Start the app from a paused run's worktree, to verify its live checks (B-552). */
  runAppStart(runId: string) {
    return this.request<AppStatus>("POST", `/v1/runs/${runId}/app/start`);
  }
  /** Stop the managed app — kills the whole process group. */
  appStop(projectId: string) {
    return this.request<void>("POST", `/v1/projects/${projectId}/app/stop`);
  }

  /** File the run's final reviewer findings as bug reports, with provenance.
   * Idempotent on the engine: a second filing is refused, not duplicated. */
  runFileFindings(id: string) {
    return this.request<{ items: { id: string; title: string }[] }>(
      "POST",
      `/v1/runs/${id}/findings/file`,
    );
  }

  /** Remove one budget cap from a live run — one-way, recorded on the run.
   * Per-cap on purpose: lifting tokens leaves the dollar ceiling standing.
   * "calls" is the per-reply call cap inside the agent loop; its lift lands
   * mid-reply, on the loop's very next call. */
  runBudgetLift(id: string, kind: "tokens" | "usd" | "turns" | "wallclock" | "calls") {
    return this.request<Run>("POST", `/v1/runs/${id}/budget/lift`, { kind });
  }

  /** Review an accepted task. */
  reviewStart(projectId: string, taskId: string) {
    return this.request<Run>("POST", `/v1/projects/${projectId}/reviews`, { task_id: taskId });
  }

  /** The roster as it will actually be used — including the roles the engine
   * filled in, which the file does not declare. */
  /** Who would play each role — for a mode, when named, so the answer matches
   * the run about to start rather than the bare roster a line-up overrides. */
  globalRosterGet(mode: string) {
    return this.request<{ entries: RosterEntry[] | null; warning?: string }>(
      "GET", `/v1/defaults/roster?mode=${encodeURIComponent(mode)}`,
    ).then((r) => ({ entries: r.entries ?? [], warning: r.warning }));
  }
  roster(projectId: string, mode = ""): Promise<{ entries: RosterEntry[]; warning?: string; project_default?: string }> {
    const q = mode ? `?mode=${encodeURIComponent(mode)}` : "";
    return this.request<{ entries: RosterEntry[] | null; warning?: string; project_default?: string }>(
      "GET",
      `/v1/projects/${projectId}/roster${q}`,
    ).then((r) => ({ entries: r.entries ?? [], warning: r.warning, project_default: r.project_default }));
  }
  rosterGet(projectId: string, mode: string) {
    return this.roster(projectId, mode);
  }
  /** Compatibility spelling used by desktop launcher mocks and generated clients. */
  RosterGet(projectId: string, mode: string) {
    return this.rosterGet(projectId, mode);
  }
  rosterSet(projectId: string, role: string, duckling: string) {
    return this.request<unknown>("PUT", `/v1/projects/${projectId}/roster`, { role, duckling });
  }

  /** Replace the ordered duckling list for one project mode seat. */
  RosterSetManyMode(projectId: string, mode: string, role: string, ducklings: string[]) {
    return this.request<unknown>("PUT", `/v1/projects/${projectId}/roster`, { mode, role, ducklings });
  }
  /** Replace one canonical global mode seat (or role pin). */
  GlobalRosterSet(mode: string, role: string, ducklings: string[]) {
    return this.request<unknown>("PUT", "/v1/defaults/roster", { mode, role, ducklings });
  }
  /** Remove a project pin, restoring the inherited global seat. */
  RosterUnpin(projectId: string, mode: string, role: string) {
    return this.request<unknown>("DELETE", `/v1/projects/${projectId}/roster`, { mode, role });
  }

  /** Ask a duckling to say something, to find out whether it answers at all. */
  ducklingProbe(id: string) {
    return this.request<Record<string, unknown>>("POST", `/v1/ducklings/${id}/probe`);
  }

  /** The configured gate beside the one detection finds today. */
  projectGate(id: string) {
    return this.request<GateStatus>("GET", `/v1/projects/${id}/gate`);
  }
  /** Run the gate now. On demand, never on a page load: a gate can be a whole
   * test suite, and a screen that ran one every time it opened would make
   * looking expensive — which is how people stop looking. */
  gateRun(id: string) {
    return this.request<GateResult>("POST", `/v1/projects/${id}/gate/run`);
  }
  /** Adopt the detected gate. Never automatic: a gate decides what a verdict
   * means, and changing that silently makes two runs incomparable while both
   * claim to have been measured the same way. */
  /** The visual gate's settings, recent captures and reference images. */
  visualCheck(id: string) {
    return this.request<VisualCheckView>("GET", `/v1/projects/${id}/visual-check`);
  }
  visualCheckSet(id: string, req: VisualCheckSetRequest) {
    return this.request<VisualCheckView>("PUT", `/v1/projects/${id}/visual-check`, req);
  }
  /** Copy an image into the project's references; returns its REF-IMG id. */
  referenceImport(id: string, path: string) {
    return this.request<ReferenceImageInfo>("POST", `/v1/projects/${id}/reference-images`, { path });
  }
  // Desktop capability: "GET", `/v1/projects/${projectId}/reference-images/${ref}` (implemented as a blob URL).
  async referenceImageUrl(projectId: string, ref: string): Promise<string> {
    const f = this.opts.fetchFn ?? fetch;
    const headers: Record<string, string> = { Authorization: `Bearer ${this.opts.token}` };
    if (this.opts.version) headers["X-Ducklab-Client"] = this.opts.version;
    const resp = await f(
      `${this.opts.baseUrl}/v1/projects/${encodeURIComponent(projectId)}/reference-images/${encodeURIComponent(ref)}`,
      { headers },
    );
    if (!resp.ok) throw new Error(`reference ${ref}: ${resp.status}`);
    return URL.createObjectURL(await resp.blob());
  }
  projectGateAdopt(id: string) {
    return this.request<GateStatus>("POST", `/v1/projects/${id}/gate`);
  }
  /** Forget a project. The engine unregisters it; the files stay. */
  projectForget(id: string) {
    return this.request<unknown>("DELETE", `/v1/projects/${id}`);
  }
  projectStatus(id: string) {
    return this.request<ProjectStatus>("GET", `/v1/projects/${id}/status`);
  }
  projectRecover(id: string, action: "cherry-pick-chain" | "restore-as-fresh-commit", commitSha: string, requester: string) {
    return this.request<{ commit_sha: string }>("POST", `/v1/projects/${id}/recover/${action}`, { commit_sha: commitSha, requester });
  }
  /** Configured providers. Carries the *name* of the key's environment
   * variable and whether it is set — never a key (I10). */
  providers() {
    return this.request<{ items: ProviderView[] | null }>("GET", "/v1/providers").then(
      (r) => r.items ?? [],
    );
  }
  providerSet(id: string, body: Partial<ProviderView>) {
    return this.request<unknown>("PUT", `/v1/providers/${id}`, body);
  }
  providerRemove(id: string) {
    return this.request<unknown>("DELETE", `/v1/providers/${id}`);
  }
  /** Starts a subscription sign-in (codex providers). The engine keeps the
   *  tokens; this returns only the page and the one-time code. */
  providerLoginStart(id: string) {
    return this.request<ProviderLogin>("POST", `/v1/providers/${encodeURIComponent(id)}/login`, {});
  }
  providerLoginStatus(id: string) {
    return this.request<ProviderLogin>("GET", `/v1/providers/${encodeURIComponent(id)}/login`);
  }
  providerLogout(id: string) {
    return this.request<unknown>("DELETE", `/v1/providers/${encodeURIComponent(id)}/login`);
  }
  /** Per-agent tokens (B-550). Every call is the person's: the engine
   *  refuses them to an agent's credential. */
  agentTokens() {
    return this.request<AgentTokenList>("GET", "/v1/agent-tokens");
  }
  /** Issues a token. The secret is in this answer only. */
  agentTokenCreate(name: string, grants: AgentGrant[]) {
    return this.request<{ token: AgentToken; secret: string }>("POST", "/v1/agent-tokens", { name, grants });
  }
  agentTokenSetGrants(id: string, grants: AgentGrant[]) {
    return this.request<AgentToken>("PATCH", `/v1/agent-tokens/${encodeURIComponent(id)}`, { grants });
  }
  agentTokenRevoke(id: string) {
    return this.request<AgentToken>("DELETE", `/v1/agent-tokens/${encodeURIComponent(id)}`);
  }
  agentTokenLegacySet(enabled: boolean) {
    return this.request<{ legacy_enabled: boolean }>("PUT", "/v1/agent-tokens/legacy", { enabled });
  }
  providerModelEndpoints(id: string, model: string) {
    return this.request<{ items: ModelEndpoint[] | null }>(
      "GET",
      `/v1/providers/${encodeURIComponent(id)}/model-endpoints?model=${encodeURIComponent(model)}`,
    ).then((r) => r.items ?? []);
  }
  providerModels(id: string) {
    return this.request<{ items: string[] | null }>(
      "GET",
      `/v1/providers/${encodeURIComponent(id)}/models`,
    ).then((r) => r.items ?? []);
  }
  ducklingSet(id: string, body: Record<string, unknown>) {
    return this.request<unknown>("PUT", `/v1/ducklings/${id}`, body);
  }
  /** Where projects started from an idea go (B-456): the stored preference
   * (empty = built-in) and the folder actually in effect. */
  projectDefaults() {
    return this.request<ProjectDefaultsView>("GET", "/v1/defaults/projects");
  }
  projectDefaultsSet(body: { projects_dir: string }) {
    return this.request<ProjectDefaultsView>("PUT", "/v1/defaults/projects", body);
  }
  engineDefaults() {
    return this.request<EngineDefaultsView>("GET", "/v1/defaults/engine");
  }
  engineDefaultsSet(body: EngineDefaultsView) {
    return this.request<EngineDefaultsView>("PUT", "/v1/defaults/engine", body);
  }
  diagnosticDefaults() {
    return this.request<DiagnosticDefaultsView>("GET", "/v1/defaults/diagnostics");
  }
  diagnosticDefaultsSet(body: Pick<DiagnosticDefaultsView, "harness_project_id">) {
    return this.request<DiagnosticDefaultsView>("PUT", "/v1/defaults/diagnostics", body);
  }
  /** The budget every run starts with. It was invisible and immutable: a run
   * that hit the ceiling failed with a number nobody had chosen. */
  budgetDefaults() {
    return this.request<BudgetView>("GET", "/v1/defaults/budget");
  }
  /** Keep the omission-preserving BudgetUpdate contract: a field absent from
   * the body is left at its current value, never zeroed (B-262). */
  budgetDefaultsSet(body: Partial<BudgetView>) {
    return this.request<BudgetView>("PUT", "/v1/defaults/budget", body);
  }
  /** Rounds per mode and the per-turn model-call cap. Both lived only in the
   * scripts and the engine config, so changing how many times a reviewer got to
   * push back meant editing Go and rebuilding. */
  modeDefaults() {
    return this.request<ModeDefaultsView>("GET", "/v1/defaults/modes");
  }
  /** Seat-suggestion criteria per role: in effect, defaults, catalog. */
  /** Run the project's declared install chain ([install] in project.toml). */
  projectInstall(projectId: string) {
    return this.request<{ command: string; exit_code: number; output: string; seconds: number; ok: boolean }>(
      "POST", `/v1/projects/${projectId}/install`,
    );
  }
  /** The project's skills — global shadowed by project-local — with the
   *  problems `skill validate` would report and the pending flag a
   *  duckling-authored skill wears until its run is accepted. */
  skills(projectId: string) {
    // The engine's list envelope is {items}, like the other collection
    // routes — the view once read a field the response never had and every
    // project looked skill-less.
    return this.request<{ items: SkillSummary[] }>("GET", `/v1/projects/${projectId}/skills`);
  }
  skillGet(projectId: string, name: string) {
    return this.request<SkillDetail>("GET", `/v1/projects/${projectId}/skills/${name}`);
  }
  skillNew(projectId: string, name: string, runnable: boolean) {
    return this.request<SkillDetail>("POST", `/v1/projects/${projectId}/skills`, { name, runnable });
  }
  /** Runs a runnable skill. {output, failed}: a skill that ran and exited
   *  non-zero is an answer with output, not a request error. */
  /** Replace a skill's SKILL.md; the reply carries the saved text's
   *  validation problems — saving broken is allowed, shipping it silently
   *  broken is not. */
  skillSave(projectId: string, name: string, content: string) {
    return this.request<{ problems?: string[] }>("PUT", `/v1/projects/${projectId}/skills/${name}`, {
      content,
    });
  }
  skillDelete(projectId: string, name: string) {
    return this.request<{ deleted?: boolean }>("DELETE", `/v1/projects/${projectId}/skills/${name}`);
  }
  skillRun(projectId: string, name: string, args: Record<string, unknown>) {
    return this.request<{ output?: string; failed?: boolean }>(
      "POST",
      `/v1/projects/${projectId}/skills/${name}/run`,
      { args },
    );
  }
  candidateCriteria() {
    return this.request<CandidateCriteriaView>("GET", "/v1/defaults/candidates");
  }
  /** Replace the configured criteria; a role omitted keeps its default, an
   *  empty list turns that seat's suggestions off. */
  candidateCriteriaSet(criteria: Record<string, string[]>) {
    return this.request<CandidateCriteriaView>("PUT", "/v1/defaults/candidates", { criteria });
  }
  modeDefaultsSet(body: ModeDefaultsView) {
    return this.request<ModeDefaultsView>("PUT", "/v1/defaults/modes", body);
  }
  ducklingRemove(id: string) {
    return this.request<unknown>("DELETE", `/v1/ducklings/${id}`);
  }
  ducklingTest(id: string, prompt: string) {
    return this.request<{ text: string; prompt_tokens?: number; completion_tokens?: number; cost_usd?: number }>(
      "POST",
      `/v1/ducklings/${id}/test`,
      { prompt },
    );
  }
  ducklings() {
    return this.request<{ items: Duckling[] }>("GET", "/v1/ducklings").then((r) => r.items ?? []);
  }
  /** Evidence assembled by the scorecard service; the roster never infers it. */
  Scorecards() {
    return this.request<{ items: Scorecard[] }>("GET", "/v1/ducklings/scorecards").then((r) => r.items ?? []);
  }
  runs(projectId?: string, options?: { limit?: number; offset?: number }) {
    const params = new URLSearchParams();
    if (projectId) params.set("project", projectId);
    if (options?.limit !== undefined) params.set("limit", String(options.limit));
    if (options?.offset !== undefined) params.set("offset", String(options.offset));
    const query = params.toString();
    return this.request<{ items: Run[]; total?: number }>("GET", `/v1/runs${query ? `?${query}` : ""}`).then((r) => r.items ?? []);
  }
  run(id: string) {
    return this.request<{ run: Run; events: unknown[]; landing_offer?: LandingOffer }>("GET", `/v1/runs/${id}`);
  }
  /** Ask the live engine to checkpoint work before its caller replaces it. */
  restart(requester: string) {
    return this.request<{ status: string }>("POST", "/v1/restart", { requester });
  }
  /** Every model call this run made: what was sent, what came back, what it
   * cost. The one place that shows what a model was actually given — a prompt
   * is assembled from a task, a spec, a transcript and a toolbelt, and when the
   * answer is wrong the question is usually where to look. */
  runLLM(id: string, fromSeq = 0) {
    // Query string built apart: the desktop-coverage pin reads the route
    // literal, and a ternary inside it hid the path from the matcher.
    const qs = fromSeq > 0 ? `?from_seq=${fromSeq}` : "";
    return this.request<{ items: LLMCall[] | null; total: number }>(
      "GET",
      `/v1/runs/${id}/llm` + qs,
    ).then((r) => r.items ?? []);
  }
  /** Resume a run the engine's own restart or shutdown paused. A human gate is
   * not a resume point — it is answered, not continued. */
  /** Reseat a weather-paused run's seats onto the fallback and resume. */
  runReseat(id: string, from: string, to: string) {
    return this.request<Run>("POST", `/v1/runs/${id}/reseat`, { from, to });
  }
  /** A note, when given, rides the resumed run's next turns beside its
   * launch note (B-493); without one the request carries no body. */
  runResume(id: string, note?: string) {
    const text = note?.trim();
    return this.request<Run>("POST", `/v1/runs/${id}/resume`, text ? { note: text } : undefined);
  }
  runDiff(id: string) {
    return this.request<{ diff: string; tests?: string }>("GET", `/v1/runs/${id}/diff`).then((r) => ({
      diff: r.diff ?? "",
      // Present only for a run flagged for editing tests it was not asked to
      // touch (05 §5.3).
      tests: r.tests ?? "",
    }));
  }
  runCandidates(id: string) {
    return this.request<{ items: Candidate[] }>("GET", `/v1/runs/${id}/candidates`).then(
      (r) => r.items ?? [],
    );
  }
  /** What a person asked this run for. Empty for runs that were not seeded. */
  runPrototype(id: string) {
    return this.request<{ html: string; checks: {setup?: {target: string; key?: string}[]; target: string; key?: string; observe: string; expected: string}[] | null }>("GET", `/v1/runs/${id}/prototype`);
  }
  runBrief(id: string) {
    return this.request<{ brief: string }>("GET", `/v1/runs/${id}/brief`).then((r) => r.brief ?? "");
  }
  runVerify(id: string, tail = 500) {
    return this.request<{ output: string }>("GET", `/v1/runs/${id}/verify?tail=${tail}`).then(
      (r) => r.output ?? "",
    );
  }
  accept(id: string, message = "", resolveAdditiveConflicts = false, humanVerified: number[] = [], laneWidening: string[] = []) {
    return this.request<AcceptResult>("POST", `/v1/runs/${id}/accept`, {
      message,
      resolve_additive_conflicts: resolveAdditiveConflicts,
	  human_verified: humanVerified,
	  lane_widening: laneWidening,
    });
  }
  reject(id: string, reason = "") {
    return this.request<void>("POST", `/v1/runs/${id}/reject`, { reason });
  }
  /** The person confirms an agent's approval request (B-530): the decision
   * runs as the person's, recorded with the requesting agent beside it. */
  approveRequest(runId: string, requestId: string) {
    return this.request<ApprovalDecision>(
      "POST",
      `/v1/runs/${runId}/approval-requests/${requestId}/approve`,
      {},
    );
  }
  /** The person declines an agent's approval request; nothing is decided. */
  declineRequest(runId: string, requestId: string, reason = "") {
    return this.request<ApprovalRequest>(
      "POST",
      `/v1/runs/${runId}/approval-requests/${requestId}/decline`,
      { reason },
    );
  }
  land(id: string, commitSha: string, note = "") {
    return this.request<void>("POST", `/v1/runs/${id}/land`, { commit_sha: commitSha, note });
  }
  abort(id: string) {
    return this.request<void>("POST", `/v1/runs/${id}/abort`);
  }
  answer(id: string, questionId: string, answer: string, widenLane: string[] = []) {
    return this.request<void>("POST", `/v1/runs/${id}/answer`, {
      question_id: questionId,
      answer,
	  widen_lane: widenLane,
    });
  }

  artifact(projectId: string, kind: string) {
    return this.request<Artifact>("GET", `/v1/projects/${projectId}/artifacts/${kind}`);
  }
  /** Check a complete hand-written candidate against the engine's artifact
   * grammar without writing it or creating a proposal. */
  artifactLint(projectId: string, kind: string, content: string) {
    return this.request<ArtifactLintResult>(
      "POST",
      `/v1/projects/${projectId}/artifacts/${kind}/lint`,
      { content },
    );
  }
  /** Promote a proposal to the artifact. This is the human gate (05 §1.1) —
   * the only caller is a person clicking Accept, never a model. */
  /** Start intake, spec or plan.
   *
   * `from` seeds intake: a file path if it reads as one, otherwise the brief
   * text itself — the engine treats an unreadable path as the brief, so
   * pasting a sentence needs no file. */
  stageStart(
    projectId: string,
    stage: string,
    opts: { from?: string; mode?: string; revise?: string; reviseFindings?: string; revisesRun?: string; rounds?: number; adopt?: boolean; extend?: string; splitTask?: string; settle?: boolean; images?: string[]; ducklings?: string[]; agentTurns?: number; refs?: StageRef[]; supportProfile?: "auto" | "small" | "standard" } = {},
  ) {
    return this.request<Run>("POST", `/v1/projects/${projectId}/stages/${stage}`, {
      stage,
      from: opts.from ?? "",
      // Set only when revising: it turns the run from "write this document"
      // into "edit this one", which is the answer to a draft that is almost
      // right. The person's own words only (B-521).
      revise: opts.revise ?? "",
      // B-521: reviewer findings carried into the revision, apart from the
      // person's note so neither the prompt nor the intent journal calls
      // them the person's; and the run being revised, whose references,
      // mode, rounds and intent the revision continues.
      revise_findings: opts.reviseFindings || undefined,
      revises_run: opts.revisesRun || undefined,
      // Intake only: survey the tree into the requirements the code already
      // satisfies, instead of interviewing about an idea.
      adopt: opts.adopt ?? false,
      // Reference documents: paths (files or folders of .md/.txt) the engine
      // loads bounded into the prompt — a wiki outside the project root is
      // the commonest home of adoption context.
      refs: opts.refs ?? [],
      // Plan only: the light path out of review — an architect amends the
      // plan for a small change instead of running the whole design cycle.
      extend: opts.extend ?? "",
      split_task: opts.splitTask ?? "",
      // Spec only: settle spec-debt — the engine assembles the revision
      // prompt from the debt itself, so the person clicks instead of writing.
      settle: opts.settle ?? false,
      // Amendment evidence: data-URL screenshots shown to a seeing architect.
      images: opts.images ?? undefined,
      // Per-run seat override from the clicked chip; the team's saved seats
      // stay untouched. Architect first, critics after.
      ducklings: opts.ducklings ?? undefined,
      support_profile: opts.supportProfile ?? undefined,
      // Calls-per-reply for every seat this stage runs; -1 lifts the cap.
      agent_turns: opts.agentTurns || undefined,
      mode: opts.mode ?? "",
      rounds: opts.rounds ?? 0,
      stream: true,
    });
  }

  promote(projectId: string, kind: string, approvedBy = "human") {
    return this.request<Artifact>("POST", `/v1/projects/${projectId}/artifacts/${kind}/promote`, {
      approved_by: approvedBy,
    });
  }
  /** `proposed` names the stages whose pending proposal was checked instead of
   * the approved artifact — the findings are about what you are deciding on,
   * not what you already accepted. */
  /** Discard a pending proposal. A rejected one stays on disk by design
   * (05 §1.1) — a failed attempt is a record — so letting it go is a person's
   * explicit act, never a side effect of the reject. */
  artifactDiscard(projectId: string, kind: string) {
    return this.request<{ discarded: string }>(
      "DELETE",
      `/v1/projects/${projectId}/artifacts/${kind}/proposal`,
    );
  }
  /** The development report: narrative from the approved requirements, the
   * requirement→spec→task matrix with statuses, bug fixes, releases, spine
   * health. Deterministic — no model writes the record. */
  traceReport(projectId: string) {
    return this.request<{ rendered: string }>("GET", `/v1/projects/${projectId}/trace/report`);
  }

  /** The flow report (B-556): where delivery time goes — model turns, gates,
   * waits on the owner by kind and the longest ones, bug lead time and owner
   * actions, first-pass builds. Deterministic — no model writes it. */
  flowReport(projectId: string) {
    return this.request<{ rendered: string }>("GET", `/v1/projects/${projectId}/report/flow`);
  }

  traceCheck(projectId: string) {
    return this.request<{ errors: TraceError[] | null; proposed?: string[] | null }>(
      "GET",
      `/v1/projects/${projectId}/trace/check`,
    ).then((r) => ({ errors: r.errors ?? [], proposed: r.proposed ?? [] }));
  }
  traceShow(projectId: string, id: string) {
    return this.request<Record<string, unknown>>("GET", `/v1/projects/${projectId}/trace/${id}`);
  }
  /** The first task ready to be started: dependencies accepted, not blocked,
   * not already being run. The board shows every task's state and never
   * answered the question a person actually arrives with. */
  taskNext(projectId: string) {
    return this.request<Task | Record<string, never>>(
      "GET",
      `/v1/projects/${projectId}/tasks/next`,
    ).then((t) => ("id" in t && t.id ? (t as Task) : null));
  }
  bugs(projectId: string, openOnly = false, summary = false) {
    const q = new URLSearchParams();
    if (openOnly) q.set("open", "true");
    if (summary) q.set("summary", "true");
    const suffix = q.size ? `?${q}` : "";
    return this.request<{ items: Bug[] | null; total: number }>(
      "GET",
      `/v1/projects/${projectId}/bugs${suffix}`,
    ).then((r) => r.items ?? []);
  }
  /** Full report detail is loaded only after its summary card is selected. */
  bug(projectId: string, bugId: string) {
    return this.request<Bug>("GET", `/v1/projects/${projectId}/bugs/${encodeURIComponent(bugId)}`);
  }
  /** File a report. Severity is taken as given: a reporter saying "critical"
   * may be wrong, but a tool that quietly downgrades what it was told is a tool
   * nobody reports to twice — triage is where that judgement belongs. */
  /** Attach one file (as base64) to a bug. The screenshot that says what a
   * paragraph cannot — and what a vision triager gets shown. */
  bugAttach(projectId: string, bugId: string, filename: string, dataBase64: string) {
    return this.request<{ items: string[] }>(
      "POST",
      `/v1/projects/${projectId}/bugs/${encodeURIComponent(bugId)}/attachments`,
      { filename, data: dataBase64 },
    );
  }
  /** Fetch one attachment as a blob URL — <img src> cannot carry the auth
   * header, so the bytes come through the client and the URL is local. */
  async runCaptureUrl(runId: string, name: string): Promise<string> {
    const f = this.opts.fetchFn ?? fetch;
    const headers: Record<string, string> = { Authorization: `Bearer ${this.opts.token}` };
    if (this.opts.version) headers["X-Ducklab-Client"] = this.opts.version;
    const resp = await f(
      `${this.opts.baseUrl}/v1/runs/${encodeURIComponent(runId)}/captures/${encodeURIComponent(name)}`,
      { headers },
    );
    if (!resp.ok) throw new Error(`capture ${name}: ${resp.status}`);
    return URL.createObjectURL(await resp.blob());
  }

  async bugAttachmentUrl(projectId: string, bugId: string, name: string): Promise<string> {
    const f = this.opts.fetchFn ?? fetch;
    const headers: Record<string, string> = { Authorization: `Bearer ${this.opts.token}` };
    if (this.opts.version) headers["X-Ducklab-Client"] = this.opts.version;
    const resp = await f(
      `${this.opts.baseUrl}/v1/projects/${projectId}/bugs/${encodeURIComponent(bugId)}/attachments/${encodeURIComponent(name)}`,
      { headers },
    );
    if (!resp.ok) throw new Error(`attachment ${name}: ${resp.status}`);
    return URL.createObjectURL(await resp.blob());
  }

  bugAdd(projectId: string, body: { title: string; body?: string; severity?: string }) {
    return this.request<Bug>("POST", `/v1/projects/${projectId}/bugs`, {
      severity: "normal",
      reporter: "human",
      source: "desktop",
      ...body,
    });
  }
  /** Triage every open report: severity, suspected files, duplicates. Returns
   * the run doing it, which is watchable like any other. */
  triageBugs(projectId: string, bugId?: string) {
    return this.request<Run>(
      "POST",
      `/v1/projects/${projectId}/bugs/triage`,
      bugId ? { bug_id: bugId } : undefined,
    );
  }
  /** Re-triage the bugs an earlier triage run was given, with another
   * triager. The engine ends that run first if it has not ended (B-522). */
  triageRelaunch(projectId: string, runId: string, triager: string) {
    return this.request<Run>("POST", `/v1/projects/${projectId}/bugs/triage`, {
      relaunch_of: runId,
      ducklings: [triager],
    });
  }
  /** Correct what a report says. A bug could be moved, triaged and promoted but
   * never edited, so a typo or a missing detail lived as long as the bug did —
   * and the triager, and then the implementer, worked from it. */
  bugEdit(projectId: string, bugId: string, body: { title?: string; body?: string; severity?: string; proposal?: BugPortion[] }) {
    return this.request<Bug>("PUT", `/v1/projects/${projectId}/bugs/${bugId}`, body);
  }
  /** Amend one task's prose through the plan document; its lanes stay intact. */
  taskBodyUpdate(projectId: string, taskId: string, body: string) {
    return this.request<Task>("PUT", `/v1/projects/${projectId}/tasks/${encodeURIComponent(taskId)}`, { body });
  }
  /** Remove a task from the plan. The engine refuses once a run has named it,
   * because the runs, the reports and the spine all point at it. */
  taskRemove(projectId: string, taskId: string) {
    return this.request<{ removed: string; bug?: string; bug_status?: string }>(
      "DELETE",
      `/v1/projects/${projectId}/tasks/${taskId}`,
    );
  }
  /** Record work already merged outside a Ducklab run against the same
   * accepted-run ledger used by Now, dependencies and release inventory. */
  taskLand(projectId: string, taskId: string, commitSha: string, reason: string, confirmTask = false) {
    return this.request<Run>("POST", `/v1/projects/${projectId}/tasks/${encodeURIComponent(taskId)}/land`, {
      commit_sha: commitSha,
      reason,
      confirm_task: confirmTask,
      actor: "human",
    });
  }
  /** Move a bug. The engine refuses transitions the loop does not allow, so
   * the error it returns is the one worth showing. */
  moveBug(projectId: string, bugId: string, status: string) {
    return this.request<Bug>("POST", `/v1/projects/${projectId}/bugs/${bugId}/status`, {
      status,
    });
  }
  promoteBug(projectId: string, bugId: string, note?: string) {
    return this.request<{ bug: string; task: string; status: string }>(
      "POST",
      `/v1/projects/${projectId}/bugs/${bugId}/promote`,
      note?.trim() ? { note: note.trim() } : undefined,
    );
  }
  /** The solo-baseline comparison (03 §3.10). `rendered` is the engine's own
   * table; the rows are for charting. */
  report(projectId: string, by: "mode" | "duckling" | "role" | "task", since = "") {
    const q = new URLSearchParams({ by });
    if (since) q.set("since", since);
    return this.request<{
      by: string;
      baseline: string;
      rows: ReportRow[] | null;
      deltas: ReportDelta[] | null;
      rendered: string;
    }>("GET", `/v1/projects/${projectId}/report?${q}`).then((r) => ({
      ...r,
      rows: r.rows ?? [],
      deltas: r.deltas ?? [],
    }));
  }

  /** Past bench results, newest first. Not project-scoped: a bench measures
   * the models, not a repo. */
  /** Start a bench without holding the request open: the engine validates the
   * picks synchronously — a misspelled duckling is refused here, not found in a
   * log twenty minutes later — then runs every cell as an ordinary run. The
   * result appears in benchList when it finishes. */
  benchStart(body: { ducklings: string[]; modes: string[]; suite?: string }) {
    return this.request<{ started: boolean; suite: string; cells: number }>(
      "POST",
      "/v1/bench/start",
      body,
    );
  }
  benchList() {
    return this.request<{ items: BenchSummary[] | null }>("GET", "/v1/bench").then(
      (r) => r.items ?? [],
    );
  }

  benchGet(suite: string, stamp: string) {
    return this.request<{ result: BenchResult; rendered: string }>(
      "GET",
      `/v1/bench/${suite}/${stamp}`,
    );
  }

  reviews(projectId: string) {
    return this.request<{ items: ReviewSummary[] | null }>(
      "GET",
      `/v1/projects/${projectId}/reviews`,
    ).then((r) => r.items ?? []);
  }
  review(projectId: string, taskId: string) {
    return this.request<{ markdown: string }>(
      "GET",
      `/v1/projects/${projectId}/reviews/${taskId}`,
    ).then((r) => r.markdown ?? "");
  }
  projectAutonomy(projectId: string) {
    return this.request<{ autonomy: string }>("GET", `/v1/projects/${projectId}/autonomy`);
  }

  projectAutonomySet(projectId: string, autonomy: string) {
    return this.request<{ autonomy: string }>("PUT", `/v1/projects/${projectId}/autonomy`, {
      autonomy,
    });
  }

  autopilotDefaults() {
    return this.request<AutopilotDefaultsView>("GET", "/v1/defaults/autopilot");
  }

  autopilotDefaultsSet(body: AutopilotDefaultsView) {
    return this.request<AutopilotDefaultsView>("PUT", "/v1/defaults/autopilot", body);
  }

  autopilot(projectId: string) {
    return this.request<AutopilotState>("GET", `/v1/projects/${projectId}/autopilot`);
  }

  autopilotSet(projectId: string, on: boolean, maxTasks = 0) {
    return this.request<AutopilotState>("POST", `/v1/projects/${projectId}/autopilot`, {
      on,
      max_tasks: maxTasks,
    });
  }

  releasePlan(projectId: string, bump: string, revise?: string) {
    return this.request<Run>("POST", `/v1/projects/${projectId}/releases`, revise ? { bump, revise } : { bump });
  }

  releaseCut(projectId: string, version: string) {
    return this.request<Record<string, unknown>>(
      "POST",
      `/v1/projects/${projectId}/releases/${version}/cut`,
    );
  }

  releases(projectId: string) {
    return this.request<{ items: ReleaseSummary[] | null }>(
      "GET",
      `/v1/projects/${projectId}/releases`,
    ).then((r) => r.items ?? []);
  }
  release(projectId: string, version: string) {
    return this.request<{ markdown: string }>(
      "GET",
      `/v1/projects/${projectId}/releases/${version}`,
    ).then((r) => r.markdown ?? "");
  }
  tasks(projectId: string, summary = false) {
    // items is null, not [], when a project has no plan yet.
    const suffix = summary ? "?summary=true" : "";
    return this.request<{ items: Task[] | null; total: number }>(
      "GET",
      `/v1/projects/${projectId}/tasks${suffix}`,
    ).then((r) => r.items ?? []);
  }

  /** The project's suggested next steps — the guide. Computed by the engine
   * from the real state (documents, tasks, bugs, paused runs), in the order
   * the loop itself would take them, each pointing at an action that already
   * exists. Deterministic: guidance that reads the state cannot go stale the
   * way a tutorial does. */
  projectNext(projectId: string) {
    return this.request<{ items: NextStep[] | null; total: number }>(
      "GET",
      `/v1/projects/${projectId}/next`,
    ).then((r) => r.items ?? []);
  }

  /** The guide, localized: one bug's or task's ladder position and the door
   * that is next — the answer the record's own card carries, so the person
   * examining B-012 never has to visit Now to learn what to do with it. */
  nextFor(projectId: string, ref: string) {
    return this.request<Journey>("GET", `/v1/projects/${projectId}/next/${encodeURIComponent(ref)}`);
  }
}

/** One rung of an entity's ladder. State: done | current | next | later | skipped | exit. */
export type JourneyRung = { id: string; label: string; state: string; at?: string; actor?: string };

/** An entity's position and its doors; door is steps[0] for one-button clients. */
export type Journey = { ref: string; kind: string; rungs: JourneyRung[]; steps: NextStep[]; door?: NextStep | null };
