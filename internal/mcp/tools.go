package mcp

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"mime"
	"os"
	"path/filepath"
	"strings"
)

// toolList declares the operator surface. Every description tells the model
// how ducklab thinks, because the operator that reads `next` and reasons from
// results is the operator the contract was built for.
func toolList() []map[string]interface{} {
	obj := func(props map[string]interface{}, required ...string) map[string]interface{} {
		schema := map[string]interface{}{"type": "object", "properties": props}
		if len(required) > 0 {
			schema["required"] = required
		}
		return schema
	}
	str := func(desc string) map[string]interface{} {
		return map[string]interface{}{"type": "string", "description": desc}
	}
	return []map[string]interface{}{
		{
			"name":        "config_doctor",
			"description": "Read deterministic configuration findings; this never changes the project.",
			"inputSchema": obj(map[string]interface{}{"project_id": str("the project id")}, "project_id"),
		},
		{
			"name":        "roster",
			"description": "Read or edit canonical roster seats. get resolves provenance; set replaces ordered ducklings; unpin restores Global inheritance. With scope project and role \"default\" (no mode), set seats ONE duckling in every role the project does not pin and unpin clears it.",
			"inputSchema": obj(map[string]interface{}{"action": str("get | set | unpin"), "scope": str("global | project"), "project_id": str("project id"), "mode": str("mode"), "role": str("role, or \"default\" for the project's one model"), "ducklings": map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}}}, "action", "scope"),
		},
		{
			"name": "duckling",
			"description": "List, add, or test model ducklings without exposing provider secrets. " +
				"Use list to see configured providers and models; add creates a duckling and immediately tests its real capabilities; test re-probes an existing duckling. " +
				"A provider key must already be present in the engine environment.",
			"inputSchema": obj(map[string]interface{}{
				"action":   str("list | add | test"),
				"id":       str("duckling id; required for add and test"),
				"provider": str("configured provider id; required for add"),
				"model":    str("provider model id; required for add"),
				"vision":   map[string]interface{}{"type": "boolean", "description": "optional capability override; omit to detect from the provider catalog and probe"},
			}, "action"),
		},
		{
			"name": "status",
			"description": "What needs a decision and what is running, across every project. " +
				"Start here. Each pending run carries `next`: the ONLY actions you may take on it. " +
				"Each project carries `next_steps` — the engine's own guidance, the same the desktop's " +
				"rail shows. When the human asks what to do, answer FROM next_steps: it already knows " +
				"that a triaged bug wants promoting and which task is buildable.",
			"inputSchema": obj(map[string]interface{}{}),
		},
		{
			"name": "run_get",
			"description": "One run's full result: status, verdict, failure, spend, the diff it " +
				"produced, and `next` — the legal actions. The verdict is the gate's, not yours " +
				"and not negotiable; your decision is whether to accept the work.",
			"inputSchema": obj(map[string]interface{}{"run_id": str("the run id, r-...")}, "run_id"),
		},
		{
			"name":        "file_findings",
			"description": "File the run's final structured reviewer findings as bugs, exactly like the desktop action. Bugs retain review provenance and are attributed to this MCP operator.",
			"inputSchema": obj(map[string]interface{}{"run_id": str("the completed run id, r-...")}, "run_id"),
		},
		{
			"name": "decide",
			"description": "Decide a run waiting at its gate. `action` must come from the run's " +
				"`next` list. `reason` is required and recorded — you are deciding as yourself, " +
				"and the record will say so. The reason never changes what you decide: accept takes " +
				"the proposal exactly as shown. Only request_changes acts on your words — its reason " +
				"IS the change sent to the next draft. To change a triage proposal, accept the triage, " +
				"then edit the bug's proposal with bug_edit before bug_promote. " +
				"An accept that reproduces a long gate may answer in_progress: it is still running, not failed — " +
				"do not retry; read run_get's accept_in_progress and last_accept for its outcome.",
			"inputSchema": obj(map[string]interface{}{
				"run_id": str("the run id"),
				"action": str("one of the run's next actions: accept, reject, request_changes, resume, abort"),
				"reason": str("why, in one or two sentences; recorded with the decision. For request_changes it is " +
					"the change itself; on every other action it is a record and changes nothing"),
				"note": str("resume only, optional: an instruction the resumed run reads on its next turns, " +
					"beside the note it was launched with — the fix you know, the path it got wrong. " +
					"Refused on every other action"),
			}, "run_id", "action", "reason"),
		},
		{
			"name": "budget_lift",
			"description": "Remove one budget cap from a live or paused run so resume can proceed. One-way and per-cap (kind tokens | usd | turns | wallclock | calls). " +
				"A cap is the person's limit on what an agent may spend, so the engine refuses this from an operator: " +
				"with the person's agreement, file approval_request with action budget_lift and budget_kind instead.",
			"inputSchema": obj(map[string]interface{}{
				"run_id": str("the run id, r-..."),
				"kind":   str("the cap to remove: tokens | usd | turns | wallclock | calls"),
			}, "run_id", "kind"),
		},
		{
			"name": "chat_switch",
			"description": "Switch a consultant chat (a run with stage chat) to another duckling while it waits for the person (pending_kind=chat). " +
				"The next reply comes from the new duckling with the whole conversation so far; the switch is recorded with you as its actor. " +
				"Refused while the consultant is still answering. Use it when the chat needs a duckling that can see images (duckling list: vision_status verified or declared).",
			"inputSchema": obj(map[string]interface{}{
				"run_id":   str("the chat run id, r-..."),
				"duckling": str("the duckling id to continue with"),
			}, "run_id", "duckling"),
		},
		{
			"name":        "answer",
			"description": "Answer a question a run asked (pending_kind=question in run_get).",
			"inputSchema": obj(map[string]interface{}{
				"run_id":      str("the run id"),
				"question_id": str("from the run's pending data"),
				"answer":      str("your answer"),
			}, "run_id", "answer"),
		},
		{
			"name": "approval_request",
			"description": "Ask the person to make a decision only a person may make, when they have agreed to it with you " +
				"(in chat, say) and the engine refused you as an operator: widening a task's lane at accept, confirming " +
				"manual verification, answering a test-first oracle dispute, lifting a budget cap. You file what and why; the person sees it " +
				"in the desktop (the run, and Now) with Approve and Decline, and a configured webhook rings. Approved, " +
				"the decision runs as the person's and the record names you as the requester. You cannot approve it " +
				"yourself and must not try another way: the engine knows your credential, and an agent is never " +
				"recorded as human. Read the outcome in run_get's approval_requests.",
			"inputSchema": obj(map[string]interface{}{
				"run_id": str("the run id, r-..."),
				"action": str("accept | answer | budget_lift — the decision you are asking the person to make"),
				"reason": str("why: what the person agreed to and where. Shown to them beside the buttons"),
				"lane_widening": map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"},
					"description": "accept: the lane paths to approve; omit for every path the pending decision offers"},
				"human_verified": map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "integer"},
					"description": "accept: the manual-verification slices the person says they verified"},
				"question_id": str("answer: the question; omit for the pending one"),
				"answer":      str("answer: the person's answer"),
				"widen_lane": map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"},
					"description": "answer: lane paths the answer widens"},
				"budget_kind": str("budget_lift: the cap to lift, tokens | usd | turns | wallclock | calls"),
			}, "run_id", "action", "reason"),
		},
		{
			"name":        "artifact_get",
			"description": "Read a project document: intent, requirements, spec or plan — approved content plus any pending proposal.",
			"inputSchema": obj(map[string]interface{}{
				"project_id": str("the project id"),
				"kind":       str("intent | requirements | spec | plan"),
			}, "project_id", "kind"),
		},
		{
			"name":        "artifact_lint",
			"description": "Preflight a hand-written requirements, spec, or plan document against the same deterministic grammar used by proposal gates. Returns only syntax/contract diagnostics — no trace graph, repository, or semantic review — and never writes the candidate.",
			"inputSchema": obj(map[string]interface{}{
				"project_id": str("the project id"),
				"kind":       str("requirements | spec | plan"),
				"content":    str("the complete candidate Markdown document"),
			}, "project_id", "kind", "content"),
		},
		{
			"name": "task_list",
			"description": "The project's tasks: a status summary first, then one compact line per " +
				"task (id, status, title, blocked reason when blocked, next). Answer \"anything pending?\" from the summary. " +
				"Bodies are omitted — read one task's brief via the run you start, or artifact_get " +
				"the plan.",
			"inputSchema": obj(map[string]interface{}{
				"project_id": str("the project id"),
				"status":     str("only tasks in this status, e.g. todo | in_progress | blocked | accepted (optional)"),
			}, "project_id"),
		},
		{
			"name":        "task_remove",
			"description": "Retire an unstarted superseded task from the plan. The engine refuses tasks with accepted or open runs.",
			"inputSchema": obj(map[string]interface{}{
				"project_id": str("the project id"),
				"task_id":    str("the task id, T-..."),
			}, "project_id", "task_id"),
		},
		{
			"name": "project_start",
			"description": "Start a new project from an idea: creates the project folder (default ~/Ducklab/<name>), git, and starts the intake run that drafts the requirements. " +
				"Pass the person's own words as `brief`; reference documents or images (.png/.jpg/.webp/.gif) as `refs`. " +
				"When the person says a document describes what to BUILD (\"implement this guide\", \"match the manual\"), pass that path in `scope_refs` instead of `refs`. " +
				"If it answers git_identity_required, ask the person for the name and email to record in THIS project's git config and call again with git_name and git_email.",
			"inputSchema": obj(map[string]interface{}{
				"name":        str("project name"),
				"coordinator": str("optional registered coordinator model for this new project"),
				"coordinate":  map[string]interface{}{"type": "boolean", "description": "Delegate a self-contained browser prototype to the project coordinator using a text brief."},
				"brief":       str("what to build, in the person's words (empty starts an interview)"),
				"path":        str("absolute folder (optional; default ~/Ducklab/<name>)"),
				"refs":        map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}, "description": "BACKGROUND reference documents or images: context only — they never add requirements"},
				"scope_refs":  scopeRefsProp(),
				"git_name":    str("git user.name for this project only, when asked"),
				"git_email":   str("git user.email for this project only, when asked"),
				"preset":      str("optional kind of project: web-page (one self-contained index.html served locally) or web-app (several files, no build step)"),
			}, "name"),
		},
		{
			"name": "visual_check",
			"description": "Read or set a project's visual gate: each capture the project's [render] command writes (PNG) is compared with a reference image. " +
				"Without `set` it returns the current settings, the capture names of the latest run (recent_captures) and the stored reference images (references, with REF-IMG ids). " +
				"With `set: true` it REPLACES the settings: `command` writes PNGs to $DUCKLAB_RENDER_OUTPUT; each `compare` item is {capture, reference, tolerance}; " +
				"`enforcement` is diagnostic (a mismatch is a caveat) or required (a mismatch fails the run) — required changes what a verdict means, so set it only when the human agreed. " +
				"To use an image file as a reference, pass it as `import_reference` first; the result has its REF-IMG id.",
			"inputSchema": obj(map[string]interface{}{
				"project_id":       str("the project id"),
				"set":              map[string]interface{}{"type": "boolean", "description": "true to replace the settings with the fields below"},
				"command":          str("capture command that writes PNGs to $DUCKLAB_RENDER_OUTPUT"),
				"enforcement":      str("diagnostic (default) or required"),
				"compare":          map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "object", "properties": map[string]interface{}{"capture": str("capture file name, e.g. scene-01.png"), "reference": str("REF-IMG-… id or project path"), "tolerance": map[string]interface{}{"type": "number", "description": "fraction of pixels allowed to differ, default 0.02"}}}},
				"import_reference": str("absolute path of an image to add to the project's references (returns its REF-IMG id)"),
			}, "project_id"),
		},
		{
			"name": "gate_adopt",
			"description": "Adopt the detected verification gate for a project that has none (status next_steps says `adopt-gate`). " +
				"A gate decides what PASSED and FAILED mean for every later run, so adopt only when the human has agreed; " +
				"the decision is recorded as yours.",
			"inputSchema": obj(map[string]interface{}{
				"project_id": str("the project id"),
			}, "project_id"),
		},
		{
			"name":        "task_land",
			"description": "Declare a task completed by a commit already reachable from the default branch. The commit must name the exact task id unless confirm_task explicitly attests the association. Records an accepted external build run with actor and reason provenance.",
			"inputSchema": obj(map[string]interface{}{
				"project_id":   str("the project id"),
				"task_id":      str("the task id, T-..."),
				"commit_sha":   str("commit reachable from the default branch"),
				"reason":       str("why this external commit completes the task"),
				"confirm_task": map[string]interface{}{"type": "boolean", "description": "explicitly attest the association when the commit message does not name the task"},
			}, "project_id", "task_id", "commit_sha", "reason"),
		},
		{
			"name": "run_start",
			"description": "Build a task WITHOUT the test-first discipline — an exception, not the " +
				"ordinary path. When the human says to run, start or build a task, they mean " +
				"test_build (the TDD chain); use run_start only when they explicitly ask to skip " +
				"the test. Mode defaults to the project's habit; solo|pair|tournament|split. " +
				"Builds a TASK only: to redo an intake, spec or plan run with a note, use " +
				"decide request_changes on its gate or stage_start with revise — never run_start.",
			"inputSchema": obj(map[string]interface{}{
				"project_id":  str("the project id"),
				"task_id":     str("a task whose next includes run"),
				"ducklings":   map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}, "description": "optional per-run seat picks"},
				"mode":        str("optional mode"),
				"agent_turns": map[string]interface{}{"type": "integer", "description": "optional per-seat agent turn cap"},
				"note":        noteProp(),
				"verify":      str("optional per-task verification command override"),
				"redo":        redoProp(),
			}, "project_id", "task_id"),
		},
		{
			"name": "stage_start",
			"description": "Run a document stage: intake (brief or adopt), spec, plan. adopt=true " +
				"surveys an existing codebase into the requirements it already satisfies.",
			"inputSchema": obj(map[string]interface{}{
				"project_id":      str("the project id"),
				"stage":           str("intake | spec | plan"),
				"brief":           str("intake only: what to build, or context for adopt"),
				"ducklings":       map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}, "description": "optional per-run seat picks"},
				"mode":            str("optional mode: solo | council | sectioned"),
				"agent_turns":     map[string]interface{}{"type": "integer", "description": "optional per-seat agent turn cap"},
				"adopt":           map[string]interface{}{"type": "boolean", "description": "intake only: survey the tree"},
				"revise":          str("optional: what to change about the stage's current draft — the retry of a failed or rejected intake/spec/plan run, with its redo note. The person's own words only; put reviewer findings in revise_findings"),
				"revise_findings": str("optional, with a revision: reviewer findings carried over from the previous draft, kept apart from the person's note and labelled as the reviewer's (B-521)"),
				"revises_run":     str("optional, with a revision: the run whose draft this revises (default: the run that wrote the proposal on the table). The revision inherits its references (roles included), brief, mode and rounds and, for intake, continues its intent"),
				"refs":            map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}, "description": "BACKGROUND references — absolute paths: .md/.txt/.pdf documents or directories (loaded bounded into the prompt as context — PDFs as their extracted text, and a binary the engine cannot read reaches the model only as a notice and warns the run; they never add requirements), and images (.png/.jpg/.webp/.gif) of what it should look like — copied into the project, shown to a seeing architect and citable as REF-IMG ids"},
				"scope_refs":      scopeRefsProp(),
			}, "project_id", "stage"),
		},
		{
			"name": "plan_extend",
			"description": "The light path out of review: add tasks for a small change WITHOUT the " +
				"redesign cycle. An architect amends the plan (1-3 tasks, wired to existing spec " +
				"sections where they cover it; uncovered tasks wear spec-debt). If the change alters " +
				"what the product IS — its requirements — the amendment comes back empty: write a " +
				"brief via stage_start intake instead. The proposal pauses for the human's accept.",
			"inputSchema": obj(map[string]interface{}{
				"project_id": str("the project id"),
				"change":     str("what to add or improve, in the human's words"),
				"image_path": str("optional: absolute path to a screenshot on this machine, shown to the architect beside the text"),
			}, "project_id", "change"),
		},
		{
			"name": "spec_settle",
			"description": "Erase spec-debt: a spec revision documents, as built, the tasks no " +
				"section covers. The engine assembles the prompt from the debt itself — no text " +
				"needed. On the human's accept, Covers: fields wire the plan and the markers come " +
				"off. Use when task_list or the guide reports spec-debt.",
			"inputSchema": obj(map[string]interface{}{
				"project_id": str("the project id"),
			}, "project_id"),
		},
		{
			"name":        "bug_report",
			"description": "File a bug. Attach screenshots with bug_attach, then bug_triage classifies it, bug_promote turns it into a task, and test_build builds the fix.",
			"inputSchema": obj(map[string]interface{}{
				"project_id": str("the project id"),
				"title":      str("one line"),
				"body":       str("what happened, what was expected"),
				"severity":   str("critical | high | normal | low (default normal)"),
			}, "project_id", "title", "body"),
		},
		{
			"name":        "bug_list",
			"description": "The project's bugs with status: open (untriaged), triaged, in_progress, fixed (waiting for a person to verify), verified, closed.",
			"inputSchema": obj(map[string]interface{}{
				"project_id": str("the project id"),
				"open_only":  map[string]interface{}{"type": "boolean", "description": "only bugs not yet resolved"},
			}, "project_id"),
		},
		{
			"name": "bug_attach",
			"description": "Attach one image to a bug (8MB cap). Give `path` when the image is a file " +
				"on this machine — a saved chat download — and the server reads and encodes it itself; " +
				"never try to type base64 by hand, generated base64 arrives corrupted. The screenshot " +
				"says what a paragraph cannot: a vision triager is shown the pixels themselves.",
			"inputSchema": obj(map[string]interface{}{
				"project_id":  str("the project id"),
				"bug_id":      str("the bug, B-..."),
				"path":        str("absolute path to the image file on this machine (preferred)"),
				"filename":    str("optional label; defaults to the file's own name"),
				"data_base64": str("raw base64, ONLY when no file exists on disk"),
			}, "project_id", "bug_id"),
		},
		{
			"name": "bug_triage",
			"description": "Classify bugs: severity, duplicates, suspected files. One bug when bug_id is " +
				"given, every open one otherwise. The classifications are proposals on a run that may " +
				"wait at its gate — check status and decide it like any other. Each split proposal is checked against " +
				"the rule bug_promote enforces before the gate; one that still fails is listed in run_get " +
				"pending_data.promote_blockers with its fix (bug_edit after accepting, or reject and triage again).",
			"inputSchema": obj(map[string]interface{}{
				"project_id":  str("the project id"),
				"bug_id":      str("optional: triage exactly this bug"),
				"ducklings":   map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}, "description": "optional per-run seat picks; the first is the triager"},
				"relaunch_of": str("optional: a triage run id — re-triage the same bugs (ending that run first) with the triager in ducklings"),
				"mode":        str("optional mode: solo | council | sectioned"),
				"agent_turns": map[string]interface{}{"type": "integer", "description": "optional per-seat agent turn cap"},
			}, "project_id"),
		},
		{
			"name": "bug_promote",
			"description": "Turn a triaged bug into a task on the board. The task carries the report and the triage's analysis. " +
				"If it is refused because of the bug's split proposal (for example \"split proposal requires test or coverage work but no portion claims it\"), " +
				"do not call bug_promote again unchanged: show the person the refusal, fix the proposal with bug_edit once they agree, then promote.",
			"inputSchema": obj(map[string]interface{}{
				"project_id": str("the project id"),
				"bug_id":     str("a triaged bug, B-..."),
				"note":       str("required for a reopened bug: what the new attempt must address that the previous fix missed. Refused on any other bug — to change what the task asks, edit the proposal with bug_edit first"),
			}, "project_id", "bug_id"),
		},
		{
			"name": "bug_edit",
			"description": "Change what a bug says, or its split proposal, before it becomes tasks. " +
				"USE IT WHEN: (1) bug_promote was refused because of the proposal — for example " +
				"\"split proposal requires test or coverage work but no portion claims it\" — or a triage gate " +
				"(run_get pending_data.promote_blockers) says a proposal cannot be promoted as written; " +
				"(2) the person asks to adjust the title, body, severity or the proposal. " +
				"ASK FIRST: you are rewriting the person's report and the contract the fix will be held to, so " +
				"say what you will change and edit only after they agree. " +
				"HOW: send only the fields you change. `proposal` REPLACES the whole split — read the current one " +
				"from bug_list and send every portion, changed or not; an empty list removes the split. " +
				"To satisfy the test rule, give the test work to the portion that owns the behavior under test: " +
				"add a test path (e.g. tests/...) to its owns, or make one of its acceptance slices " +
				"\"Regression test covers <behavior>\". The answer's promote_blocker, when present, is promote's " +
				"refusal of the split as it now stands; when absent, call bug_promote. " +
				"Errors are the engine's own words: read them, correct the input, and try again.",
			"inputSchema": obj(map[string]interface{}{
				"project_id": str("the project id"),
				"bug_id":     str("the bug, B-... — not yet promoted (status open or triaged)"),
				"title":      str("optional: the new one-line title"),
				"body":       str("optional: the new report text; replaces the old text (\"\" clears it). Leave it out to keep the text"),
				"severity":   str("optional: critical | high | normal | low"),
				"proposal": map[string]interface{}{
					"type": "array",
					"description": "optional: the COMPLETE new split, one entry per task promote will create. " +
						"Replaces the stored split; [] removes it (promote then makes one task).",
					"items": map[string]interface{}{
						"type": "object",
						"properties": map[string]interface{}{
							"title": str("what this task does, one line"),
							"acceptance": map[string]interface{}{
								"type": "array", "items": map[string]interface{}{"type": "string"},
								"minItems": 1, "maxItems": 2,
								"description": "1 or 2 checkable outcomes, e.g. \"Regression test covers pointer drag\"",
							},
							"owns": map[string]interface{}{
								"type": "array", "items": map[string]interface{}{"type": "string"},
								"minItems":    1,
								"description": "repository-relative paths this task may write; no path in two portions",
							},
						},
						"required": []string{"title", "acceptance", "owns"},
					},
				},
			}, "project_id", "bug_id"),
		},
		{
			"name": "bug_move",
			"description": "Move a bug between states. verified and closed are the person's: verified is the judgement " +
				"that the report is actually answered, which no model makes alone (I2), and the engine refuses both from " +
				"an operator — an accepted task already moves its bug to fixed; tell the person it is ready and they move it.",
			"inputSchema": obj(map[string]interface{}{
				"project_id": str("the project id"),
				"bug_id":     str("the bug, B-..."),
				"status":     str("target status, e.g. triaged | in_progress | fixed"),
			}, "project_id", "bug_id", "status"),
		},
		{
			"name":        "bug_reopen",
			"description": "Reopen a fixed bug when human verification finds the problem remains. This clears the consumed task binding, records it in the audit trail, and returns the bug to triaged so a new fix can be promoted. Only do this with the human's explicit consent, and do not change any run.",
			"inputSchema": obj(map[string]interface{}{
				"project_id": str("the project id"),
				"bug_id":     str("the fixed bug, B-..."),
			}, "project_id", "bug_id"),
		},
		{
			"name": "app",
			"description": "The application under development: status shows its run command and " +
				"whether it is up; start launches it as an engine-managed process; stop kills it. " +
				"Useful before reproducing a bug — the report is better when the app was actually running.",
			"inputSchema": obj(map[string]interface{}{
				"project_id": str("the project id"),
				"action":     str("status | start | stop"),
			}, "project_id", "action"),
		},
		{
			"name": "test_build",
			"description": "The ordinary way to build a task: a model writes the FAILING test first; it " +
				"lands red, is committed, and the build runs against it — one authorization, decided at " +
				"the build's gate with the committed test in the diff. When the human says to run, start " +
				"or build a task, they mean this.",
			"inputSchema": obj(map[string]interface{}{
				"project_id":  str("the project id"),
				"task_id":     str("a startable task, T-..."),
				"ducklings":   map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}, "description": "optional per-run seat picks"},
				"mode":        str("optional mode"),
				"agent_turns": map[string]interface{}{"type": "integer", "description": "optional per-seat agent turn cap"},
				"note":        noteProp(),
				"redo":        redoProp(),
			}, "project_id", "task_id"),
		},
		{
			"name": "test_only",
			"description": "Write the failing test for a task and STOP — no build chained. The red test " +
				"pauses for the human's accept; the build is launched separately later. Use only when " +
				"the human asked for the test alone; test_build is the ordinary path.",
			"inputSchema": obj(map[string]interface{}{
				"project_id":  str("the project id"),
				"task_id":     str("a startable task, T-..."),
				"ducklings":   map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}, "description": "optional per-run seat picks"},
				"mode":        str("optional mode"),
				"agent_turns": map[string]interface{}{"type": "integer", "description": "optional per-seat agent turn cap"},
				"note":        noteProp(),
				"redo":        redoProp(),
			}, "project_id", "task_id"),
		},
	}
}

