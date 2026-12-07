/**
 * Pure derivations for the Run view.
 *
 * All the reasoning lives here rather than in components: an event stream
 * turned into lanes, a timeline and a gate verdict is real logic, and logic
 * inside JSX can only be tested through a DOM. Components below this file are
 * meant to be thin enough to be obviously correct.
 */

import type { DucklabEvent } from "../api/events";
import type { StatusRole } from "./colors";

export interface ToolCall {
  seq: number;
  tool: string;
  ok: boolean;
  ms?: number;
  detail?: string;
  /** Policy violations are always expanded; they are never routine. */
  violation?: boolean;
  /** An ask_advisor consult's answer: the rubber duck spoke inline, in the
   * middle of the turn. Rendered open — a consult is never routine, and the
   * advice the implementer acted on next must not be buried in the calls. */
  advice?: string;
  /** The call's salient argument — the path it read, the pattern it searched,
   * the command it ran. A live list of bare "fs_read fs_read fs_read" says a
   * model is busy without saying WITH WHAT. */
  target?: string;
}

/** Distils a tool call's args to the one argument a watcher wants: what it
 * touched. */
export function toolTarget(d: Record<string, unknown>): string | undefined {
  let a: Record<string, unknown> | null = null;
  try {
    a = JSON.parse(String(d.args ?? "")) as Record<string, unknown>;
  } catch {
    return undefined;
  }
  if (!a || typeof a !== "object") return undefined;
  let s: string;
  if (typeof a.path === "string" && a.path) {
    s = a.path;
    if (typeof a.start === "number" && typeof a.end === "number") {
      s += `:${a.start}–${a.end}`;
    }
  } else {
    const pick = a.pattern ?? a.cmd ?? a.command ?? a.glob ?? a.id ?? a.kind ?? a.question ?? a.name;
    if (pick === undefined || pick === null) return undefined;
    s = String(pick);
  }
  // The tail is the identity of a path; the head is the identity of a command.
  if (s.length > 64) {
    s = typeof a.path === "string" ? "…" + s.slice(-63) : s.slice(0, 63) + "…";
  }
  return s || undefined;
}

export interface TurnBlock {
  key: string;
  /** Coordinate used by the ephemeral delta stores. A repeated turn_start
   * keeps the engine's round:turn coordinate but receives a unique block key;
   * only the newest block may own this stream key. */
  streamKey?: string;
  round: number;
  turn: number;
  role: string;
  duckling: string;
  /** A bare message with no agent turn behind it — a chat's human messages,
   * mostly. Its key is synthetic, so it must never be looked up in the
   * delta/reasoning stores: those are keyed round:turn, and a human bubble
   * wearing the consultant's coordinates rendered the consultant's thinking
   * twice. */
  messageOnly?: boolean;
  /** The recorded author of an automated answer, never inferred as human. */
  author?: string;
  /** Anonymous label used instead of `duckling` when the turn is hidden. */
  label?: string;
  toolCalls: ToolCall[];
  text: string;
  done: boolean;
  /** The turn ended without finishing — its budget ran out, its provider failed.
   * What it said and did is real but partial, and a reader must not take it for
   * a complete record. */
  incomplete?: boolean;
  /** Durable notes captured when this turn was interrupted and later resumed. */
  checkpointNotes?: string;
  /** A recorded decision's fate (B-524). The words are recorded BEFORE the
   * door acts, so the record is an attempt until its decision_outcome says
   * taken or refused; absent on blocks that are not decision attempts. */
  decisionOutcome?: { outcome: "pending" | "taken" | "refused" | "interrupted"; error?: string };
  /** A later turn_start resumed this turn's checkpoint. */
  resumed?: boolean;
  /** What this turn was working on: a split's subtask, a tournament's
   * contestant slot. Two lanes with the same role and the same duckling are
   * otherwise indistinguishable, which is exactly what a split produces. */
  subject?: string;
  /** The tool that has STARTED and not yet completed — a gate command can
   * legally run for fifteen minutes, and without this the lane showed that
   * as unexplained silence. Cleared by the completion event. */
  pendingTool?: { tool: string; target?: string };
  /** A harness gate rendered as its own turn: "running" while the suite
   * executes, then the round's outcome. Not a model's turn — the reviewer's
   * approve above it and the silence below it are otherwise indistinguishable
   * from a hang. */
  gate?: "running" | "green" | "red" | string;
  /** The lifecycle phase that opened a harness gate. */
  gatePhase?: string;
  /** Recorded completion details for the gate that opened this block.
   * gateExitCode is the command's own exit code, not the gate's red/green: a
   * gate can be red over a passing command (B-510). */
  gateExitCode?: number;
  /** In words, why the gate is red when the command alone does not say:
   * "tests passed; visual check failed: …". */
  gateSummary?: string;
  gateCommand?: string;
  gateOutput?: string;
  gateDurationS?: number;
  /** The turn's recorded thinking, consolidated at turn end. The live deltas
   * are display state and die with the window; this is what a relaunched
   * desktop reads instead of showing the thinking gone. */
  reasoning?: string;
  /** True when another turn was open at the same time.
   *
   * Lanes are stacked, so concurrency reads as sequence: a reviewer of a split
   * cannot tell whether two pieces ran together or one after the other, and
   * those are different claims about what the models were given. */
  concurrent?: boolean;
  /** A reviewer's turn is a verdict, not prose. Present only when the engine
   * parsed one, so the lane can render findings instead of a JSON blob. */
  verdict?: string;
  findings?: Finding[];
  /** Deliverable ids the implementer reported undelivered when this
   * reviewer approved anyway — the contradiction the record flagged. */
  deliverablesGap?: number[];
  /** Harness-measured slices that failed a required visual check when this
   * reviewer approved (B-506), with the figure that decided it. */
  visualGap?: { id: number; figure: string }[];
  /** Findings this reviewer based on a diagnostic visual check's figure
   * (B-516): recorded as observations, they did not decide the verdict.
   * originalVerdict is what the reviewer said before they were set aside. */
  visualObservations?: { findings: VisualObservation[]; originalVerdict: string; effectiveVerdict: string };
  /** The reviewer approved while raising blocking findings it marked
   * visual_check, and the check is required: the approval was overridden. */
  visualOverride?: { originalVerdict: string; effectiveVerdict: string; reason: string };
  /** What images the engine showed this turn (B-504): reference ids, the
   * candidate's capture and diff — or that the seat could not see them. A
   * build that "matches REF-IMG" was once built and approved by seats that
   * never saw it, and nothing on the record said so. */
  images?: { canSee: boolean; shown: string[]; notes: string[] };
  /** A harness pause/resume rendered as its own divider in the lane. A run
   * that paused on its wallclock budget and was resumed replays the strategy
   * from round 1; without a marker the lane read imp → rev → imp → rev and
   * looked broken. */
  pause?: { reason: string; resumed: boolean; note?: string };
}

/** One thing a reviewer objected to. */
export interface Finding {
  severity: string;
  /** A path, or "*" for a class-level finding that names an invariant. */
  file?: string;
  line?: number;
  issue: string;
  fix?: string;
  /** The rule the change must hold; required when file is "*". */
  invariant?: string;
  /** The reviewer marked the finding as resting on the visual-check figure (B-516). */
  visual_check?: boolean;
}

/** A reviewer finding a diagnostic visual check recorded as an observation:
 * "field" when the reviewer marked it visual_check, "figure" when it quotes
 * the measured percentage or the allowance (B-516). */