// toolList advertises a remote verb only when at least one opened project
// explicitly allows it. Calls are checked again for their named project.
func (s *Server) toolList() []map[string]interface{} {
	tools := toolList()
	projects, err := s.eng.ProjectList()
	if err != nil {
		return tools
	}
	for _, verb := range []string{"pull", "push", "pr"} {
		for _, project := range projects {
			id, _ := project["id"].(string)
			if s.remoteVerbAllowed(id, verb) {
				tools = append(tools, remoteTool(verb))
				break
			}
		}
	}
	return tools
}

func remoteTool(name string) map[string]interface{} {
	props := map[string]interface{}{
		"project_id": map[string]interface{}{"type": "string", "description": "the project id"},
		"branch":     map[string]interface{}{"type": "string", "description": "optional branch; defaults to the current branch"},
	}
	if name == "pr" {
		props["title"] = map[string]interface{}{"type": "string", "description": "optional PR title; defaults to the branch name"}
	}
	return map[string]interface{}{
		"name":        name,
		"description": "Explicit remote action. It is never available to autopilot or yolo.",
		"inputSchema": map[string]interface{}{"type": "object", "properties": props, "required": []string{"project_id"}},
	}
}

func (s *Server) remoteVerbAllowed(projectID, verb string) bool {
	project, err := s.eng.ProjectGet(projectID)
	if err != nil {
		return false
	}
	config, _ := project["config"].(map[string]interface{})
	remote, _ := config["remote"].(map[string]interface{})
	verbs, _ := remote["allow_mcp_verbs"].([]interface{})
	for _, value := range verbs {
		if name, _ := value.(string); name == verb {
			return true
		}
	}
	return false
}

type args map[string]interface{}

func (a args) str(k string) string {
	v, _ := a[k].(string)
	return v
}

func (a args) bool(k string) bool {
	v, _ := a[k].(bool)
	return v
}

// validateRequiredArgs enforces the same contract tools/list advertises. MCP
// clients usually validate that schema themselves, but they are not required
// to: letting an omitted id degrade into an empty path makes the engine answer
// a false domain error such as "bug not found". Keep the schema as the single
// source of truth instead of maintaining a second required-fields table.
func validateRequiredArgs(name string, a args) error {
	var declared map[string]interface{}
	for _, tool := range toolList() {
		if tool["name"] == name {
			declared = tool
			break
		}
	}
	if declared == nil && (name == "pull" || name == "push" || name == "pr") {
		declared = remoteTool(name)
	}
	if declared == nil {
		return nil
	}
	schema, _ := declared["inputSchema"].(map[string]interface{})
	required, _ := schema["required"].([]string)
	for _, field := range required {
		value, present := a[field]
		if !present || value == nil {
			return fmt.Errorf("field %s is required for %s; next: provide %s", field, name, field)
		}
		if text, ok := value.(string); ok && strings.TrimSpace(text) == "" {
			return fmt.Errorf("field %s is required for %s; next: provide %s", field, name, field)
		}
	}
	return nil
}