export interface VisualObservation {
  finding: Finding;
  basis: string;
}

/** The implementer's deliverables report — the work contract, as filed. */
export interface DeliverableLine {
  id: number;
  text: string;
  status: "done" | "partial" | "not_done" | "blocked" | "unreported";
  note?: string;
  /** The harness's visual check measures this slice, not the implementer's
   * report (B-506): its status is the implementer's word, nothing more. */
  measured?: boolean;
}
export interface DeliverablesState {
  round: number;
  retry?: number;
  unreported: boolean;
  lines: DeliverableLine[];
  done: number;
  total: number;
  /** True when a reviewer approved over items the implementer reported undelivered. */
  gap: boolean;
  /** Slice ids the harness's visual check measures (B-506). */
  measured: number[];
}

/** The LATEST deliverables_report wins: a retried implementer turn re-files. */
export function buildDeliverables(events: DucklabEvent[]): DeliverablesState | null {
  let report: DucklabEvent | null = null;
  let gap = false;
  for (const e of events) {
    if (e.type === "deliverables_report") {
      report = e;
      gap = false;
    } else if (e.type === "deliverables_gap") {
      gap = true;
    }
  }
  if (!report) return null;
  const d = report.data ?? {};
  const texts = Array.isArray(d.deliverables) ? d.deliverables.map(String) : [];
  const total = Number(d.total ?? texts.length) || texts.length;
  const byId = new Map<number, { status: string; note?: string }>();
  if (Array.isArray(d.items)) {
    for (const it of d.items) {
      const id = Number(it?.id);
      if (id >= 1) byId.set(id, { status: String(it.status ?? ""), note: it.note ? String(it.note) : undefined });
    }
  }
  const measured = Array.isArray(d.visual) ? d.visual.map(Number).filter((id: number) => id >= 1) : [];
  const lines: DeliverableLine[] = [];
  for (let id = 1; id <= Math.max(total, texts.length); id++) {
    const r = byId.get(id);
    const status = (r && ["done", "partial", "not_done", "blocked"].includes(r.status)
      ? r.status
      : "unreported") as DeliverableLine["status"];
    const line: DeliverableLine = { id, text: texts[id - 1] ?? `deliverable ${id}`, status, note: r?.note };
    if (measured.includes(id)) line.measured = true;
    lines.push(line);
  }
  return {
    round: Number(d.round ?? 0),
    retry: d.retry != null ? Number(d.retry) : undefined,
    unreported: Boolean(d.unreported),
    lines,
    done: lines.filter((l) => l.status === "done").length,
    total: lines.length,
    gap,
    measured,
  };
}

/** Splits an implementer's reply into its prose and the deliverables report
 * object it ends with, so the lane can render the report as a checklist
 * instead of a JSON blob. Same tolerant walk as the engine's parser: the last
 * object containing "deliverables", brace-matched. */
export function splitDeliverablesReport(text: string): {
  prose: string;
  items: { id: number; status: string; note?: string }[];
} | null {
  const idx = text.lastIndexOf('"deliverables"');
  if (idx < 0) return null;
  const start = text.lastIndexOf("{", idx);
  if (start < 0) return null;
  let depth = 0;
  let end = -1;
  for (let i = start; i < text.length; i++) {
    const c = text[i];
    if (c === "{") depth++;
    else if (c === "}") {
      depth--;
      if (depth === 0) {
        end = i + 1;
        break;
      }
    }
  }
  if (end < 0) return null;
  let parsed: unknown;
  try {
    parsed = JSON.parse(text.slice(start, end));
  } catch {
    return null;
  }
  const raw = (parsed as { deliverables?: unknown })?.deliverables;
  if (!Array.isArray(raw)) return null;
  const items = raw
    .map((it) => ({
      id: Number((it as { id?: unknown })?.id),
      status: String((it as { status?: unknown })?.status ?? "").toLowerCase().replace(/[-\s]/g, "_"),
      note: (it as { note?: unknown })?.note ? String((it as { note?: unknown }).note) : undefined,
    }))
    .filter((it) => it.id >= 1 && ["done", "partial", "not_done", "blocked"].includes(it.status));
  if (items.length === 0) return null;
  // Drop the object and any code fence that wrapped it.
  let prose = text.slice(0, start) + text.slice(end);
  prose = prose.replace(/```(?:json)?\s*```/g, "").replace(/\n{3,}/g, "\n\n").trim();
  return { prose, items };
}

/** One check that made a final gate red, as the engine records it. */
export interface GateRedCause {
  check: string;
  summary: string;
}

/** A gate event read for red/green (B-510). The engine's final gate keeps the
 * command's real exit code in exit_code and the gate's own outcome in
 * effective_exit_code; older events carried only the latter, as exit_code
 * (or exit). A passing command under a red visual check must never read as
 * a pass, so green comes from the effective code and the `red` word. */
export interface GateRecord {
  green: boolean;
  /** The command's own exit code. */
  exitCode?: number;
  /** The kind of command gate ("tests", "build", …), when recorded. */
  commandGate?: string;
  redBy: GateRedCause[];
  /** Set when a check other than the command made the gate red. */
  summary?: string;
}

export function readGateRecord(d: Record<string, unknown>): GateRecord {
  const num = (v: unknown) => (typeof v === "number" ? v : undefined);
  const exitCode = num(d.exit_code) ?? num(d.exit);
  const effective = num(d.effective_exit_code) ?? exitCode;
  const redBy: GateRedCause[] = Array.isArray(d.red_by)
    ? d.red_by.flatMap((c) => {
        const r = c as Record<string, unknown> | null;
        return r && typeof r.check === "string" ? [{ check: r.check, summary: String(r.summary ?? r.check) }] : [];
      })
    : [];
  const green = effective === 0 && d.gate !== "red" && redBy.length === 0;
  const commandGate = typeof d.command_gate === "string" ? d.command_gate : undefined;
  const others = redBy.filter((c) => c.check !== "command");
  let summary: string | undefined;
  if (!green && others.length > 0) {
    const kind = commandGate ?? "command";
    const head = commandGate === "none" ? [] : [exitCode === 0 ? `${kind} passed` : `${kind} failed`];
    summary = [...head, ...others.map((c) => c.summary)].join("; ");
  }
  return { green, exitCode, commandGate, redBy, summary };
}

export interface GateState {
  gate: string;
  /** The command's own exit code. A gate can be red over a passing command
   * (B-510): the red is on redBy and the label, never inferred from this. */
  exitCode?: number;
  redBy: GateRedCause[];
  cmd?: string;
  output?: string;
  durationS?: number;
  role: StatusRole;
  label: string;
  /** True when nothing executable existed, so this can never read as success. */
  unverified: boolean;
}

export interface PendingHuman {
  kind: string;
  question?: string;
  questionId?: string;
  verdict?: string;
  /** The choices the question offered, in the asker's order. TI-36X T-005
   * (B-502): the card never showed them, so the person typed "Use option 2"
   * against a list only the CLI displayed. */
  options?: string[];
  /** The advisor's drafted answer, when one has landed — the human's role
   * becomes choosing, not researching. */
  advice?: string;
  advisor?: string;
  /** Advisor seat while its recommendation is still in flight. */
  advisorPending?: string;
  /** Why the run stopped, for pauses that carry a reason (budget, provider,
   * error). "waiting for you — error" without the error sent the person to
   * the record to learn what the event already said. */
  detail?: string;
}