func (s *Server) roster(a args) (map[string]interface{}, error) {
	action, scope := a.str("action"), a.str("scope")
	if action != "get" && action != "set" && action != "unpin" {
		return nil, fmt.Errorf("field action must be get | set | unpin; next: choose one")
	}
	if scope != "global" && scope != "project" {
		return nil, fmt.Errorf("field scope must be global | project; next: choose global or project")
	}
	project := a.str("project_id")
	if scope == "project" && project == "" {
		return nil, fmt.Errorf("field project_id is required for project scope; next: provide a project id")
	}
	// Every tool answers in the MCP envelope (toolJSON): a raw map at the
	// result level is not a tool result to an MCP client, and the reviewer
	// caught roster() being the one tool that returned one.
	var view map[string]interface{}
	var err error
	switch {
	case action == "get" && scope == "global":
		view, err = s.eng.GlobalRosterGet(a.str("mode"))
	case action == "get":
		view, err = s.eng.RosterGet(project, a.str("mode"))
	case scope == "global" && action == "unpin":
		return nil, fmt.Errorf("field action: global roster has no unpin; next: use project scope to remove a project pin")
	case scope == "global":
		view, err = s.eng.GlobalRosterSet(a.str("mode"), a.str("role"), rosterDucklings(a))
	case action == "unpin":
		view, err = s.eng.RosterUnpin(project, a.str("mode"), a.str("role"))
	default:
		view, err = s.eng.RosterSetManyMode(project, a.str("mode"), a.str("role"), rosterDucklings(a))
	}
	if err != nil {
		return nil, err
	}
	// Seat candidates ride on the entries the engine already resolved
	// (service.RankCandidates is the one ranking rule); this surface passes
	// them through and never recomputes them — the MCP server is a client.
	return toolJSON(view), nil
}

func rosterDucklings(a args) []string {
	raw, ok := a["ducklings"].([]interface{})
	if !ok || len(raw) == 0 {
		return nil
	}
	ids := make([]string, len(raw))
	for i, v := range raw {
		ids[i], _ = v.(string)
	}
	return ids
}

func (s *Server) call(name string, raw json.RawMessage) (map[string]interface{}, error) {
	var a args
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, fmt.Errorf("arguments did not parse: %v", err)
		}
	}
	if err := validateRequiredArgs(name, a); err != nil {
		return nil, err
	}
	switch name {
	case "pull", "push", "pr":
		projectID := a.str("project_id")
		if !s.remoteVerbAllowed(projectID, name) {
			return nil, fmt.Errorf("MCP %s is not allowed for project %q; add it to remote.allow_mcp_verbs", name, projectID)
		}
		actor := s.client
		if actor == "" {
			actor = "operator"
		}
		req := map[string]string{"actor": "mcp:" + actor, "origin": "mcp"}
		if branch := a.str("branch"); branch != "" {
			req["branch"] = branch
		}
		if title := a.str("title"); title != "" {
			req["title"] = title
		}
		var out map[string]interface{}
		var err error
		switch name {
		case "pull":
			out, err = s.eng.ProjectPull(projectID, req)
		case "push":
			out, err = s.eng.ProjectPush(projectID, req)
		case "pr":
			out, err = s.eng.ProjectPR(projectID, req)
		}
		if err != nil {
			return nil, err
		}
		return toolJSON(out), nil
	case "config_doctor":
		out, err := s.eng.ConfigDoctor(a.str("project_id"))
		if err != nil {
			return nil, err
		}
		return toolJSON(out), nil
	case "duckling":
		switch a.str("action") {
		case "list":
			providers, err := s.eng.ProviderList()
			if err != nil {
				return nil, err
			}
			ducklings, err := s.eng.DucklingList()
			if err != nil {
				return nil, err
			}
			return toolJSON(map[string]interface{}{"providers": providers, "ducklings": ducklings}), nil
		case "add":
			id, providerID, model := a.str("id"), a.str("provider"), a.str("model")
			if id == "" || providerID == "" || model == "" {
				return nil, fmt.Errorf("duckling add requires id, provider, and model")
			}
			ducklings, err := s.eng.DucklingList()
			if err != nil {
				return nil, err
			}
			for _, existing := range ducklings {
				if existingID, _ := existing["id"].(string); existingID == id {
					return nil, fmt.Errorf("duckling %q already exists; choose another id or edit it explicitly", id)
				}
			}
			body := map[string]interface{}{
				"provider": providerID, "model": model,
				"actor": "mcp:" + s.client, "create_only": true,
			}
			if vision, present := a["vision"]; present {
				body["caps"] = map[string]interface{}{"vision": vision}
			}
			if err := s.eng.DucklingSet(id, body); err != nil {
				return nil, err
			}
			caps, err := s.eng.DucklingProbe(id)
			if err != nil {
				return nil, fmt.Errorf("duckling %s was saved but did not answer its capability test: %w", id, err)
			}
			return toolJSON(map[string]interface{}{"id": id, "provider": providerID, "model": model, "capabilities": caps}), nil
		case "test":
			if a.str("id") == "" {
				return nil, fmt.Errorf("duckling test requires id")
			}
			caps, err := s.eng.DucklingProbe(a.str("id"))
			if err != nil {
				return nil, err
			}
			return toolJSON(caps), nil
		default:
			return nil, fmt.Errorf("duckling action must be list, add, or test")
		}
	case "roster":
		return s.roster(a)
	case "status":
		return s.status()
	case "run_get":
		return s.runGet(a.str("run_id"))
	case "decide":
		return s.decide(a.str("run_id"), a.str("action"), a.str("reason"), a.str("note"))
	case "file_findings":
		bugs, err := s.eng.RunFileFindings(a.str("run_id"))
		if err != nil {
			return nil, err
		}
		return toolJSON(bugs), nil
	case "budget_lift":
		out, err := s.eng.RunBudgetLift(a.str("run_id"), a.str("kind"), "mcp:"+s.client)
		if err != nil {
			return nil, err
		}
		return toolJSON(out), nil
	case "chat_switch":
		out, err := s.eng.ChatSwitch(a.str("run_id"), a.str("duckling"), "mcp:"+s.client)
		if err != nil {
			return nil, err
		}
		return toolJSON(out), nil
	case "answer":
		// The answer names its decider: the record must not say a person
		// decided, and an oracle dispute refuses an operator (B-490).
		if err := s.eng.RunAnswerAs(a.str("run_id"), a.str("question_id"), a.str("answer"), "mcp:"+s.client); err != nil {
			return nil, err
		}
		return toolText("answered", false), nil
	case "approval_request":
		req := map[string]interface{}{
			"action": a.str("action"), "reason": a.str("reason"),
			"actor": "mcp:" + s.client,
		}
		for _, k := range []string{"lane_widening", "human_verified", "widen_lane"} {
			if v, ok := a[k].([]interface{}); ok && len(v) > 0 {
				req[k] = v
			}
		}
		for _, k := range []string{"question_id", "answer", "budget_kind"} {
			if v := a.str(k); v != "" {
				req[k] = v
			}
		}
		out, err := s.eng.ApprovalRequestFile(a.str("run_id"), req)
		if err != nil {
			return nil, err
		}
		return toolJSON(map[string]interface{}{
			"request": out,
			"next":    "the person approves or declines it in the desktop; nothing is decided until then. run_get shows its status in approval_requests",
		}), nil
	case "artifact_get":
		doc, err := s.eng.ArtifactGet(a.str("project_id"), a.str("kind"))
		if err != nil {
			return nil, err
		}
		return toolJSON(doc), nil
	case "artifact_lint":
		result, err := s.eng.ArtifactLint(a.str("project_id"), a.str("kind"), a.str("content"))
		if err != nil {
			return nil, err
		}
		return toolJSON(result), nil
	case "project_start":
		req := map[string]interface{}{
			"name": a.str("name"), "brief": a.str("brief"), "path": a.str("path"),
			"git_name": a.str("git_name"), "git_email": a.str("git_email"), "preset": a.str("preset"),
		}
		if a.bool("coordinate") {
			req["coordinate"] = true
			if id := a.str("coordinator"); id != "" {
				req["coordinator"] = id
			}
		}
		if refs := stageRefsArg(a); len(refs) > 0 {
			req["refs"] = refs
		}
		out, err := s.eng.ProjectStart(req)
		if err != nil {
			return nil, err
		}
		return toolJSON(out), nil
	case "visual_check":
		id := a.str("project_id")
		if path := a.str("import_reference"); path != "" {
			out, err := s.eng.ReferenceImport(id, path)
			if err != nil {
				return nil, err
			}
			return toolJSON(out), nil
		}
		if !a.bool("set") {
			out, err := s.eng.VisualCheck(id)
			if err != nil {
				return nil, err
			}
			return toolJSON(out), nil
		}
		req := map[string]interface{}{
			"command": a.str("command"), "enforcement": a.str("enforcement"),
			"actor": "mcp:" + s.client,
		}
		if cmp, ok := a["compare"].([]interface{}); ok {
			req["compare"] = cmp
		}
		out, err := s.eng.VisualCheckSet(id, req)
		if err != nil {
			return nil, err
		}
		return toolJSON(out), nil
	case "gate_adopt":
		out, err := s.eng.ProjectGateAdopt(a.str("project_id"), "mcp:"+s.client)
		if err != nil {
			return nil, err
		}
		return toolJSON(out), nil
	case "task_remove":
		out, err := s.eng.TaskRemove(a.str("project_id"), a.str("task_id"))
		if err != nil {
			return nil, err
		}
		return toolJSON(out), nil
	case "task_land":
		out, err := s.eng.TaskLand(a.str("project_id"), a.str("task_id"), a.str("commit_sha"), a.str("reason"), a.bool("confirm_task"), "mcp:"+s.client)
		if err != nil {
			return nil, err
		}
		return toolJSON(out), nil
	case "task_list":
		tasks, err := s.eng.TaskList(a.str("project_id"))
		if err != nil {
			return nil, err
		}
		// Compact on purpose, summary first. The raw list carries every
		// task's full body — 141KB on a hundred-task project — and the
		// operator that asked was a local model whose harness truncates
		// tool results: what survived was ONE task's body and no status
		// field, from which it honestly concluded the finished project had
		// work pending. The summary line answers "anything pending?" even
		// if everything after it is cut.
		counts := map[string]int{}
		for _, t := range tasks {
			st, _ := t["status"].(string)
			if st == "" {
				st = "unknown"
			}
			counts[st]++
		}
		var b strings.Builder
		fmt.Fprintf(&b, "%d task(s):", len(tasks))
		for _, st := range []string{"todo", "in_progress", "blocked", "test_ready", "accepted", "done", "unknown"} {
			if counts[st] > 0 {
				fmt.Fprintf(&b, " %d %s;", counts[st], st)
			}
		}
		b.WriteString("\n")
		filter := a.str("status")
		shown := 0
		for _, t := range tasks {
			st, _ := t["status"].(string)
			if filter != "" && st != filter {
				continue
			}
			shown++
			id, _ := t["id"].(string)
			title, _ := t["title"].(string)
			line := fmt.Sprintf("%s  %s  %s", id, st, title)
			if st == "blocked" {
				reason, _ := t["blocked_reason"].(string)
				if reason == "" {
					reason, _ = t["blocked"].(string)
				}
				if reason != "" {
					line += "  (blocked: " + reason + ")"
				}
			}
			if next, ok := t["next"].([]interface{}); ok && len(next) > 0 {
				parts := make([]string, 0, len(next))
				for _, n := range next {
					if ns, ok := n.(string); ok {
						parts = append(parts, ns)
					}
				}
				line += "  [" + strings.Join(parts, " ") + "]"
			}
			b.WriteString(line + "\n")
		}
		if filter != "" && shown == 0 {
			fmt.Fprintf(&b, "no tasks in status %q\n", filter)
		}
		return toolText(b.String(), false), nil
	case "run_start":
		req := map[string]interface{}{"task_id": a.str("task_id")}
		copyRunOverrides(req, a)
		// The redo-after-failure channel. The engine always accepted a note;
		// only this schema forgot it — so an operator relaunching a build
		// with the LESSON from the failed attempt (the whole point of a
		// redo) had no way to say it. test_build carried one all along.
		if n := a.str("note"); n != "" {
			req["note"] = n
		}
		if v := a.str("verify"); v != "" {
			req["verify"] = v
		}
		if redo, _ := a["redo"].(bool); redo {
			req["redo"] = true
		}
		run, err := s.eng.RunStart(a.str("project_id"), req)
		if err != nil {
			return nil, err
		}
		return toolJSON(run), nil
	case "plan_extend":
		req := map[string]interface{}{"extend": a.str("change")}
		if path := strings.TrimSpace(a.str("image_path")); path != "" {
			// The server reads the file itself — models cannot type base64.
			data, rerr := os.ReadFile(path)
			if rerr != nil {
				return nil, fmt.Errorf("cannot read image %s: %v", path, rerr)
			}
			if len(data) > 8<<20 {
				return nil, fmt.Errorf("image is %d bytes; the amendment carries at most 8MB", len(data))
			}
			ct := mime.TypeByExtension(strings.ToLower(filepath.Ext(path)))
			if !strings.HasPrefix(ct, "image/") {
				return nil, fmt.Errorf("%s is not an image", path)
			}
			req["images"] = []string{"data:" + ct + ";base64," + base64.StdEncoding.EncodeToString(data)}
		}
		run, err := s.eng.StageStart(a.str("project_id"), "plan", req)
		if err != nil {
			return nil, err
		}
		return toolJSON(run), nil
	case "spec_settle":
		run, err := s.eng.StageStart(a.str("project_id"), "spec",
			map[string]interface{}{"settle": true})
		if err != nil {
			return nil, err
		}
		return toolJSON(run), nil
	case "stage_start":
		req := map[string]interface{}{}
		if b := a.str("brief"); b != "" {
			req["from"] = b
		}
		if adopt, _ := a["adopt"].(bool); adopt {
			req["adopt"] = true
		}
		// B-517: the retry of a document stage is a revision of that stage.
		// Without this field an operator holding a failed intake's redo note
		// had only run_start, which builds a task.
		if r := strings.TrimSpace(a.str("revise")); r != "" {
			req["revise"] = r
		}
		if f := strings.TrimSpace(a.str("revise_findings")); f != "" {
			req["revise_findings"] = f
		}
		if parent := strings.TrimSpace(a.str("revises_run")); parent != "" {
			req["revises_run"] = parent
		}
		if refs := stageRefsArg(a); len(refs) > 0 {
			req["refs"] = refs
		}
		copyRunOverrides(req, a)
		run, err := s.eng.StageStart(a.str("project_id"), a.str("stage"), req)
		if err != nil {
			return nil, err
		}
		return toolJSON(run), nil
	case "bug_report":
		// Attributed: the record must say WHO filed it, and "mcp:elena" is
		// auditable where an empty reporter is a shrug.
		req := map[string]string{
			"title": a.str("title"), "body": a.str("body"),
			"reporter": "mcp:" + s.client, "source": "mcp",
		}
		if sev := a.str("severity"); sev != "" {
			req["severity"] = sev
		}
		bug, err := s.eng.BugAdd(a.str("project_id"), req)
		if err != nil {
			return nil, err
		}
		return toolJSON(bug), nil
	case "bug_list":
		open, _ := a["open_only"].(bool)
		bugs, err := s.eng.BugList(a.str("project_id"), open)
		if err != nil {
			return nil, err
		}
		return toolJSON(bugs), nil
	case "bug_attach":
		data := a.str("data_base64")
		filename := a.str("filename")
		if p := a.str("path"); p != "" {
			// The model names a file; the server carries the bytes. A model
			// cannot emit hundreds of kilobytes of base64 token by token
			// without corrupting them — the first field agent to try proved
			// it within the hour.
			raw, err := os.ReadFile(p)
			if err != nil {
				return nil, fmt.Errorf("read %s: %v", p, err)
			}
			if len(raw) > 8<<20 {
				return nil, fmt.Errorf("%s is %d bytes; the cap is 8MB — attach a screenshot, not a recording", p, len(raw))
			}
			data = base64.StdEncoding.EncodeToString(raw)
			if filename == "" {
				filename = filepath.Base(p)
			}
		}
		if data == "" {
			return nil, fmt.Errorf("give path (preferred) or data_base64")
		}
		items, err := s.eng.BugAttach(a.str("project_id"), a.str("bug_id"), filename, data)
		if err != nil {
			return nil, err
		}
		return toolJSON(items), nil
	case "bug_triage":
		req := map[string]interface{}{}
		copyRunOverrides(req, a)
		if id := a.str("relaunch_of"); id != "" {
			req["relaunch_of"] = id
		}
		run, err := s.eng.BugTriage(a.str("project_id"), a.str("bug_id"), req)
		if err != nil {
			return nil, err
		}
		return toolJSON(run), nil
	case "bug_promote":
		out, err := s.eng.BugPromote(a.str("project_id"), a.str("bug_id"), "mcp:"+s.client, a.str("note"))
		if err != nil {
			return nil, err
		}
		return toolJSON(out), nil
	case "bug_edit":
		projectID, bugID := a.str("project_id"), a.str("bug_id")
		req := map[string]interface{}{}
		for _, field := range []string{"title", "body", "severity"} {
			if _, present := a[field]; present {
				req[field] = a.str(field)
			}
		}
		if _, present := a["proposal"]; len(req) == 0 && !present {
			return nil, fmt.Errorf("nothing to change; next: give title, body, severity or proposal")
		}
		// Presence is the contract: the engine changes exactly the fields
		// sent, so a title-only edit keeps the body and {"body":""} clears it.
		if proposal, present := a["proposal"]; present {
			if proposal == nil {
				proposal = []interface{}{}
			}
			req["proposal"] = proposal
		}
		out, err := s.eng.BugEdit(projectID, bugID, req)
		if err != nil {
			return nil, err
		}
		return toolJSON(out), nil
	case "bug_move":
		out, err := s.eng.BugMove(a.str("project_id"), a.str("bug_id"), a.str("status"), "mcp:"+s.client)
		if err != nil {
			return nil, err
		}
		return toolJSON(out), nil
	case "bug_reopen":
		out, err := s.eng.BugMove(a.str("project_id"), a.str("bug_id"), "in_progress", "mcp:"+s.client)
		if err != nil {
			return nil, err
		}
		return toolJSON(out), nil
	case "app":
		switch a.str("action") {
		case "status":
			st, err := s.eng.AppStatus(a.str("project_id"))
			if err != nil {
				return nil, err
			}
			return toolJSON(st), nil
		case "start":
			st, err := s.eng.AppStart(a.str("project_id"))
			if err != nil {
				return nil, err
			}
			return toolJSON(st), nil
		case "stop":
			if err := s.eng.AppStop(a.str("project_id")); err != nil {
				return nil, err
			}
			return toolText("stopped", false), nil
		default:
			return nil, fmt.Errorf("action must be status, start or stop")
		}
	case "test_build", "test_only", "test_start":
		// test_start survives unlisted as an alias: the operator's own skill
		// notes may still name it, and "unknown tool" teaches nothing.
		then := name != "test_only"
		if v, ok := a["then_build"].(bool); ok {
			then = v
		}
		redo, _ := a["redo"].(bool)
		req := map[string]interface{}{
			"task_id": a.str("task_id"), "then_build": then,
			"redo": redo, "note": a.str("note"),
		}
		copyRunOverrides(req, a)
		build := map[string]interface{}{}
		copyRunOverrides(build, a)
		if len(build) > 0 {
			req["build"] = build
		}
		run, err := s.eng.TestStart(a.str("project_id"), req)
		if err != nil {
			return nil, err
		}
		return toolJSON(run), nil
	default:
		return nil, fmt.Errorf("unknown tool %q", name)
	}
}