/**
 * Groups a run's events into per-turn blocks.
 *
 * Tool calls collapse into their turn: a run that made forty fs_read calls
 * must still be skimmable, so the lane shows one line each rather than forty
 * message bubbles.
 */
/** Who did a recorded act, from the event's actor — the same words as the
 * engine's runlog.ActorPhrase. Empty/"human" is the person; "mcp:<client>" is
 * an operator, never the person (Codex on #165). */
export function actorPhrase(actor: string): string {
  const a = actor.trim();
  if (a === "" || a === "human") return "the person";
  if (a.startsWith("mcp:")) return `the MCP operator ${a}`;
  // B-530: the engine names an agent credential that did not say which agent
  // it is "agent" — including one that claimed to be "human".
  if (a === "agent") return "an agent";
  if (a.startsWith("agent:")) return `the agent ${a.slice("agent:".length)}`;
  return a;
}

/** What the lane says above a decision's words: the act as it ended — never
 * a finished "accept" for an attempt that was refused or never closed. */
export function decisionLabel(block: Pick<TurnBlock, "subject" | "author" | "decisionOutcome">): string {
  const who = block.author ?? "the person";
  const act = block.subject ?? "";
  switch (block.decisionOutcome?.outcome) {
    case "pending":
      return `${act} attempted — no outcome recorded · ${who}`;
    case "refused":
      return `${act} refused${block.decisionOutcome.error ? `: ${block.decisionOutcome.error}` : ""} · ${who}`;
    case "interrupted":
      return `${act} interrupted before it finished — nothing was decided · ${who}`;
    default:
      return `${act} · ${who}`;
  }
}