// status is the operator's Now inbox: what waits, what runs, per project.
func (s *Server) status() (map[string]interface{}, error) {
	projects, err := s.eng.ProjectList()
	if err != nil {
		return nil, err
	}
	out := []map[string]interface{}{}
	// With no project at all, the operator's first move is to create one
	// (B-455/B-456): say so instead of answering an empty list.
	if len(projects) == 0 {
		return toolJSON([]map[string]interface{}{{
			"project": nil,
			"next_steps": []map[string]interface{}{{
				"id": "start-project", "kind": "engine",
				"action": "Start a project with project_start: a name and what to build in the person's words",
				"reason": "there is no project yet; everything else needs one",
			}},
		}}), nil
	}
	for _, p := range projects {
		id, _ := p["id"].(string)
		if id == "" {
			continue
		}
		runs, err := s.eng.RunList(id)
		if err != nil {
			continue
		}
		var waiting, active []map[string]interface{}
		for _, r := range runs {
			switch r["status"] {
			case "paused":
				waiting = append(waiting, pick(r, "id", "stage", "task_id", "pending_kind", "verdict", "next", "intent", "revises_run", "revision"))
			case "running", "queued":
				active = append(active, pick(r, "id", "stage", "task_id", "status", "intent", "revises_run", "revision"))
			}
		}
		entry := map[string]interface{}{
			"project": id, "name": p["name"],
			"waiting_for_decision": waiting,
			"running":              active,
		}
		// The newest run failed: say so, with the engine's reason. An intake
		// that died on an unreachable model left an operator with an empty
		// status and no idea anything had happened. Only a NEWER run
		// supersedes the failure; an older paused one does not (review of
		// #126). Newest by started_at, ties broken by id, as RunList orders.
		{
			var latest map[string]interface{}
			for _, r := range runs {
				if latest == nil || newerRun(r, latest) {
					latest = r
				}
			}
			if latest != nil && latest["status"] == "failed" {
				failure := fmt.Sprint(latest["failure"])
				if len(failure) > 400 {
					failure = failure[:400] + "…"
				}
				entry["last_run_failed"] = map[string]interface{}{
					"id": latest["id"], "stage": latest["stage"], "task_id": latest["task_id"], "failure": failure,
				}
			}
		}
		// The guide's ordered steps: without them an operator reads a bug's
		// raw status transitions and answers "in_progress, duplicate or
		// wontfix" to a human whose actual next move was "promote it".
		entry["next_steps"] = []map[string]interface{}{}
		if steps, err := s.eng.ProjectNext(id); err == nil && len(steps) > 0 {
			entry["next_steps"] = steps
		}
		// Cheap lifecycle orientation: never include document bodies in status.
		documents := map[string]string{}
		for _, kind := range []string{"requirements", "spec", "plan"} {
			doc, err := s.eng.ArtifactGet(id, kind)
			if err != nil {
				documents[kind] = "none"
			} else if doc["proposal"] != nil {
				documents[kind] = "proposed"
			} else if markdown, ok := doc["markdown"].(string); !ok || strings.TrimSpace(markdown) == "" {
				documents[kind] = "none"
			} else if approved, ok := doc["approved"].(bool); ok && approved {
				documents[kind] = "approved"
			} else {
				documents[kind] = "draft"
			}
		}
		entry["documents"] = documents
		if tasks, err := s.eng.TaskList(id); err == nil {
			entry["tasks"] = len(tasks)
		} else {
			entry["tasks"] = 0
		}
		if status, err := s.eng.ProjectStatus(id); err == nil {
			entry["accepted_unreleased"] = status["accepted_unreleased"]
			entry["accepted-unreleased"] = status["accepted_unreleased"]
			entry["unreleased_branches"] = status["unreleased_branches"]
			// The road, in the same words the desktop strip uses (B-461).
			if lifecycle, ok := status["lifecycle"]; ok {
				entry["lifecycle"] = lifecycle
			}
		}
		// Branch names remain useful provenance, but counts above must come from
		// the release-aware service status rather than this retained metadata.
		branches := []string{}
		if tasks, err := s.eng.TaskList(id); err == nil {
			for _, task := range tasks {
				if status, _ := task["status"].(string); status == "accepted" {
					if branch, _ := task["branch"].(string); branch != "" && branch != "main" {
						branches = append(branches, branch)
					}
				}
			}
		}
		entry["unreleased_branch_names"] = branches
		if bugs, err := s.eng.BugList(id, true); err == nil {
			entry["open_bugs"] = len(bugs)
		} else {
			entry["open_bugs"] = 0
		}
		out = append(out, entry)
	}
	return toolJSON(out), nil
}