export function buildTurns(events: readonly DucklabEvent[]): TurnBlock[] {
  const blocks: TurnBlock[] = [];
  const byKey = new Map<string, TurnBlock>();
  // The turn most recently opened, used only for events that do not say which
  // turn they belong to.
  let last: TurnBlock | null = null;
  // Turns that have started and not yet ended.
  const open = new Set<TurnBlock>();
  // The harness gate currently executing, opened by gate_started. Kept out of
  // `last`: coordinate-less events must never land inside a gate turn.
  let openGate: TurnBlock | null = null;

  const keyFor = (round: number, turn: number) => `${round}:${turn}`;

  const isConfirmedCommitHandoff = (gate: TurnBlock, detail: Record<string, unknown>): boolean => {
    if (gate.gatePhase !== "commit") return false;
    for (const key of ["sha", "commit_sha", "committed_sha"]) {
      if (typeof detail[key] === "string" && detail[key]) return true;
    }
    // Some handoff events carry the sha only in their human-readable detail.
    return typeof detail.detail === "string" && /\b[0-9a-f]{7,40}\b/i.test(detail.detail);
  };

  /**
   * The turn an event belongs to.
   *
   * This used to be a single `current` pointer advanced by turn_start and
   * cleared by turn_end, which assumes turns happen one after another. A
   * tournament runs its contestants in parallel, so their events interleave:
   * the second turn_start replaced the first, everything after it landed in
   * the wrong lane, and the first contestant was left thinking forever above
   * an orphaned block holding its own words.
   *
   * Events that carry round and turn are routed by them. Older events that do
   * not fall back to the last opened turn, which is correct for every
   * sequential mode.
   */
  const blockFor = (d: Record<string, unknown>): TurnBlock | null => {
    if (d.round === undefined && d.turn === undefined) return last;
    return byKey.get(keyFor(Number(d.round ?? 1), Number(d.turn ?? 0))) ?? last;
  };

  for (const e of events) {
    const d = e.data ?? {};
    switch (e.type) {
      case "turn_start": {
        const round = Number(d.round ?? 1);
        const turn = Number(d.turn ?? 0);
        // The round boundary, said out loud. A council whose reviewer asked
        // for changes opens round 2 with the architect again — two adjacent
        // entries by the same actor that read as a duplicated turn until
        // the divider names the loop.
        const lastReal = [...blocks].reverse().find((b) => b.role !== "pause" && !b.key.startsWith("round:"));
        // Not in chats: there a "round" is just one exchange's coordinates,
        // and a divider between every reply would slice the conversation.
        if (round > 1 && String(d.role ?? "") !== "consultant" && lastReal && lastReal.round < round) {
          blocks.push({
            key: `round:${round}:${e.seq ?? blocks.length}`,
            round, turn: -1, role: "round", duckling: "",
            toolCalls: [], text: `round ${round}`, done: true, messageOnly: true,
          });
        }
        const coordinate = keyFor(round, turn);
        const previous = byKey.get(coordinate);
        // A resumed turn reuses its coordinates. Keep the interrupted block in
        // the transcript, and mark it so its durable checkpoint is readable as
        // context rather than as an unexplained incomplete answer.
        if (previous?.checkpointNotes) previous.resumed = true;
        // Structure repair also reuses coordinates, but it is a new model
        // reply. The engine's missing turn_end made every repair look parallel
        // and all live deltas painted onto the first draft. Close the prior
        // visual block and transfer the one live stream to its replacement.
        if (previous) {
          previous.done = true;
          previous.streamKey = undefined;
          open.delete(previous);
        }
        const key = previous ? `${coordinate}:restart:${e.seq ?? blocks.length}` : coordinate;
        const repairAttempt = Number(d.repair_attempt ?? 0);
        const repairMax = Number(d.repair_max ?? 0);
        const repairSections = Array.isArray(d.repair_sections) ? d.repair_sections.map(String) : [];
		const repairStagnant = Number(d.repair_stagnant_attempts ?? 0);
		const repairStagnationLimit = Number(d.repair_stagnation_limit ?? 0);
		const repairBest = Number(d.repair_best_problem_count ?? 0);
        const repairSubject = repairAttempt > 0
          ? `structure repair ${repairAttempt}/${repairMax || "?"}${repairSections.length ? ` · ${repairSections.join(", ")}` : ""}${repairStagnationLimit ? ` · no-best-progress ${repairStagnant}/${repairStagnationLimit}` : ""}${repairBest ? ` · best ${repairBest}` : ""}`
          : undefined;
        const block: TurnBlock = {
          key,
          streamKey: coordinate,
          round,
          turn,
          role: String(d.role ?? ""),
          duckling: String(d.duckling ?? ""),
          subject: repairSubject ?? subjectOf(d),
          toolCalls: [],
          text: "",
          done: false,
        };
        byKey.set(coordinate, block);
        last = block;
        blocks.push(block);
        // Anything already open overlaps this one, and this one overlaps them.
        if (open.size > 0) {
          block.concurrent = true;
          for (const o of open) o.concurrent = true;
        }
        open.add(block);
        break;
      }
      case "turn_images": {
        const b = blockFor(d);
        if (b) {
          const shown = Array.isArray(d.images)
            ? d.images.map((im: { id?: unknown; kind?: unknown }) =>
                im?.kind === "reference" ? String(im.id ?? "") : `${String(im?.kind ?? "image")} ${String(im?.id ?? "")}`.trim())
            : [];
          const notes = Array.isArray(d.notes) ? d.notes.map(String) : [];
          b.images = { canSee: d.can_see === true, shown, notes };
        }
        break;
      }
      case "turn_interrupted": {
        const b = blockFor(d);
        const notes = typeof d.notes === "string" ? d.notes : "";
        if (b) {
          b.incomplete = true;
          if (notes) b.checkpointNotes = notes;
        }
        break;
      }
      case "turn_end": {
        const b = blockFor(d);
        if (b) {
          b.done = true;
          if (d.incomplete === true) b.incomplete = true;
        }
        open.delete(b ?? ({} as TurnBlock));
        break;
      }
      case "decision": {
        // B-524: what a decider said with accept, reject, abort or resume.
        // Shown as a record, attributed — it never changed what was decided.
        // It is written before the door acts, so it is an attempt until its
        // outcome arrives (second review of #177).
        const reason = String(d.reason ?? "");
        if (reason) {
          blocks.push({
            key: `decision:${e.seq ?? blocks.length}`,
            round: 0, turn: -1, role: "decision", duckling: "", toolCalls: [],
            text: reason, done: true, messageOnly: true,
            subject: String(d.action ?? ""), author: actorPhrase(String(d.actor ?? "")),
            decisionOutcome: { outcome: "pending" },
          });
        }
        break;
      }
      case "decision_outcome": {
        // Closes the newest still-pending attempt of the same action. An
        // accept refused after its words were recorded (the clean-checkout
        // gate replay) read as a finished "accept · …" over a run still at
        // its gate.
        const action = String(d.action ?? "");
        for (let i = blocks.length - 1; i >= 0; i--) {
          const b = blocks[i]!;
          if (b.role === "decision" && b.subject === action && b.decisionOutcome?.outcome === "pending") {
            // B-529: abort or shutdown stopping the door's work is not a
            // refusal — nothing judged the decision; it was never made.
            b.decisionOutcome = d.outcome === "taken"
              ? { outcome: "taken" }
              : d.outcome === "interrupted"
                ? { outcome: "interrupted", error: String(d.error ?? "") }
                : { outcome: "refused", error: String(d.error ?? "") };
            break;
          }
        }
        break;
      }
      case "human": {
        if (d.action === "reject") {
          // A reject's words now arrive as their own attributed "decision"
          // event; this event carries an actor and is not shown twice. One
          // recorded before that has no actor: an MCP reject then folded
          // "mcp:<client>: " into the reason, so it must not be credited to
          // the person (review of #177) — it is shown unattributed.
          if (d.actor === undefined && String(d.reason ?? "")) {
            blocks.push({
              key: `decision:${e.seq ?? blocks.length}`,
              round: 0, turn: -1, role: "decision", duckling: "", toolCalls: [],
              text: String(d.reason), done: true, messageOnly: true,
              subject: "reject", author: "unattributed (recorded before decisions named their actor)",
            });
          }
          break;
        }
        // Answers are human events for replay compatibility, but automated
        // answers carry their recorded author and must never borrow the human
        // avatar without that attribution.
        if (d.action === "answer") {
          blocks.push({
            key: `human:${e.seq ?? blocks.length}`,
            round: Number(d.round ?? 1), turn: Number(d.turn ?? 0), role: "human", duckling: "",
            toolCalls: [], text: String(d.answer ?? ""), done: true, messageOnly: true,
            subject: d.question ? String(d.question) : undefined,
            author: d.author ? String(d.author) : undefined,
          });
        }
        break;
      }
      case "message": {
        // What the model said. Nothing filled `text` before, so every lane
        // rendered a participant header above an empty bubble even when the
        // engine had the content.
        const content = String(d.content ?? "");
        const verdict = d.verdict ? String(d.verdict) : undefined;
        const findings = Array.isArray(d.findings) ? (d.findings as Finding[]) : undefined;
        const b = blockFor(d);
        // Only a block of the SAME role may absorb the message. A chat's
        // human messages carry no coordinates, so the fallback handed them
        // to the last open turn — and the human's next question OVERWROTE
        // the consultant's recorded reply in the lane. A role mismatch means
        // this message is its own bubble, in event order.
        const role = String(d.role ?? "");
        if (b && (role === "" || b.role === role)) {
          b.text = content;
          b.verdict = verdict;
          b.findings = findings;
          if (typeof d.reasoning === "string" && d.reasoning) b.reasoning = d.reasoning;
        } else {
          // A message with no turn of its own still belongs in the lane
          // rather than being dropped on the floor. Its key is synthetic and
          // unique: reusing round:turn coordinates collided with a real
          // turn's key, and the delta stores served that turn's thinking to
          // both blocks.
          blocks.push({
            key: `msg:${e.seq ?? blocks.length}`,
            round: Number(d.round ?? 1),
            turn: Number(d.turn ?? 0),
            role,
            duckling: String(d.duckling ?? ""),
            toolCalls: [],
            text: content,
            done: true,
            messageOnly: true,
            verdict,
            findings,
          });
        }
        break;
      }
      case "consultant_switched": {
        // B-513: where the conversation changed hands, said in the lane, so a
        // reader knows why the next reply wears another duckling's name.
        blocks.push({
          key: `switch:${e.seq ?? blocks.length}`,
          round: 0, turn: -1, role: "switch", duckling: String(d.to ?? ""),
          toolCalls: [], done: true, messageOnly: true,
          text: `consultant switched from ${String(d.from ?? "?")} to ${String(d.to ?? "?")}`,
          author: actorPhrase(typeof d.actor === "string" ? d.actor : ""),
        });
        break;
      }
      case "deliverables_gap": {
        // Belongs to the reviewer's verdict of that round, not to a rail
        // card: an unreviewed progress report must not read as a result.
        const round = Number(d.round ?? 0);
        const ids = Array.isArray(d.undelivered) ? d.undelivered.map(Number) : [];
        const figures = (d.visual_figures ?? {}) as Record<string, unknown>;
        const visual = Array.isArray(d.visual)
          ? d.visual.map((id: unknown) => ({ id: Number(id), figure: String(figures[String(id)] ?? "") }))
          : [];
        for (let i = blocks.length - 1; i >= 0; i--) {
          const rb = blocks[i]!;
          if (rb.role === "reviewer" && (round === 0 || rb.round === round)) {
            rb.deliverablesGap = ids;
            if (visual.length > 0) rb.visualGap = visual;
            break;
          }
        }
        break;
      }
      case "visual_observation": {
        // B-516: belongs to the reviewer's verdict of that round, like
        // deliverables_gap — it is emitted before the verdict is recorded.
        const round = Number(d.round ?? 0);
        const raw = Array.isArray(d.observations) ? d.observations : [];
        const findings: VisualObservation[] = raw
          .filter((o: unknown) => o && typeof o === "object" && (o as { finding?: unknown }).finding)
          .map((o: { finding: Finding; basis?: unknown }) => ({ finding: o.finding, basis: String(o.basis ?? "") }));
        for (let i = blocks.length - 1; i >= 0; i--) {
          const rb = blocks[i]!;
          if (rb.role === "reviewer" && (round === 0 || rb.round === round)) {
            rb.visualObservations = {
              findings,
              originalVerdict: String(d.original_verdict ?? ""),
              effectiveVerdict: String(d.effective_verdict ?? ""),
            };
            break;
          }
        }
        break;
      }
      case "visual_verdict_override": {
        const round = Number(d.round ?? 0);
        for (let i = blocks.length - 1; i >= 0; i--) {
          const rb = blocks[i]!;
          if (rb.role === "reviewer" && (round === 0 || rb.round === round)) {
            rb.visualOverride = {
              originalVerdict: String(d.original_verdict ?? ""),
              effectiveVerdict: String(d.effective_verdict ?? ""),
              reason: String(d.reason ?? ""),
            };
            break;
          }
        }
        break;
      }
      case "tool_call_started": {
        const b = blockFor(d);
        if (b) b.pendingTool = { tool: String(d.tool ?? "?"), target: toolTarget(d) };
        break;
      }
      case "tool_call": {
        const b0 = blockFor(d);
        if (b0) b0.pendingTool = undefined;
        blockFor(d)?.toolCalls.push({
          seq: e.seq ?? 0,
          tool: String(d.tool ?? "?"),
          ok: d.ok !== false,
          ms: typeof d.ms === "number" ? d.ms : undefined,
          target: toolTarget(d),
          // A failed call's result says WHY — "search text not found",
          // "path is not a test file" — and it was recorded and never shown:
          // the ✕ expanded to nothing.
          detail: d.ok === false ? String(d.result ?? "") || undefined : undefined,
          advice:
            d.tool === "ask_advisor" && d.ok !== false
              ? String(d.result ?? "").replace(/^advisor:\s*/, "") || undefined
              : undefined,
        });
        break;
      }
      case "human_needed": {
        // Only harness pauses that break the conversation's flow get a
        // divider; a question pauses in place and renders as its own input.
        const kind = String(d.kind ?? "");
        if (kind === "budget" || kind === "error" || kind === "provider" || kind === "engine_restart") {
          blocks.push({
            key: `pause:${e.seq ?? blocks.length}`,
            round: Number(d.round ?? 0),
            turn: -1,
            role: "pause",
            duckling: "",
            toolCalls: [],
            text: "",
            done: true,
            messageOnly: true,
            pause: { reason: String(d.detail ?? kind), resumed: false },
          });
        }
        break;
      }
      case "checkpoint": {
        if (String(d.reason ?? "") === "resume") {
          const note = typeof d.note === "string" ? d.note : "";
          let shown = false;
          for (let i = blocks.length - 1; i >= 0; i--) {
            const pb = blocks[i]!;
            if (pb.role === "pause") {
              if (pb.pause) {
                pb.pause.resumed = true;
                // What the person told the run as it resumed (B-493).
                if (note) {
                  pb.pause.note = note;
                  shown = true;
                }
              }
              break;
            }
            if (pb.role !== "pause" && !pb.messageOnly) break;
          }
          // A pause with no divider of its own (a question, a shutdown)
          // still resumed with these words; they must not vanish from the
          // lane (B-524).
          if (note && !shown) {
            blocks.push({
              key: `decision:${e.seq ?? blocks.length}`,
              round: 0, turn: -1, role: "decision", duckling: "", toolCalls: [],
              text: note, done: true, messageOnly: true,
              subject: "resume note", author: actorPhrase(String(d.actor ?? "")),
            });
          }
        }
        break;
      }
      case "references_loaded": {
        const files = Array.isArray(d.files) ? d.files : [];
        const total = files.reduce((n: number, f) => n + Number((f as Record<string, unknown>).chars ?? 0), 0);
        const mode = String(d.mode ?? "inline");
        // B-520: say which references the person marked as what to build.
        const scope = files.filter((f) => (f as Record<string, unknown>).role === "scope").length;
        blocks.push({
          key: `refs:${e.seq ?? blocks.length}`,
          round: 0,
          turn: -1,
          role: "refs",
          duckling: "",
          toolCalls: [],
          text:
            `${files.length} reference document${files.length === 1 ? "" : "s"} · ${total.toLocaleString()} chars — ` +
            (mode === "digest"
              ? "digest mode: summaries in the prompt, full text via ref_read"
              : "full text in the prompt") +
            (scope > 0 ? ` · ${scope} marked scope (what to build)` : ""),
          done: true,
          messageOnly: true,
        });
        // B-519: a reference the model could not read (a docx, a scanned
        // PDF) reached it only as a notice. Said here, in the lane, where the
        // person watches the run start — not only in the prompt.
        const unreadable = Array.isArray(d.unreadable) ? (d.unreadable as Record<string, unknown>[]) : [];
        unreadable.forEach((u, i) => {
          blocks.push({
            key: `refs-unreadable:${e.seq ?? blocks.length}:${i}`,
            round: 0,
            turn: -1,
            role: "refs-warning",
            duckling: "",
            toolCalls: [],
            text: String(u.notice ?? `${String(u.path ?? "a reference")}: unreadable binary reference`),
            done: true,
            messageOnly: true,
          });
        });
        break;
      }
      case "reference_digested": {
        const path = String(d.path ?? "");
        const base = path.split("/").pop() ?? path;
        blocks.push({
          key: `refdigest:${e.seq ?? blocks.length}`,
          round: 0,
          turn: -1,
          role: "refs",
          duckling: "",
          toolCalls: [],
          text: `digested ${base} (${Number(d.chars ?? 0).toLocaleString()} → ${Number(d.digest_chars ?? 0).toLocaleString()} chars${d.cached ? ", cached" : ""})`,
          done: true,
          messageOnly: true,
        });
        break;
      }
      case "gate_started": {
        // A new gate phase supersedes an earlier open gate block. Superseding
        // is not itself a successful verdict: in particular, committing may
        // have aborted after its announcement. Only a handoff that identifies
        // the committed object earns a green check for that phase.
        if (openGate && !openGate.done) {
          openGate.done = true;
          openGate.gate = isConfirmedCommitHandoff(openGate, d) ? "green" : "done";
        }
        const round = Number(d.round ?? 1);
        const block: TurnBlock = {
          key: `gate:${round}:${e.seq ?? blocks.length}`,
          round,
          turn: -1,
          role: "gate",
          duckling: "gate",
          toolCalls: [],
          // A test-first's baseline suite takes minutes before any model
          // speaks; the announcement's own words are what stands between
          // "working" and "hung".
          text: d.detail ? String(d.detail) : "",
          // The phase named by the moment it measures, not by harness
          // vocabulary: "accept" says who ordered the suite, "after commit ·
          // clean checkout" says what world it ran in.
          subject: d.phase ? gatePhaseLabel(String(d.phase)) : undefined,
          gatePhase: d.phase ? String(d.phase) : undefined,
          done: false,
          messageOnly: true,
          gate: "running",
        };
        blocks.push(block);
        openGate = block;
        break;
      }
      case "gate": {
        // The service puts phase on gate_started, not on the final completion.
        // Correlate that completion with its open final announcement; round_gate
        // has its own event type and must never settle this card.
        if (openGate && !openGate.done && (openGate.gatePhase === "final" || String(d.phase ?? "") === openGate.gatePhase)) {
          const record = readGateRecord(d);
          openGate.done = true;
          openGate.gate = record.green ? "green" : "red";
          openGate.gateExitCode = record.exitCode;
          openGate.gateSummary = record.summary;
          openGate.gateCommand = typeof d.command === "string" ? d.command : typeof d.cmd === "string" ? d.cmd : undefined;
          openGate.gateOutput = typeof d.output === "string" ? d.output : undefined;
          openGate.gateDurationS = typeof d.duration_s === "number" ? d.duration_s : undefined;
          openGate = null;
        }
        break;
      }
      case "gate_reproduced": {
        // A clean-checkout reproduction is the terminal verdict for every
        // accept step it follows: commit and reproduction are separately
        // announced, but neither must remain live in a replayed transcript.
        for (const gate of blocks) {
          if (gate.role === "gate" && gate.gatePhase === "accept" && !gate.done) {
            gate.done = true;
            gate.gate = d.green === false ? "red" : "green";
          }
          // Reproduction is the later confirmation that the preceding commit
          // really landed and was testable. It may upgrade the commit's
          // previously neutral superseded state, but not before that evidence.
          if (gate.role === "gate" && gate.gatePhase === "commit" && gate.done && gate.gate === "done" && d.green !== false) {
            gate.gate = "green";
          }
        }
        openGate = null;
        break;
      }
      case "accept_settled": {
        // B-529: an interrupted accept produced no reproduction, so no
        // gate_reproduced closes its announced replay. Close it as what it
        // was — stopped, not red — so the lane neither spins forever nor
        // shows a failed gate that nobody ran to the end.
        if (d.outcome === "interrupted") {
          for (const gate of blocks) {
            if (gate.role === "gate" && gate.gatePhase === "accept" && !gate.done) {
              gate.done = true;
              gate.gate = "interrupted";
            }
          }
          openGate = null;
        }
        break;
      }
      case "round_gate": {
        // Closes the announced gate turn; runs recorded before gate_started
        // existed still get their gate in the lane, already settled.
        const result = String(d.result ?? "");
        if (openGate && !openGate.done) {
          openGate.done = true;
          openGate.gate = result;
        } else {
          blocks.push({
            key: `gate:${Number(d.round ?? 1)}:${e.seq ?? blocks.length}`,
            round: Number(d.round ?? 1),
            turn: -1,
            role: "gate",
            duckling: "gate",
            toolCalls: [],
            text: "",
            done: true,
            messageOnly: true,
            gate: result,
          });
        }
        openGate = null;
        break;
      }
      case "provider_retry": {
        // Provider weather, in the lane where the silence was: "retrying
        // (2): provider sent nothing for 2m0s" is what stops a person from
        // aborting healthy work. Rendered as a failed tool line — it is an
        // action the turn took, with a reason worth expanding.
        blockFor(d)?.toolCalls.push({
          seq: e.seq ?? 0,
          tool: `provider retry (${Number(d.attempt ?? 1)})`,
          ok: false,
          detail: String(d.error ?? ""),
        });
        break;
      }
      case "policy_violation": {
        blockFor(d)?.toolCalls.push({
          seq: e.seq ?? 0,
          tool: String(d.tool ?? "?"),
          ok: false,
          detail: String(d.detail ?? ""),
          violation: true,
        });
        break;
      }
    }
  }
  return blocks;
}