func (s *Server) runGet(id string) (map[string]interface{}, error) {
	run, err := s.eng.RunGet(id)
	if err != nil {
		return nil, err
	}
	view := pick(run, "id", "project_id", "stage", "mode", "task_id", "status", "verdict",
		"failure", "redo_note", "resolution", "pending_kind", "pending_data", "next", "budget", "warning", "findings", "stage_request",
		// B-522: whether an escalation actually paused the run, will pause it
		// at a safe point, or left it running — and which seat it is about.
		"escalation",
		// B-521: which intention an intake serves, and the revision chain.
		"intent", "revises_run", "revision",
		// B-529: where an accept answered "in progress" settles.
		"accept_in_progress", "last_accept")
	if diff, _, _, dErr := s.eng.RunDiff(id); dErr == nil && diff != "" {
		view["diff"] = diff
	}
	return toolJSON(view), nil
}

// decide maps the operator's verdict onto the engine's endpoints, attributed.
// The action must be one the engine offered — read from the run, not trusted
// from the model — so an operator can never take an action a person could not.
func (s *Server) decide(runID, action, reason, note string) (map[string]interface{}, error) {
	if strings.TrimSpace(reason) == "" {
		return nil, fmt.Errorf("a decision needs a reason; it is recorded with your name")
	}
	// Only a resume carries a note to the run; on any other action it would
	// be dropped without a word.
	if strings.TrimSpace(note) != "" && action != "resume" {
		return nil, fmt.Errorf("%s", noteRefusal(action))
	}
	run, err := s.eng.RunGet(runID)
	if err != nil {
		return nil, err
	}
	if !offered(run, action) {
		return nil, fmt.Errorf("%q is not among this run's legal actions %v — read run_get and pick from next",
			action, run["next"])
	}
	actor := "mcp:" + s.client
	switch action {
	case "accept":
		res, err := s.eng.RunAcceptAs(runID, reason, actor)
		if err != nil {
			return nil, err
		}
		// B-524: an operator accepted a triage "with the person's
		// adjustment" in its reason and reported the adjustment applied.
		// The reply says what the reason did — and did not do.
		if res == nil {
			res = map[string]interface{}{}
		}
		// B-529: an accept whose gate replay outlasts the engine's answer is
		// still running, not failed. Said in words an agent acts on, because
		// a cut-off accept read as an intermittent one was retried seven
		// times.
		if inProgress, _ := res["in_progress"].(bool); inProgress {
			res["decision"] = acceptInProgress
			return toolJSON(res), nil
		}
		stage, _ := run["stage"].(string)
		res["decision"] = acceptedAsShown(stage)
		return toolJSON(res), nil
	case "reject":
		// The actor is a field, not a prefix on the reason (review of #177).
		if err := s.eng.RunRejectAs(runID, reason, actor); err != nil {
			return nil, err
		}
		return toolText("rejected", false), nil
	case "request_changes":
		projectID, _ := run["project_id"].(string)
		stageName, _ := run["stage"].(string)
		// Releases have their own proposal endpoint. Sending them through the
		// generic document-stage door advertises a legal action that can only
		// fail with "unknown stage release".
		if stageName == "release" {
			out, err := s.eng.ReleasePlan(projectID, "", reason)
			if err != nil {
				return nil, err
			}
			return toolJSON(out), nil
		}
		if stageName != "intake" && stageName != "spec" && stageName != "plan" {
			return nil, fmt.Errorf("cannot revise run stage %q: no revision dispatcher is registered", stageName)
		}
		// An amendment is its own small operation. Replay its persisted request
		// so its change, solo mode, and one-round limit survive the revision.
		// Other stages retain the ordinary document-revision path.
		req := map[string]interface{}{"revise": reason}
		if saved, ok := run["stage_request"].(map[string]interface{}); ok {
			if extend, _ := saved["extend"].(string); strings.TrimSpace(extend) != "" {
				req = make(map[string]interface{}, len(saved)+1)
				for key, value := range saved {
					req[key] = value
				}
				req["revise"] = reason
			}
		}
		// The revision names the run it revises: the engine inherits its
		// references, mode and rounds and continues its intent (B-521). A
		// replayed request's own revision record is the engine's, not ours.
		delete(req, "revision")
		delete(req, "revise_findings")
		req["revises_run"] = runID
		out, err := s.eng.StageStart(projectID, stageName, req)
		if err != nil {
			return nil, err
		}
		return toolJSON(out), nil
	case "resume":
		// The reason explains the decision; the note, when given, is the
		// instruction the resumed run reads (B-493).
		out, err := s.eng.RunResumeAs(runID, note, reason, actor)
		if err != nil {
			return nil, err
		}
		return toolJSON(out), nil
	case "abort":
		if err := s.eng.RunAbortAs(runID, reason, actor); err != nil {
			return nil, err
		}
		return toolText("aborted", false), nil
	default:
		return nil, fmt.Errorf("unknown action %q", action)
	}
}