/** What a turn was working on, if the event says.
 *
 * A split runs its subtasks concurrently on the same duckling, so its lanes
 * read "pato-atom implementer" twice with nothing to tell them apart — which
 * is the question the screen should answer without anyone opening the run log.
 */
function subjectOf(d: Record<string, unknown>): string | undefined {
  if (typeof d.subtask === "string" && d.subtask) return d.subtask;
  if (typeof d.bug === "string" && d.bug) return d.bug;
  if (typeof d.contestant === "number") return `candidate ${d.contestant + 1}`;
  return undefined;
}

/**
 * Applies anonymisation to turn blocks for display.
 *
 * The UI must not reveal a mapping it happens to hold: I7 is a property of the
 * product, not only of the prompt. When a run is anonymised, the author's
 * duckling is replaced by a stable letter and the identity is dropped from the
 * block entirely, so a component cannot render it by accident.
 */
export function anonymiseTurns(blocks: readonly TurnBlock[], anonymise: boolean): TurnBlock[] {
  if (!anonymise) return blocks.map((b) => ({ ...b }));

  const labels = new Map<string, string>();
  return blocks.map((b) => {
    // Dividers and harness blocks are not contestants; handing them a
    // letter shifted everyone after them down the alphabet.
    if (!b.duckling) return { ...b };
    let label = labels.get(b.duckling);
    if (!label) {
      label = String.fromCharCode(65 + labels.size);
      labels.set(b.duckling, label);
    }
    return { ...b, duckling: "", label };
  });
}