// noteRefusal names, for an action that takes no note, the door that does
// carry the words (B-524).
func noteRefusal(action string) string {
	const only = "only resume carries a note (a paused build or test run, outside its gate)"
	switch action {
	case "accept":
		return "accept takes no note: " + only + ". Accept's reason is recorded and changes nothing about what is accepted — " +
			"the proposal is taken exactly as shown. To change a triage proposal, accept the triage, then edit the bug's " +
			"proposal with bug_edit before bug_promote; to change a document draft, use request_changes with the change as its reason"
	case "request_changes":
		return "request_changes takes no note: " + only + ". Its reason IS the change sent to the next draft — put your words there"
	case "reject", "abort":
		return action + " takes no note: " + only + ". Put your words in reason; it is recorded with the " + action
	}
	return action + " takes no note: " + only
}

// acceptedAsShown is the accept reply's account of the reason.
// acceptInProgress is decide's answer when the engine stopped waiting for an
// accept before it settled. Nothing has been decided yet.
const acceptInProgress = "NOT YET DECIDED — the accept is in progress: the engine is reproducing the gate from a clean checkout and continues on its own; it was not cut off and did not fail. " +
	"Do not call decide again — a retry joins the same accept and starts nothing. " +
	"See the outcome with run_get: accept_in_progress=true while it runs; once it settles, the last_accept whose attempt equals this reply's attempt says accepted (with commit_sha; status done), " +
	"refused (with the error; the run still waits at its gate), or interrupted (an abort or engine shutdown stopped the replay; nothing was decided). A last_accept with another attempt is an older accept, not this one."

func acceptedAsShown(stage string) string {
	msg := "accepted exactly as proposed; your reason is recorded as the decision and changed nothing"
	if stage == "triage" || stage == "operate" {
		msg += ". The triage proposal was applied as shown — to adjust it, edit the bug's proposal with bug_edit before bug_promote"
	}
	return msg
}

func offered(run map[string]interface{}, action string) bool {
	next, _ := run["next"].([]interface{})
	for _, n := range next {
		if n == action {
			return true
		}
	}
	return false
}

func pick(m map[string]interface{}, keys ...string) map[string]interface{} {
	out := map[string]interface{}{}
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			out[k] = v
		}
	}
	return out
}

// redoProp is the schema for the explicit-consent flag on task launches.
// The engine refuses to start a task that was already accepted — its work is
// committed — unless redo is true. The description is the warning: an
// operator working from a stale listing learns the task is finished from the
// refusal itself.
func redoProp() map[string]interface{} {
	return map[string]interface{}{
		"type": "boolean",
		"description": "REQUIRED to launch a task that was already accepted. The engine refuses " +
			"finished tasks otherwise: their work is committed, and a fresh run would redo it. " +
			"Only set true when a human has explicitly asked to redo the task.",
	}
}

// noteProp is the schema for the launch note — the channel for what only the
// launcher knows now: new expectations on a redo, the cause of the failure
// being retried. It rides the test-writer's prompt.
func noteProp() map[string]interface{} {
	return map[string]interface{}{
		"type": "string",
		"description": "Context for the model doing the work — e.g. why the previous attempt missed " +
			"expectations, or what the human just clarified. Always pass it on a redo.",
	}
}

// newerRun reports whether run a started after run b, ties broken by id; the
// same order the engine's RunList uses.
func newerRun(a, b map[string]interface{}) bool {
	as, bs := fmt.Sprint(a["started_at"]), fmt.Sprint(b["started_at"])
	if as != bs {
		return as > bs
	}
	return fmt.Sprint(a["id"]) > fmt.Sprint(b["id"])
}

// scopeRefsProp is the MCP field for references the person marked as SCOPE
// (B-520). A separate list, not a per-item role, because a small operator
// copies a path into the right list far more reliably than it builds objects.
func scopeRefsProp() map[string]interface{} {
	return map[string]interface{}{
		"type":  "array",
		"items": map[string]interface{}{"type": "string"},
		"description": "SCOPE references — absolute paths to documents that describe the product the person wants built " +
			"(\"use this guide to fill the gap\", \"implement what the manual describes\"). The architect derives requirements " +
			"from them and may lift exclusions with traceability. Only list a document here when the person said so; " +
			"if unsure, ask the person — do not guess. Every other reference goes in refs.",
	}
}

// stageRefsArg merges refs (background, plain paths) and scope_refs into the
// engine's reference list, where a scope reference is {"path", "role"}.
func stageRefsArg(a args) []interface{} {
	var out []interface{}
	if refs, ok := a["refs"].([]interface{}); ok {
		out = append(out, refs...)
	}
	if scope, ok := a["scope_refs"].([]interface{}); ok {
		for _, r := range scope {
			if p, ok := r.(string); ok && strings.TrimSpace(p) != "" {
				out = append(out, map[string]interface{}{"path": p, "role": "scope"})
			}
		}
	}
	return out
}