/** One tick per tool call, in order — how a user spots "it read the same file
 * nine times" without reading the transcript. */
export function buildTimeline(events: readonly DucklabEvent[]): ToolCall[] {
  const out: ToolCall[] = [];
  for (const e of events) {
    const d = e.data ?? {};
    if (e.type === "tool_call") {
      out.push({
        seq: e.seq ?? 0,
        tool: String(d.tool ?? "?"),
        ok: d.ok !== false,
        ms: typeof d.ms === "number" ? d.ms : undefined,
        target: toolTarget(d),
      });
    } else if (e.type === "policy_violation") {
      out.push({ seq: e.seq ?? 0, tool: String(d.tool ?? "?"), ok: false, violation: true });
    }
  }
  return out;
}

/** Groups tools into families so the timeline can colour them. */
export function toolFamily(tool: string): "read" | "write" | "exec" | "vcs" | "other" {
  if (tool.startsWith("git_")) return "vcs";
  // Suffix rules, not name lists: artifact_read, bug_read, run_list and
  // whatever read surface arrives next classify themselves.
  if (tool.endsWith("_read") || tool.endsWith("_list") || tool === "fs_search") return "read";
  if (tool.startsWith("fs_write") || tool === "fs_patch" || tool === "fs_delete") return "write";
  if (tool === "shell" || tool === "verify_run" || tool === "skill_run") return "exec";
  return "other";
}

/**
 * Derives the gate card state.
 *
 * A `none` gate can never read as success (P3): nothing was executed, and the
 * label says so rather than showing a neutral tick a user would read as green.
 */
/** The words a gate phase wears in the lane. */
export function gatePhaseLabel(phase: string): string {
  switch (phase) {
    case "before":
      return "baseline";
    case "after":
      return "over the new test";
    case "final":
      return "the full gate — verdict";
    case "commit":
      return "committing accepted work";
    case "accept":
      return "after commit · clean checkout";
  }
  return `gate ${phase}`;
}

export function buildGate(events: readonly DucklabEvent[]): GateState | null {
  // The service names the phase on gate_started, while its final `gate` result
  // has exit_code/command/output/duration_s but no phase. Carry that identity
  // across the two events rather than letting a preceding round decide the rail.
  let latestFinal: DucklabEvent | null = null;
  let latestLegacy: DucklabEvent | null = null;
  let finalStarted = false;
  for (const e of events) {
    if (e.type === "gate_started" && e.data?.phase === "final") {
      finalStarted = true;
      continue;
    }
    if (e.type !== "gate") continue;
    if (e.data?.phase === "final" || finalStarted) {
      latestFinal = e;
      finalStarted = false;
    // Retain pre-split streams that never announced a phase. round_gate is
    // deliberately excluded because it has its own event type.
    } else {
      latestLegacy = e;
    }
  }
  const latest = latestFinal ?? (finalStarted ? null : latestLegacy);
  if (!latest) return null;

  const d = latest.data ?? {};
  const gate = String(d.gate ?? "tests");
  const record = readGateRecord(d);
  const exit = record.exitCode;
  const redBy = record.redBy;
  const cmd = typeof d.command === "string" ? d.command : typeof d.cmd === "string" ? d.cmd : undefined;
  const output = typeof d.output === "string" ? d.output : undefined;
  const durationS = typeof d.duration_s === "number" ? d.duration_s : undefined;
  const phase = d.phase ? String(d.phase) : "";

  if (gate === "none") {
    return {
      gate, exitCode: exit, redBy, cmd, output, durationS,
      role: "warning",
      label: "unverified — nothing executable to run",
      unverified: true,
    };
  }
  const green = record.green;
  // The baseline is not a verdict: "✓ tests passed" on a test-first's rail
  // read as a judgment of work that had not happened yet.
  const phaseWord = phase === "before" ? "baseline " : "";
  // The command's kind names it when recorded: "red failed" said nothing,
  // and a red visual check over passing tests is not "tests failed" (B-510).
  const kind = record.commandGate && record.commandGate !== "none" ? record.commandGate : gate;
  return {
    gate, exitCode: exit, redBy, cmd, output, durationS,
    role: green ? "good" : "critical",
    label: green ? `${phaseWord}${kind} passed` : record.summary ? `${phaseWord}${record.summary}` : `${phaseWord}${kind} failed`,
    unverified: false,
  };
}

/** The reviewer's standing objection, when its LAST word was not approval.
 *
 * The gate decides the verdict (I2) and the reviewer advises — so a pair can
 * end green with the reviewer still requesting changes, rounds exhausted.
 * That is a legitimate state and exactly what the human gate is for; what it
 * must not be is silent. T-028 ended "tests passed" over three consecutive
 * request-changes verdicts, and the person learned it only by reading the
 * whole transcript. */
/** The reviewer's last word, approval or not, with its findings. */
export function finalVerdict(
  turns: readonly TurnBlock[],
): { verdict: string; findings: Finding[] } | null {
  let last: TurnBlock | null = null;
  for (const t of turns) {
    if (t.verdict) last = t;
  }
  if (!last) return null;
  return { verdict: last.verdict!, findings: last.findings ?? [] };
}

export function reviewerDissent(
  turns: readonly TurnBlock[],
): { verdict: string; findings: number; notes: string[] } | null {
  let last: TurnBlock | null = null;
  for (const t of turns) {
    if (t.verdict) last = t;
  }
  if (!last) return null;
  const v = last.verdict!.toLowerCase().replace(/_/g, "-");
  if (v === "approve" || v === "approved") return null;
  // The findings as sentences, ready to ride a follow-up run's note.
  const notes = (last.findings ?? []).map((f) => {
    let s = f.issue;
    if (f.file && f.file !== "*") s += ` (${f.file}${f.line ? `:${f.line}` : ""})`;
    if (f.invariant) s += ` [invariant: ${f.invariant}]`;
    if (f.fix) s += ` — fix: ${f.fix}`;
    return s;
  });
  return { verdict: last.verdict!, findings: notes.length, notes };
}

/** The bug ids this run's findings were already filed under, from the
 * record. The button knew only about clicks made in this mount, so a filed
 * run re-visited offered to file again — and the engine's refusal, not the
 * record, was what saved the person from believing it. */
export function findingsFiled(events: readonly DucklabEvent[]): string[] | null {
  for (const e of events) {
    if (e.type === "findings_filed") {
      const bugs = e.data?.bugs;
      if (Array.isArray(bugs)) return bugs.map((b) => String(b));
      return [];
    }
  }
  return null;
}

/** The chained build this test run started, from the record. */
export function chainedBuildId(events: readonly DucklabEvent[]): string {
  for (const e of events) {
    if (e.type === "tdd_build_started" && e.data?.run) return String(e.data.run);
  }
  return "";
}

/** A question's offered options, untouched: the engine records the chosen
 * option's exact text, and its position is what "option 2" means, so no
 * trimming or de-duplicating here. */
export function questionOptions(value: unknown): string[] | undefined {
  if (!Array.isArray(value)) return undefined;
  const options = value.filter((item): item is string => typeof item === "string");
  return options.length > 0 ? options : undefined;
}

/** The pending human interaction, if the run is waiting on one. */
export function buildPending(events: readonly DucklabEvent[]): PendingHuman | null {
  let latest: DucklabEvent | null = null;
  const adviceByQuestion = new Map<string, DucklabEvent>();
  const adviceStartedByQuestion = new Map<string, DucklabEvent>();
  for (const e of events) {
    if (e.type === "human_needed") {
      latest = e;
      adviceByQuestion.clear();
      adviceStartedByQuestion.clear();
    }
    if (e.type === "advice_started") {
      const id = String(e.data?.question_id ?? "");
      if (id) adviceStartedByQuestion.set(id, e);
    }
    if (e.type === "advice" || e.type === "advice_failed") {
      const id = String(e.data?.question_id ?? "");
      if (id) adviceByQuestion.set(id, e);
    }
    // A human action clears the wait — and so does a checkpoint: resume
    // appends one, and a budget pause that was lifted and resumed went on
    // saying "waiting for you" over a run that was already working again.
    if (e.type === "human" || e.type === "run_end" || e.type === "checkpoint") {
      latest = null;
      adviceByQuestion.clear();
      adviceStartedByQuestion.clear();
    }
  }
  if (!latest) return null;
  const d = latest.data ?? {};
  const questionId = String(d.question_id ?? "");
  const advice = adviceByQuestion.get(questionId) ?? null;
  const adviceStarted = adviceStartedByQuestion.get(questionId) ?? null;
  const a = advice?.data ?? {};
  const started = adviceStarted?.data ?? {};
  const adviceMatches = advice !== null;
  const startedMatches = adviceStarted !== null;
  const question = String(d.kind ?? "") === "question";
  const failed = adviceMatches && advice?.type === "advice_failed";
  return {
    kind: String(d.kind ?? "gate"),
    question: d.question ? String(d.question) : undefined,
    questionId: d.question_id ? String(d.question_id) : undefined,
    verdict: d.verdict ? String(d.verdict) : undefined,
    options: questionOptions(d.options),
    detail: failed && (a.cause || a.error) ? String(a.cause ?? a.error) : d.detail ? String(d.detail) : undefined,
    advice: adviceMatches && !failed && a.answer ? String(a.answer) : undefined,
    advisor: adviceMatches && a.advisor ? String(a.advisor) : d.advisor ? String(d.advisor) : undefined,
    advisorPending: question && startedMatches && !adviceMatches && started.advisor ? String(started.advisor) : undefined,
  };
}

export interface DiffFile {
  path: string;
  hunks: string[];
  /** True for files a project would recognise as tests. */
  isTest: boolean;
}

const TEST_PATTERNS = [/_test\.go$/, /^test_.*\.py$/, /\.test\.(ts|tsx|js|jsx)$/, /(^|\/)tests?\//];

export function isTestPath(path: string): boolean {
  return TEST_PATTERNS.some((re) => re.test(path));
}

/**
 * Splits a unified diff into files.
 *
 * Test files are flagged so the Diff tab can pin them to the top under the
 * "this change edits tests" banner (05 §5.3) — a change to the thing that
 * decides pass/fail must never be buried halfway down a diff.
 */
export function parseDiff(diff: string): DiffFile[] {
  const files: DiffFile[] = [];
  let current: DiffFile | null = null;
  let hunk: string[] = [];

  const flushHunk = () => {
    if (current && hunk.length) {
      current.hunks.push(hunk.join("\n"));
      hunk = [];
    }
  };

  for (const line of diff.split("\n")) {
    if (line.startsWith("+++ ")) {
      flushHunk();
      const path = line.slice(4).replace(/^b\//, "").trim();
      current = { path, hunks: [], isTest: isTestPath(path) };
      files.push(current);
    } else if (line.startsWith("@@")) {
      flushHunk();
      if (!current) {
        // A diff of two documents rather than two trees — what a stage's
        // proposal carries — has no file header at all. Without this the
        // hunks belonged to no file, parseDiff returned nothing, and the
        // Cycle view reported "No changes yet." over a whole draft.
        current = { path: "", hunks: [], isTest: false };
        files.push(current);
      }
      hunk.push(line);
    } else if (current && (hunk.length || line.startsWith("---"))) {
      if (!line.startsWith("---")) hunk.push(line);
    }
  }
  flushHunk();
  return files;
}

/** Test files first, so an edit to the gate is the first thing seen. */
export function orderDiffFiles(files: readonly DiffFile[]): DiffFile[] {
  return [...files].sort((a, b) => Number(b.isTest) - Number(a.isTest));
}

export function touchesTests(files: readonly DiffFile[]): boolean {
  return files.some((f) => f.isTest);
}

/** What to call a run in a list.
 *
 * Rows used to be labelled with task_id alone, which is empty for the artifact
 * stages — intake, spec and plan carry no task. Those rows rendered an anchor
 * with no text: invisible, unclickable, and the only runs that ever pause at a
 * human gate. */
export function runLabel(run: {
  roster?: Record<string, string>;
  task_id?: string;
  stage?: string;
  subject?: string;
  id: string;
}): string {
  // The stage ALWAYS shows. A test run and a build run of the same task both
  // read "T-083", and the person who launched a TDD chain could not tell
  // which phase they were looking at — nor notice when a relaunch quietly
  // became build-only.
  const stage = run.stage || "";
  if (stage === "chat" && run.roster?.coordinator) return `Coordinator · ${run.roster.coordinator}`;
  if (run.task_id) return stage ? `${stage} · ${run.task_id}` : run.task_id;
  // A taskless run may still have a subject — the bug a triage read. Every
  // triage row said "triage" and telling two apart meant opening both.
  if (run.subject) return stage ? `${stage} · ${run.subject}` : run.subject;
  return stage || run.id;
}

/** A report the triager could not classify, and why. */
export type TriageFailure = { bug: string; error: string };

/**
 * Reports the triage could not classify.
 *
 * One bad bug does not poison the others — the batch carries on and the failure
 * is written down. But nothing rendered it, so a run that triaged two of three
 * looked exactly like one that triaged two, and the third stayed open with no
 * explanation anywhere a person would look.
 */
export function buildTriageFailures(events: readonly DucklabEvent[]): TriageFailure[] {
  const byBug = new Map<string, TriageFailure>();
  for (const e of events) {
    if (!e || e.type !== "triage_failed") continue;
    const d = (e.data ?? {}) as Record<string, unknown>;
    const bug = String(d.bug ?? "");
    if (!bug) continue;
    byBug.set(bug, { bug, error: String(d.error ?? "no reason recorded") });
  }
  return [...byBug.values()];
}

/** One bug's proposed classification, as the triager returned it. */
export type TriageProposal = {
  bug: string;
  severity?: string;
  component?: string;
  reason?: string;
  task_title?: string;
  suspected_files?: string[];
  duplicate_of?: string;
  reproducible?: boolean;
  /** The split promote would turn into tasks. */
  proposal?: { title: string; acceptance?: string[]; owns?: string[] }[];
  /** Promote's refusal of that split, checked before the gate (B-523). The
   * B-014 gate passed a split promote then refused three times. */
  promote_blocker?: string;
  /** What to do about it, in words a person can act on. */
  promote_fix?: string;
  /** Who repaired a refused split before the gate, and how. */
  proposal_repair?: string;
};

/**
 * What a triage run is asking to be accepted.
 *
 * The proposals were written to the event stream in full — severity, reason,
 * suspected files — and nothing rendered them. The run paused at its human gate
 * offering Accept and Reject with the thing being decided nowhere on screen.
 *
 * The last proposal for a bug wins: a re-run triages the same bug again, and
 * the newer answer is the one on the table.
 */
export function buildTriage(events: readonly DucklabEvent[]): TriageProposal[] {
  const byBug = new Map<string, TriageProposal>();
  for (const e of events) {
    if (!e || e.type !== "triage") continue;
    const d = (e.data ?? {}) as Record<string, unknown>;
    const bug = String(d.bug ?? "");
    if (!bug) continue;
    byBug.set(bug, { ...(d as unknown as TriageProposal), bug });
  }
  return [...byBug.values()];
}

/** A contract turn's answer, said the way a person would say it.
 *
 * The advisor, the judge and the triager answer in JSON — that is the
 * contract — and the lane rendered the blob: a folded advisor turn read
 * `{"action":"note","note":"Stop assuming…"}` where a human would write
 * "note — Stop assuming…". The engine has already parsed these; the view
 * re-parses only to display, and anything that does not parse stays as the
 * text it was. */
export type HumanisedContract = {
  /** One or two words for the header chip: "note", "stop", "chose A". */
  label: string;
  /** The chip's tone. */
  tone: "good" | "warning" | "serious" | "muted";
  /** The prose a person actually wants to read. */
  body: string;
};

function contractObject(text: string): Record<string, unknown> | null {
  const trimmed = text.trim();
  const start = trimmed.indexOf("{");
  const end = trimmed.lastIndexOf("}");
  if (start < 0 || end <= start) return null;
  try {
    const parsed: unknown = JSON.parse(trimmed.slice(start, end + 1));
    if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) return parsed as Record<string, unknown>;
  } catch {
    return null;
  }
  return null;
}

export function humaniseContract(role: string, text: string | undefined): HumanisedContract | null {
  if (!text) return null;
  const o = contractObject(text);
  if (!o) return null;
  if (role === "advisor" && typeof o.action === "string") {
    const note = typeof o.note === "string" ? o.note : "";
    if (o.action === "none") return { label: "no concerns", tone: "muted", body: note };
    if (o.action === "note") return { label: "note — back to work", tone: "warning", body: note };
    if (o.action === "stop") return { label: "stop", tone: "serious", body: note };
    return null;
  }
  if (role === "judge" && typeof o.choice === "string") {
    return { label: `chose ${o.choice}`, tone: "good", body: typeof o.reason === "string" ? o.reason : "" };
  }
  if (role === "triager" && typeof o.severity === "string") {
    const parts = [o.severity as string];
    parts.push(o.duplicate_of ? `duplicate of ${String(o.duplicate_of)}` : "not a duplicate");
    if (typeof o.component === "string" && o.component) parts.push(o.component);
    return { label: parts[0]!, tone: "muted", body: `${parts.slice(1).join(" · ")}${typeof o.reason === "string" && o.reason ? ` — ${o.reason}` : ""}` };
  }
  return null;
}

/** The document a stage run's decision is about, in words: the engine's
 * pending_data.artifact when present (an intake run's document is the
 * requirements, not "the intake"), else derived from the stage for runs that
 * predate it. Review of #132: "the project's first intake". */
export function documentLabel(stage: string, artifact?: unknown): string {
  const kind = typeof artifact === "string" && artifact ? artifact : stage === "intake" ? "requirements" : stage;
  return kind === "requirements" ? "requirements document" : kind;
}
