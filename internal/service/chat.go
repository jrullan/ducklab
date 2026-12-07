package service

import (
	"context"
	"encoding/base64"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/jrullan/ducklab/internal/agent"
	"github.com/jrullan/ducklab/internal/artifact"
	"github.com/jrullan/ducklab/internal/budget"
	"github.com/jrullan/ducklab/internal/bug"
	"github.com/jrullan/ducklab/internal/build"
	"github.com/jrullan/ducklab/internal/config"
	"github.com/jrullan/ducklab/internal/registry"
	"github.com/jrullan/ducklab/internal/runlog"
	"github.com/jrullan/ducklab/internal/strategy"
	"github.com/jrullan/ducklab/internal/tools"
	"github.com/jrullan/ducklab/internal/vcs"
)

// Chat: a conversation with a chosen duckling ABOUT something — a bug whose
// fix landed and did not fix it, a task that went sideways — with the
// subject's history as context and read-only tools to investigate.
//
// The person's words: "this bug is not fixed; check why the 401 still
// happens". That is not a run to launch or a gate to decide — it is a
// consultation, and until now the only consultant was outside the product.
// A chat IS a run (stage "chat"): it gets the record, the spend tracking,
// the live stream and the transcript for free, and the run view is the
// conversation panel.
//
// The consultant reads and advises; it does not touch the tree. Its closing
// duty is to suggest actions from the person's own menu — reopen the bug,
// file a new one, relaunch the task with a note — which the person executes
// with the buttons that already exist (I2).
//
// One exception, and only on the person's explicit word: bug_file. A
// consultant that had verified every page and written the complete report
// ended with "file a new bug with the title above" — and the person carried
// two thousand characters to the form by hand. The instruction in the chat
// IS the click (I2 holds); the persona forbids filing uninvited, and a bug
// is loop data — additive, closable — not a tree mutation.

// chatToolbelt is read-only investigation — code, history, records — plus
// bug_file, the one loop-side act a conversation can conclude in.
const chatToolbelt = "fs_read,fs_search,fs_list,git_log,git_diff,task_read,bug_read,bug_file,artifact_read,run_list,run_read,roster_read,skill_list,skill_read"

const (
	maxChatImages     = 6
	maxChatImageBytes = maxAttachmentBytes
	maxChatImageTotal = 6 << 20
)

// validateChatImages keeps untrusted data URLs within the same evidence bounds
// as triage and refuses them before a text-only provider sees them.
func (s *Service) validateChatImages(ctx context.Context, duckling string, images []string) error {
	if len(images) == 0 {
		return nil
	}
	cfg, ok := s.cfg.Ducklings[config.DucklingID(duckling)]
	if !ok || cfg.Caps.Vision == nil || !*cfg.Caps.Vision {
		return fmt.Errorf("pick a seeing duckling to send images")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	vision, err := s.ducklings.VerifyVision(ctx, config.DucklingID(duckling))
	if err != nil {
		return err
	}
	if !vision {
		return fmt.Errorf("model/server has no vision projector (mmproj); start the server with --mmproj or pick a truly seeing duckling")
	}
	if len(images) > maxChatImages {
		return fmt.Errorf("invalid_request: image %d exceeds the %d-image limit", maxChatImages+1, maxChatImages)
	}
	total := 0
	for i, image := range images {
		const prefix = "data:"
		if !strings.HasPrefix(image, prefix) {
			return fmt.Errorf("invalid_request: image %d must be an image data URL", i+1)
		}
		header, encoded, ok := strings.Cut(strings.TrimPrefix(image, prefix), ",")
		if !ok {
			return fmt.Errorf("invalid_request: image %d must be an image data URL", i+1)
		}
		mediaType := strings.ToLower(strings.TrimSpace(strings.SplitN(header, ";", 2)[0]))
		if !strings.HasPrefix(mediaType, "image/") || !strings.Contains(strings.ToLower(header), ";base64") {
			return fmt.Errorf("invalid_request: image %d must be a base64 image data URL", i+1)
		}
		data, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return fmt.Errorf("invalid_request: image %d has invalid base64 data", i+1)
		}
		if len(data) == 0 || len(data) > maxChatImageBytes {
			return fmt.Errorf("invalid_request: image %d exceeds the %d-byte limit", i+1, maxChatImageBytes)
		}
		total += len(data)
		if total > maxChatImageTotal {
			return fmt.Errorf("invalid_request: image %d exceeds the %d-byte total limit", i+1, maxChatImageTotal)
		}
	}
	return nil
}

// ChatRequest starts a conversation about a subject.
type ChatStartRequest struct {
	// Duckling is the model the person chose from the fleet.
	Duckling string `json:"duckling"`
	// AboutKind and AboutID name the subject: "bug" B-004, "task" T-050,
	// "run" r-..., or "document" REQ-001/SPEC-001/M-001/T-001.
	AboutKind string `json:"about_kind"`
	AboutID   string `json:"about_id"`
	// Message is the person's opening question.
	Message string `json:"message"`
	// Images are screenshots shown only with the reply to this message.
	Images []string `json:"images,omitempty"`
	// DiagnosticScope is "subject" (default) or "subject+harness". Harness is
	// resolved from global diagnostic settings; clients cannot send a path.
	DiagnosticScope string `json:"diagnostic_scope,omitempty"`
	// BugTarget is "subject" (default) or "harness". It fixes bug_file's
	// destination before the model runs and is recorded on the chat.
	BugTarget string `json:"bug_target,omitempty"`
}

const (
	chatScopeSubject        = "subject"
	chatScopeSubjectHarness = "subject+harness"
)

// ChatStart opens the conversation: one run, stage "chat", the subject's
// dossier assembled deterministically into the first prompt.
func (s *Service) ChatStart(ctx context.Context, projectID string, req ChatStartRequest) (*runlog.Run, error) {
	if strings.TrimSpace(req.Message) == "" {
		return nil, fmt.Errorf("a chat starts with a question")
	}
	var team map[string]string
	if req.AboutKind == "coordinator" {
		var err error
		team, err = s.prototypeTeam(projectID)
		if err != nil {
			return nil, err
		}
		req.Duckling = team["coordinator"]
		if len(req.Images) > 0 || req.AboutID != "" || req.DiagnosticScope != "" || req.BugTarget != "" {
			return nil, fmt.Errorf("the coordinator takes a text brief for this project")
		}
	}
	if strings.TrimSpace(req.Duckling) == "" {
		return nil, fmt.Errorf("pick the duckling to talk to")
	}
	if _, err := s.ducklings.Get(config.DucklingID(req.Duckling)); err != nil {
		return nil, err
	}
	if err := s.validateChatImages(ctx, req.Duckling, req.Images); err != nil {
		return nil, err
	}
	entry, err := s.registry.Get(projectID)
	if err != nil {
		return nil, err
	}
	projCfg, err := config.LoadProject(filepath.Join(entry.Path, ".ducklab", "project.toml"))
	if err != nil {
		return nil, fmt.Errorf("load project config: %w", err)
	}
	if req.AboutKind == "document" {
		if _, err := s.TraceShow(ctx, projectID, req.AboutID); err != nil {
			return nil, fmt.Errorf("document chat subject: %w", err)
		}
	}
	if req.AboutKind == "run" {
		detail, err := s.RunGet(ctx, req.AboutID)
		if err != nil {
			return nil, fmt.Errorf("run chat subject: %w", err)
		}
		if detail.Run.ProjectID != projectID {
			return nil, fmt.Errorf("run %q does not belong to project %q", req.AboutID, projectID)
		}
	}
	scopes, err := s.resolveChatScopes(entry, req.DiagnosticScope)
	if err != nil {
		return nil, err
	}
	bugTargetID, err := chatBugTarget(projectID, scopes, req.BugTarget)
	if err != nil {
		return nil, err
	}

	limits := s.chatBudget(projCfg)
	if team != nil {
		limits = s.prototypeBudget(projCfg)
	}
	run := &runlog.Run{
		ID:                 runlog.GenerateRunID(),
		ProjectID:          projectID,
		Stage:              "chat",
		Mode:               "solo",
		StartedAt:          time.Now().UTC().Format(time.RFC3339),
		Stream:             true,
		Gate:               "none",
		Roster:             map[string]string{"consultant": req.Duckling},
		ContextScopes:      scopes,
		BugTargetProjectID: bugTargetID,
		Budget: runlog.BudgetState{Limit: runlog.BudgetLimits{
			USD: limits.MaxUSD, Tokens: limits.MaxTokens,
			Turns: limits.MaxTurns, WallclockS: limits.MaxWallclockS,
		}},
		// The subject rides the record: the runs list should say what a chat
		// was about without opening it.
		Note: strings.TrimSpace(fmt.Sprintf("chat about %s %s", req.AboutKind, req.AboutID)),
	}
	if team != nil {
		run.Roster = team
		run.Origin = "coordinator"
		run.Note = "chat about coordinator"
	}
	if req.AboutKind == "task" {
		run.TaskID = req.AboutID
	}
	setRunStatus(run, "running", time.Now())
	writer, err := runlog.NewWriter(entry.Path, run)
	if err != nil {
		return nil, err
	}
	runCtx, cancel := context.WithCancel(context.Background())
	rs := &runState{
		run: run, writer: writer, runDir: writer.RunDir(),
		projectPath: entry.Path, cancel: cancel, done: make(chan struct{}),
		tracker: budget.NewTracker(&limits),
	}
	// Abort must find either a queued turn it can withdraw or a worker it can
	// wait for. Keep the initial submission inside that decision boundary.
	if team != nil {
		rs.decisionMu.Lock()
		defer rs.decisionMu.Unlock()
	}
	s.attachWriter(rs, writer)
	s.runsMu.Lock()
	s.runs[run.ID] = rs
	s.runsMu.Unlock()

	writer.AppendEvent("run_start", map[string]interface{}{
		"stage": "chat", "mode": "solo", "task_id": run.TaskID,
		"about": req.AboutKind + " " + req.AboutID, "duckling": req.Duckling,
		"context_scopes": scopes, "bug_target_project_id": bugTargetID,
	})
	// The person's opening message, on the record like every turn after it.
	writer.AppendEvent("message", map[string]interface{}{
		"role": "human", "content": req.Message, "images": req.Images,
	})
	// Findings become inert amendment cards in the consultation. The event is
	// deliberately advisory: it does not invoke ProjectUpdate; that remains the
	// desktop person's explicit Apply click.
	if findings, doctorErr := s.configDoctorAt(entry.Path); req.AboutKind != "document" && doctorErr == nil {
		cfg, _ := config.LoadProject(filepath.Join(entry.Path, ".ducklab", "project.toml"))
		for _, finding := range findings {
			old := ""
			if cfg != nil {
				old, _ = config.ValueKey(cfg, finding.Key)
			}
			writer.AppendEvent("config_amendment", map[string]interface{}{
				"key": finding.Key, "old": old, "new": finding.Proposed, "why": finding.Reason,
			})
		}
	}

	// Read-only tools touch no tree: a chat may run beside anything.
	s.queue.submit(s, &queued{
		rs: rs, ctx: runCtx, parallel: true,
		exec: func(c context.Context) {
			s.executeChatTurn(c, rs, entry.Path, req.AboutKind, req.AboutID, req.Duckling, req.Images)
		},
	})
	// ChatStart must not hand callers the record the worker mutates. A
	// caller inspecting the returned run used to race budget publication in
	// the chat goroutine; the same alias made every later run mutation unsafe.
	return rs.snapshotRun(), nil
}

// ChatSend continues a paused conversation with the person's next message.
func (s *Service) ChatSend(ctx context.Context, runID, message string, imageSets ...[]string) (*runlog.Run, error) {
	var images []string
	if len(imageSets) > 0 {
		images = imageSets[0]
	}
	return s.ChatSendWith(ctx, runID, message, ChatSendOptions{Images: images})
}

// ChatSendOptions carries what may ride the person's next message.
type ChatSendOptions struct {
	// Images are screenshots shown only with the reply to this message.
	Images []string
	// Duckling, when set and different from the chat's consultant, switches
	// the consultant in the same act: the switch is recorded first and this
	// message — with its images — goes to the new duckling (B-513). The
	// screenshot that made the person switch must not be checked against the
	// blind duckling it was switching away from.
	Duckling string
	// Actor names who switched when it is not a person: "mcp:<client>".
	Actor string
}

// ChatSendWith continues a paused conversation, optionally on another duckling.
func (s *Service) ChatSendWith(ctx context.Context, runID, message string, opts ChatSendOptions) (*runlog.Run, error) {
	images := opts.Images
	if strings.TrimSpace(message) == "" {
		return nil, fmt.Errorf("say something")
	}
	rs, current, err := s.chatRun(runID)
	if err != nil {
		return nil, err
	}
	if current.Origin == "coordinator" {
		unlock, err := lockDecisionUnlessAccepting(rs, "reply")
		if err != nil {
			return nil, err
		}
		defer unlock()
	}
	if err := chatAtRest(current); err != nil {
		return nil, err
	}
	w, err := s.ensureWriter(rs)
	if err != nil {
		return nil, err
	}
	entry, err := s.entryFor(rs)
	if err != nil {
		return nil, err
	}

	about := strings.TrimPrefix(current.Note, "chat about ")
	kind, id, _ := strings.Cut(about, " ")
	duckling := current.Roster["consultant"]
	if current.Origin == "coordinator" {
		duckling = current.Roster["coordinator"]
		if opts.Duckling != "" || len(images) > 0 {
			return nil, fmt.Errorf("send text feedback to the seated coordinator")
		}
	}
	// The requested consultant, if any. Whether it is a CHANGE is decided
	// only under the run lock below: deciding it from this snapshot let a
	// concurrent switch to the same duckling (during the image check) be
	// recorded twice — a target→target event and a second divider.
	switchTo := strings.TrimSpace(opts.Duckling)
	if switchTo != "" {
		if _, err := s.ducklings.Get(config.DucklingID(switchTo)); err != nil {
			return nil, fmt.Errorf("invalid_request: %v", err)
		}
		duckling = switchTo
	}
	// Images are checked against the duckling that will answer — after a
	// switch, the new one. A refusal here changes nothing: no switch, no
	// message on the record.
	if err := s.validateChatImages(ctx, duckling, images); err != nil {
		return nil, err
	}

	runCtx, cancel := context.WithCancel(context.Background())
	rs.wmu.Lock()
	// Re-checked under the run lock: a switch or a second send may have
	// landed between the snapshot above and here.
	if err := chatAtRest(rs.run); err != nil {
		rs.wmu.Unlock()
		cancel()
		return nil, err
	}
	seated := rs.run.Roster["consultant"]
	if current.Origin == "coordinator" {
		seated = rs.run.Roster["coordinator"]
	}
	if seated != duckling && switchTo != "" {
		// Recorded only when the seat still differs, read under the lock.
		recordConsultantSwitch(rs, w, switchTo, opts.Actor)
	} else if seated != duckling {
		// The consultant changed after the images were validated for the
		// old one; refuse rather than send them to a duckling nobody checked.
		changed := rs.run.Roster["consultant"]
		rs.wmu.Unlock()
		cancel()
		return nil, fmt.Errorf("the consultant changed to %s while you were sending; send again", changed)
	}
	w.AppendEvent("message", map[string]interface{}{
		"role": "human", "content": message, "images": images,
	})
	rs.cancel = cancel
	rs.done = make(chan struct{})
	setRunStatus(rs.run, "running", time.Now())
	clearPending(rs.run)
	w.WriteState()
	rs.wmu.Unlock()
	out := rs.snapshotRun()
	s.queue.submit(s, &queued{
		rs: rs, ctx: runCtx, parallel: true,
		exec: func(c context.Context) { s.executeChatTurn(c, rs, entry.Path, kind, id, duckling, images) },
	})
	return out, nil
}

// ChatSwitch changes the chat's consultant duckling while the chat waits for
// the person (B-513). A screenshot needed eyes the current duckling did not
// have, and the only way out was ending the chat and losing its context.
//
// The next turn runs on the new duckling with the whole conversation: a
// chat's memory is its event log, replayed into every turn's prompt (see
// chatPromptFor), so nothing has to be migrated — only the seat changes.
//
// Refused while a reply is being written: that turn was dispatched to the
// old duckling with its prompt, and switching under it would either throw
// away paid work or put the new duckling's name on the old one's answer.
// Wait for the reply (or stop the chat), then switch.
func (s *Service) ChatSwitch(ctx context.Context, runID, duckling, actor string) (*runlog.Run, error) {
	duckling = strings.TrimSpace(duckling)
	if duckling == "" {
		return nil, fmt.Errorf("invalid_request: pick the duckling to switch to")
	}
	rs, current, err := s.chatRun(runID)
	if err != nil {
		return nil, err
	}
	if current.Origin == "coordinator" {
		return nil, fmt.Errorf("this session uses the project coordinator")
	}
	// The same check ChatStart makes: the duckling must exist in the fleet.
	if _, err := s.ducklings.Get(config.DucklingID(duckling)); err != nil {
		return nil, fmt.Errorf("invalid_request: %v", err)
	}
	if err := chatAtRest(current); err != nil {
		return nil, err
	}
	w, err := s.ensureWriter(rs)
	if err != nil {
		return nil, err
	}
	rs.wmu.Lock()
	if err := chatAtRest(rs.run); err != nil {
		rs.wmu.Unlock()
		return nil, err
	}
	if rs.run.Roster["consultant"] == duckling {
		// Already seated: nothing changed, so nothing goes on the record.
		rs.wmu.Unlock()
		return rs.snapshotRun(), nil
	}
	recordConsultantSwitch(rs, w, duckling, actor)
	if err := w.WriteState(); err != nil {
		rs.wmu.Unlock()
		return nil, err
	}
	rs.wmu.Unlock()
	return rs.snapshotRun(), nil
}

// chatRun finds a chat run by id and snapshots it.
func (s *Service) chatRun(runID string) (*runState, *runlog.Run, error) {
	s.runsMu.RLock()
	rs, ok := s.runs[runID]
	s.runsMu.RUnlock()
	if !ok {
		return nil, nil, fmt.Errorf("run %q not found", runID)
	}
	current := rs.snapshotRun()
	if current.Stage != "chat" {
		return nil, nil, fmt.Errorf("%s is a %s run, not a chat", runID, current.Stage)
	}
	return rs, current, nil
}

// chatAtRest says whether the chat is waiting for the person, and if not,
// why not in words the composer can show.
func chatAtRest(run *runlog.Run) error {
	if run.Status == "paused" && run.PendingKind == "chat" {
		return nil
	}
	if run.Status == "running" || run.Status == "queued" {
		return fmt.Errorf("the consultant is still answering; wait for its reply, then try again (status %s)", run.Status)
	}
	return fmt.Errorf("the chat is not waiting for you (status %s)", run.Status)
}

// recordConsultantSwitch moves the consultant seat and records who moved it.
// The caller holds rs.wmu. The roster map is replaced, never mutated: a
// snapshot handed out earlier must not change under its reader.
func recordConsultantSwitch(rs *runState, w *runlog.Writer, to, actor string) {
	if strings.TrimSpace(actor) == "" {
		actor = "human"
	}
	from := rs.run.Roster["consultant"]
	roster := cloneStringMap(rs.run.Roster)
	if roster == nil {
		roster = map[string]string{}
	}
	roster["consultant"] = to
	rs.run.Roster = roster
	w.AppendEvent("consultant_switched", map[string]interface{}{
		"from": from, "to": to, "actor": actor,
	})
}

// ChatEnd closes a conversation as what it was: finished, not failed. Abort
// was the only exit, and a consultation that did its job ended ABORTED on
// the record — a word that means the person gave up on it.
func (s *Service) ChatEnd(ctx context.Context, runID string) (*runlog.Run, error) {
	s.runsMu.RLock()
	rs, ok := s.runs[runID]
	s.runsMu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("run %q not found", runID)
	}
	current := rs.snapshotRun()
	if current.Origin == "coordinator" {
		unlock, err := lockDecisionUnlessAccepting(rs, "end")
		if err != nil {
			return nil, err
		}
		defer unlock()
		current = rs.snapshotRun()
	}
	if current.Stage != "chat" {
		return nil, fmt.Errorf("%s is a %s run, not a chat", runID, current.Stage)
	}
	if current.Status != "paused" || current.PendingKind != "chat" {
		return nil, fmt.Errorf("the chat is not at rest (status %s); wait for the reply or abort", current.Status)
	}
	w, err := s.ensureWriter(rs)
	if err != nil {
		return nil, err
	}
	rs.wmu.Lock()
	setRunStatus(rs.run, "done", time.Now())
	rs.run.Resolution = "ended by human"
	rs.run.EndedAt = time.Now().UTC().Format(time.RFC3339)
	clearPending(rs.run)
	w.AppendEvent("human", map[string]interface{}{"action": "end_chat"})
	w.AppendEvent("run_end", map[string]interface{}{"verdict": ""})
	if err := w.WriteState(); err != nil {
		rs.wmu.Unlock()
		return nil, err
	}
	rs.wmu.Unlock()
	return rs.snapshotRun(), nil
}

// executeChatTurn runs ONE consultant reply: dossier + conversation so far +
// the person's last message, with read-only tools, then pauses for the next.
func (s *Service) executeChatTurn(ctx context.Context, rs *runState, projectRoot, aboutKind, aboutID, ducklingID string, images []string) {
	defer recoverRun(rs)
	defer close(rs.done)

	projCfg, err := config.LoadProject(filepath.Join(projectRoot, ".ducklab", "project.toml"))
	if err != nil {
		s.failRun(rs, fmt.Errorf("load project config: %w", err))
		return
	}
	tracker := rs.tracker
	if tracker == nil {
		// No tracker in memory means the engine restarted under this chat:
		// its record holds the ceilings set at ChatStart (or lifted since)
		// and what it already spent. Rebuilding from defaults reset the
		// ledger to zero at the next message — the resume-doubles-budget
		// class (review of #176). Only a record with no ceilings at all, from
		// before ChatStart recorded them, falls back to the defaults.
		limitsValue := s.chatBudget(projCfg)
		limits, resumed := resumedTracker(rs.snapshotRun(), &limitsValue)
		tracker = resumed
		recordLimits(rs, limits)
		rs.setTracker(tracker)
	}
	if rs.snapshotRun().Origin == "coordinator" {
		s.coordinatePrototype(ctx, rs, projCfg, tracker)
		return
	}
	readScopes, scopeEvidence, err := s.chatReadScopes(rs.run)
	if err != nil {
		s.failRun(rs, err)
		return
	}
	bugRoot, bugName, err := s.chatBugTarget(rs.run)
	if err != nil {
		s.failRun(rs, err)
		return
	}
	ectx := &tools.ExecContext{
		ProjectRoot:          projectRoot,
		ReadScopes:           readScopes,
		BugReportRoot:        bugRoot,
		BugReportProjectID:   rs.run.BugTargetProjectID,
		BugReportProjectName: bugName,
		RunID:                rs.run.ID,
		Autonomy:             config.AutonomyGuarded,
		ShellPolicy:          projCfg.Shell,
		// Without this, skill_list shows only the project's skills: the
		// global directory lives outside every project root and the fs
		// tools rightly cannot reach it — the consultant asked about the
		// machine's recipes and truthfully saw none (the same blind spot
		// the stage ectx had).
		GlobalSkillsDir: globalSkillsDir(),
	}
	rs.writer.AppendEvent("diagnostic_scopes", map[string]interface{}{
		"scopes": scopeEvidence, "bug_target_project_id": rs.run.BugTargetProjectID,
	})
	// The consultant advises about the team; it reads the resolver, not
	// project.toml guesses.
	ectx.OnRosterRead = func(ctx context.Context) (string, error) {
		return s.rosterSummary(ctx, rs.run.ProjectID)
	}
	cache := &loopCache{
		svc: s, tracker: tracker,
		writer:  s.llmWriter(rs, tracker),
		capLift: rs.capLifted.Load,
		loops:   map[config.DucklingID]*agent.Loop{},
	}
	s.attachStreaming(rs, cache)

	prompt := s.chatPromptFor(ctx, rs, projectRoot, aboutKind, aboutID)

	loop, err := cache.get(ctx, config.DucklingID(ducklingID))
	if err != nil {
		s.failRun(rs, err)
		return
	}
	turnNo := chatTurnCount(rs)
	turnCaps := s.resolveTurnCaps("chat", 0)
	consultantCap := strategy.CapFor(turnCaps.Caps, config.RoleConsultant, 12)
	if len(images) > 0 {
		rs.writer.AppendEvent("warning", map[string]interface{}{
			"detail": fmt.Sprintf("%d screenshot(s) shown to the consultant", len(images)),
		})
	}
	rs.writer.AppendEvent("turn_start", map[string]interface{}{
		"round": turnNo, "turn": 0, "role": "consultant", "duckling": ducklingID,
	})
	belt := strings.Split(chatToolbelt, ",")
	providerID := string(loop.Duckling.Provider)
	if err := s.queue.acquireProvider(ctx, s, providerID, rs.run.ID); err != nil {
		s.failRun(rs, err)
		return
	}
	outcome, terr := func() (*agent.Outcome, error) {
		defer s.queue.releaseProvider(providerID, rs.run.ID)
		return agent.RunTurn(ctx, loop, &agent.Turn{
			Role: config.RoleConsultant, Duckling: config.DucklingID(ducklingID),
			Prompt: prompt, Toolbelt: belt, Contract: "freeform",
			MaxTurns: consultantCap, MaxTurnsRequested: consultantCap,
			MaxTurnsSource: strategy.CapSourceFor(turnCaps.Sources, config.RoleConsultant, "script default"),
			Persona:        "consultant", Images: images,
			Round: turnNo, Index: 0,
		}, ectx)
	}()
	recordSpend(rs, tracker)
	s.publishSpend(rs, tracker)
	if terr != nil {
		if outcome != nil && strings.TrimSpace(outcome.Text) != "" {
			// A partial answer is still an answer worth reading.
			rs.writer.AppendEvent("message", map[string]interface{}{
				"round": turnNo, "turn": 0, "role": "consultant",
				"duckling": ducklingID, "content": outcome.Text,
			})
		}
		s.failRun(rs, terr)
		return
	}
	rs.writer.AppendEvent("message", map[string]interface{}{
		"round": turnNo, "turn": 0, "role": "consultant",
		"duckling": ducklingID, "content": outcome.Text,
	})
	rs.writer.AppendEvent("turn_end", map[string]interface{}{
		"round": turnNo, "turn": 0, "role": "consultant",
	})

	rs.wmu.Lock()
	setRunStatus(rs.run, "paused", time.Now())
	rs.run.PendingKind = "chat"
	rs.run.PendingSince = time.Now().UTC().Format(time.RFC3339)
	rs.writer.AppendEvent("human_needed", map[string]interface{}{"kind": "chat"})
	rs.writer.WriteState()
	rs.wmu.Unlock()
}

// chatBudget resolves the durable spend ceilings before the worker starts.
// Chat wallclock remains uncapped: its clock includes the person's thinking
// time between messages, while tokens, turns and dollars measure real work.
func (s *Service) chatBudget(projCfg *config.Project) budget.Budget {
	limits := projectBudget(budget.Budget{
		MaxUSD: projCfg.Budget.MaxUSD, MaxTokens: int64(s.cfg.Defaults.Budget.MaxTokens),
		MaxTurns: s.cfg.Defaults.Budget.MaxTurns,
	}, projCfg.Budget)
	limits.MaxWallclockS = 0
	return limits
}

func (s *Service) resolveChatScopes(subject *registry.ProjectEntry, requested string) ([]runlog.ContextScope, error) {
	requested = strings.TrimSpace(requested)
	if requested == "" {
		requested = chatScopeSubject
	}
	if requested != chatScopeSubject && requested != chatScopeSubjectHarness {
		return nil, fmt.Errorf("unknown diagnostic_scope %q (available: subject, subject+harness)", requested)
	}
	scopes := []runlog.ContextScope{{
		Name: chatScopeSubject, ProjectID: subject.ID, Project: subject.Name, Revision: projectRevision(subject.Path),
	}}
	if requested == chatScopeSubject {
		return scopes, nil
	}
	s.cfgMu.RLock()
	harnessID := strings.TrimSpace(s.cfg.Diagnostics.HarnessProjectID)
	s.cfgMu.RUnlock()
	if harnessID == "" {
		return nil, fmt.Errorf("subject+harness diagnostics require a harness project in Settings → Engine")
	}
	harness, err := s.registry.Get(harnessID)
	if err != nil || harness.Missing {
		return nil, fmt.Errorf("configured harness project %q is unavailable; select a registered project in Settings → Engine", harnessID)
	}
	if harness.ID == subject.ID {
		return nil, fmt.Errorf("the subject is already the configured harness project; use diagnostic_scope=subject")
	}
	scopes = append(scopes, runlog.ContextScope{
		Name: "harness", ProjectID: harness.ID, Project: harness.Name, Revision: projectRevision(harness.Path),
	})
	return scopes, nil
}

func chatBugTarget(subjectID string, scopes []runlog.ContextScope, requested string) (string, error) {
	requested = strings.TrimSpace(requested)
	if requested == "" || requested == chatScopeSubject {
		return subjectID, nil
	}
	if requested != "harness" {
		return "", fmt.Errorf("unknown bug_target %q (available: subject, harness)", requested)
	}
	for _, scope := range scopes {
		if scope.Name == "harness" {
			return scope.ProjectID, nil
		}
	}
	return "", fmt.Errorf("bug_target=harness requires diagnostic_scope=subject+harness")
}

func projectRevision(root string) string {
	sha, err := vcs.New(root).HeadSHA()
	if err != nil {
		return "unversioned"
	}
	return strings.TrimSpace(sha)
}

func (s *Service) chatReadScopes(run *runlog.Run) (map[string]tools.ReadScope, []map[string]string, error) {
	scopes := map[string]tools.ReadScope{}
	evidence := make([]map[string]string, 0, len(run.ContextScopes))
	for _, recorded := range run.ContextScopes {
		entry, err := s.registry.Get(recorded.ProjectID)
		if err != nil || entry.Missing {
			return nil, nil, fmt.Errorf("diagnostic scope %q project %q is no longer available", recorded.Name, recorded.ProjectID)
		}
		current := projectRevision(entry.Path)
		evidence = append(evidence, map[string]string{
			"name": recorded.Name, "project_id": entry.ID, "project": entry.Name,
			"revision_at_start": recorded.Revision, "revision_now": current,
		})
		if recorded.Name != chatScopeSubject {
			scopes[recorded.Name] = tools.ReadScope{
				ProjectRoot: entry.Path, DocsRoot: entry.Path, ProjectID: entry.ID,
				Name: entry.Name, Revision: current,
			}
		}
	}
	return scopes, evidence, nil
}

func (s *Service) chatBugTarget(run *runlog.Run) (string, string, error) {
	id := strings.TrimSpace(run.BugTargetProjectID)
	if id == "" || id == run.ProjectID {
		return "", "", nil
	}
	entry, err := s.registry.Get(id)
	if err != nil || entry.Missing {
		return "", "", fmt.Errorf("bug destination project %q is no longer available", id)
	}
	allowed := false
	for _, scope := range run.ContextScopes {
		if scope.ProjectID == id {
			allowed = true
			break
		}
	}
	if !allowed {
		return "", "", fmt.Errorf("bug destination %q is outside this chat's recorded scopes", id)
	}
	return entry.Path, entry.Name, nil
}

// chatTurnCount numbers the consultant's replies so each lands in its own
// lane block.
func chatTurnCount(rs *runState) int {
	events, err := runlog.ReadEvents(rs.runDir)
	if err != nil {
		return 1
	}
	n := 1
	for _, e := range events {
		if e.Type == "turn_end" {
			n++
		}
	}
	return n
}

// chatPromptFor assembles the dossier and the conversation so far.
func (s *Service) chatPromptFor(ctx context.Context, rs *runState, projectRoot, aboutKind, aboutID string) string {
	var b strings.Builder

	b.WriteString("## The subject of this conversation\n\n")
	switch aboutKind {
	case "ducklab":
		// The harness itself. The guide rail answers WHAT is next; this chat
		// is where the person asks WHY — with the concepts in the dossier
		// and the project's live state beside them, so "what should I do
		// now?" gets the same answer the rail computes, explained.
		b.WriteString(harnessDossier)
		b.WriteString("\n### This project right now\n\n")
		if steps, err := s.ProjectNext(ctx, rs.run.ProjectID); err == nil {
			b.WriteString("The engine's own suggested next steps, in order:\n")
			for _, st := range steps {
				fmt.Fprintf(&b, "- %s — %s\n", st.Action, st.Reason)
			}
		}
		if tasks, err := s.TaskList(ctx, rs.run.ProjectID); err == nil {
			byStatus := map[string]int{}
			for _, t := range tasks {
				byStatus[t.Status]++
			}
			fmt.Fprintf(&b, "\nTasks: %d total (%v)\n", len(tasks), byStatus)
		}
		if bugs, err := s.BugList(ctx, rs.run.ProjectID, false); err == nil && len(bugs) > 0 {
			fmt.Fprintf(&b, "Bugs on the board: %d\n", len(bugs))
		}
	case "bug":
		if list, err := s.BugList(ctx, rs.run.ProjectID, false); err == nil {
			for _, report := range list {
				if report.ID != aboutID {
					continue
				}
				fmt.Fprintf(&b, "Bug %s [%s, %s]: %s\n\n%s\n", report.ID, report.Severity, report.Status, report.Title, report.Body)
				fmt.Fprintf(&b, "\n### Engine lifecycle truth\n\nLegal next statuses: %s.\n", strings.Join(statusStrings(report.Next), ", "))
				switch {
				case report.TaskID != "":
					fmt.Fprintf(&b, "Promotion is unavailable: this bug is currently bound to task %s, and the engine refuses a second promotion while that binding is live.\n", report.TaskID)
				case report.Status == bug.Triaged:
					b.WriteString("Promotion is available because the bug is triaged and has no current task binding.\n")
				default:
					fmt.Fprintf(&b, "Promotion is unavailable while the bug is %s; it must be triaged with no current task binding.\n", report.Status)
				}
				if steps, stepErr := s.ProjectNext(ctx, rs.run.ProjectID); stepErr == nil {
					for _, step := range steps {
						if step.Ref == report.ID || containsExactString(step.Refs, report.ID) {
							fmt.Fprintf(&b, "Engine guide action: %s — %s\n", step.Action, step.Reason)
						}
					}
				}
				if report.TaskID != "" {
					fmt.Fprintf(&b, "\nFix task: %s", report.TaskID)
					// The fix runs, newest first: what was actually done.
					if runs, rErr := s.RunList(ctx, RunFilter{ProjectID: rs.run.ProjectID}); rErr == nil {
						for _, r := range runs {
							if r.TaskID == report.TaskID {
								fmt.Fprintf(&b, "\n- run %s: %s %s %s (accepted=%v, commit=%.8s)",
									r.ID, r.Stage, r.Status, r.Verdict, r.Accepted, r.CommitSHA)
							}
						}
					}
					b.WriteString("\n")
				}
			}
		}
		s.appendPriorConsultations(ctx, &b, rs, aboutKind, aboutID)
	case "task":
		b.WriteString(s.buildTaskPrompt(ctx, rs.run.ProjectID, projectRoot, aboutID))
		if runs, rErr := s.RunList(ctx, RunFilter{ProjectID: rs.run.ProjectID}); rErr == nil {
			b.WriteString("\n### Its runs\n")
			for _, r := range runs {
				if r.TaskID == aboutID {
					fmt.Fprintf(&b, "- run %s: %s %s %s (accepted=%v)\n", r.ID, r.Stage, r.Status, r.Verdict, r.Accepted)
				}
			}
		}
	case "run":
		// The door was opened from this exact record. Put the same bounded,
		// authoritative summary exposed by run_read into the first prompt so a
		// small consultant can explain immediately, while retaining run_read for
		// follow-up investigation.
		contextTokens := 0
		if consultant, err := s.ducklings.Get(config.DucklingID(rs.run.Roster["consultant"])); err == nil {
			contextTokens = consultant.Caps.ContextTokens
		}
		dossierBytes := runChatDossierBytes(contextTokens)
		if summary, err := tools.ReadRunSummaryForPrompt(projectRoot, aboutID, dossierBytes); err == nil {
			b.WriteString(summary)
			if detail, detailErr := s.RunGet(ctx, aboutID); detailErr == nil {
				pending := detail.Run.PendingKind
				if pending == "" {
					pending = "none"
				}
				next := "none"
				if len(detail.Run.Next) > 0 {
					next = strings.Join(detail.Run.Next, ", ")
				}
				fmt.Fprintf(&b, "\n### Legal state now\n\npending: %s · next: %s\n", pending, next)
				if detail.Run.TaskID != "" {
					taskPrompt := s.buildTaskPrompt(ctx, rs.run.ProjectID, projectRoot, detail.Run.TaskID)
					if len(taskPrompt) > dossierBytes {
						taskPrompt = firstN(taskPrompt, dossierBytes) + "\n[task context truncated; use task_read for the complete contract]"
					}
					b.WriteString("\n### Task context\n\n" + taskPrompt + "\n")
				}
			}
			b.WriteString("\nUse this record as evidence. Distinguish the root cause from downstream symptoms, and recommend actions the person can take in Ducklab; do not claim the run can be resumed or accepted unless its recorded state permits it.\n")
		} else {
			fmt.Fprintf(&b, "Run %s could not be loaded: %v\n", aboutID, err)
		}
	case "document":
		if node, walkErr := s.TraceShow(ctx, rs.run.ProjectID, aboutID); walkErr == nil {
			fmt.Fprintf(&b, "%s %s: %s\n", node.Kind, node.ID, node.Title)
			if len(node.Up) > 0 {
				label := "Implements"
				if node.Kind == "requirement" {
					label = "Originates from"
				}
				fmt.Fprintf(&b, "%s: %s\n", label, strings.Join(node.Up, ", "))
			}
			if len(node.Down) > 0 {
				label := "Implemented by"
				if node.Kind == "intent" {
					label = "Refined into"
				}
				fmt.Fprintf(&b, "%s: %s\n", label, strings.Join(node.Down, ", "))
			}
			kind := artifact.KindPlan
			if strings.HasPrefix(aboutID, "INT-") {
				kind = artifact.KindIntent
			} else if strings.HasPrefix(aboutID, "REQ-") {
				kind = artifact.KindRequirements
			} else if strings.HasPrefix(aboutID, "SPEC-") {
				kind = artifact.KindSpec
			}
			if document, loadErr := artifact.Load(projectRoot, kind); loadErr == nil && document.Section(aboutID) != nil {
				section := document.Section(aboutID)
				fmt.Fprintf(&b, "\n### Approved content\n\n%s\n", section.Body)
			}
			b.WriteString("\n### Related document chain\n")
			for _, relatedID := range append(append([]string{}, node.Up...), node.Down...) {
				if related, relatedErr := s.TraceShow(ctx, rs.run.ProjectID, relatedID); relatedErr == nil {
					fmt.Fprintf(&b, "- %s %s: %s", related.Kind, related.ID, related.Title)
					if len(related.Down) > 0 {
						fmt.Fprintf(&b, " → %s", strings.Join(related.Down, ", "))
					}
					b.WriteString("\n")
				}
			}
		} else {
			fmt.Fprintf(&b, "Document section %s could not be loaded: %v\n", aboutID, walkErr)
		}
	}

	if len(rs.run.ContextScopes) > 1 {
		fmt.Fprintf(&b, "\n## Diagnostic boundary\n\nThis consultation may compare the subject project with the Ducklab harness that executed it. Engine binary: `%s`.\n", build.Provenance())
		for _, scope := range rs.run.ContextScopes {
			fmt.Fprintf(&b, "- `%s`: %s (%s), revision at chat start `%s`\n", scope.Name, scope.Project, scope.ProjectID, scope.Revision)
		}
		b.WriteString("Use `scope: harness` with read-only file, search, git, artifact, task, run, or bug tools to inspect Ducklab. Omit scope to inspect the subject. Never infer a Ducklab defect merely because project code failed: classify the cause as project code, project configuration, model/provider, Ducklab harness, or inconclusive, and cite evidence from the relevant scope.\n")
	}
	if rs.run.BugTargetProjectID != "" {
		target := rs.run.BugTargetProjectID
		targetScope := chatScopeSubject
		for _, scope := range rs.run.ContextScopes {
			if scope.ProjectID == target {
				target = scope.Project + " (" + scope.ProjectID + ")"
				targetScope = scope.Name
				break
			}
		}
		fmt.Fprintf(&b, "\nBug filing destination fixed by the human for this chat: %s. `bug_file` cannot redirect it. Before filing, check duplicates with `bug_read` in `%s` scope.\n", target, targetScope)
	}

	// Configuration is a first-class consultant dossier: doctor findings are
	// deterministic and read-only, while the loaded config supplies the current
	// values a proposal must preserve as its "old" value.
	if cfg, err := config.LoadProject(filepath.Join(projectRoot, ".ducklab", "project.toml")); aboutKind != "document" && err == nil {
		// This deliberately names only project-scoped, non-secret settings. Never
		// serialize the config struct: provider/environment credentials may grow in it.
		fmt.Fprintf(&b, "\n## Current project configuration\n\n[verify] mode=%q tests=%q link_deps=%q\n[remote] name=%q fetch_on_open=%t allow_mcp_verbs=%q\n[github] pr_base=%q pr_draft=%t pr_tool=%q pr_body_by_scribe=%t\n[shell] allow_prefixes=%q deny=%q\n[git] protected_paths=%q\n", cfg.Verify.Mode, cfg.Verify.Tests, cfg.Verify.LinkDeps, cfg.Remote.Name, cfg.Remote.FetchOnOpen, cfg.Remote.AllowMCPVerbs, cfg.GitHub.PRBase, cfg.GitHub.PRDraft, cfg.GitHub.PRTool, cfg.GitHub.PRBodyByScribe, cfg.Shell.AllowPrefixes, cfg.Shell.Deny, cfg.Git.ProtectedPaths)
	}
	if findings, err := s.configDoctorAt(projectRoot); aboutKind != "document" && err == nil && len(findings) > 0 {
		b.WriteString("\n## Configuration findings (priority order)\n\n")
		for i, f := range findings {
			fmt.Fprintf(&b, "%d. `%s`: propose `%s` — %s\n", i+1, f.Key, f.Proposed, f.Reason)
		}
	}

	// The conversation so far, replayed from the record — a chat's memory IS
	// its event log, so an engine restart loses nothing.
	events, _ := runlog.ReadEvents(rs.runDir)
	b.WriteString("\n## The conversation so far\n\n")
	writeChatTranscript(&b, events, rs.run.Roster["consultant"])
	b.WriteString("Reply to the human's last message.")
	return b.String()
}

// writeChatTranscript replays the conversation into the next prompt.
//
// The consultant can change mid-conversation (B-513), so a reply is "YOU"
// only when the duckling answering now wrote it; an earlier consultant's
// replies keep that consultant's name, and the switch itself is said where
// it happened. Screenshots ride ONLY the reply to their own message — the
// current one's are attached to this request — so an earlier message says
// that it had images instead of re-sending them: re-sending would grow every
// turn by megabytes, and a text-only duckling must never receive one.
func writeChatTranscript(b *strings.Builder, events []*runlog.Event, current string) {
	lastHuman := -1
	for i, e := range events {
		if e.Type == "message" && fmt.Sprint(e.Data["role"]) == "human" {
			lastHuman = i
		}
	}
	for i, e := range events {
		switch e.Type {
		case "consultant_switched":
			from, _ := e.Data["from"].(string)
			to, _ := e.Data["to"].(string)
			// Who switched is provenance: an operator's switch is not the
			// person's intent, and the next model must not be told it was.
			actor, _ := e.Data["actor"].(string)
			by := runlog.ActorPhrase(actor)
			if to == current {
				fmt.Fprintf(b, "[Here %s switched the consultant from %s to you (%s). Continue the same conversation; the earlier replies were %s's.]\n\n", by, from, to, from)
			} else {
				fmt.Fprintf(b, "[Here %s switched the consultant from %s to %s.]\n\n", by, from, to)
			}
		case "message":
			role := fmt.Sprintf("%v", e.Data["role"])
			content := fmt.Sprintf("%v", e.Data["content"])
			if role == "human" {
				b.WriteString("HUMAN: " + content + "\n")
				if n := chatImageCount(e.Data["images"]); n > 0 {
					if i == lastHuman {
						fmt.Fprintf(b, "[%d screenshot(s) attached to this message are shown to you with it.]\n", n)
					} else {
						fmt.Fprintf(b, "[%d screenshot(s) were attached to this message and shown only with the reply to it; they are not re-sent. Ask the person to attach them again if you need to see them.]\n", n)
					}
				}
				b.WriteString("\n")
				continue
			}
			by, _ := e.Data["duckling"].(string)
			if by != "" && by != current {
				b.WriteString("EARLIER CONSULTANT (" + by + "): " + firstN(content, 4000) + "\n\n")
			} else {
				b.WriteString("YOU: " + firstN(content, 4000) + "\n\n")
			}
		}
	}
}

func chatImageCount(v interface{}) int {
	switch images := v.(type) {
	case []interface{}:
		return len(images)
	case []string:
		return len(images)
	}
	return 0
}

func statusStrings(statuses []bug.Status) []string {
	out := make([]string, 0, len(statuses))
	for _, status := range statuses {
		out = append(out, string(status))
	}
	return out
}

func containsExactString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// appendPriorConsultations gives a new consultant the decisions and failed
// advice already recorded about the same subject. A model should not require a
// person to remember a run id, nor spend its first turn rediscovering chats the
// engine can identify deterministically.
func (s *Service) appendPriorConsultations(ctx context.Context, b *strings.Builder, current *runState, aboutKind, aboutID string) {
	if strings.TrimSpace(aboutID) == "" {
		return
	}
	runs, err := s.RunList(ctx, RunFilter{ProjectID: current.run.ProjectID})
	if err != nil {
		return
	}
	type consultation struct {
		id, started, human, consultant string
	}
	var prior []consultation
	subject := "chat about " + aboutKind + " " + aboutID
	for _, run := range runs {
		if run.ID == current.run.ID || run.Stage != "chat" {
			continue
		}
		detail, detailErr := s.RunGet(ctx, run.ID)
		if detailErr != nil {
			continue
		}
		matched := strings.Contains(run.Note, subject)
		item := consultation{id: run.ID, started: run.StartedAt}
		for _, event := range detail.Events {
			if event.Type != "message" {
				continue
			}
			content, _ := event.Data["content"].(string)
			role, _ := event.Data["role"].(string)
			if strings.Contains(content, aboutID) {
				matched = true
			}
			switch role {
			case "human":
				item.human = content
			case "consultant":
				item.consultant = content
			}
		}
		if matched {
			prior = append(prior, item)
			if len(prior) == 3 {
				break
			}
		}
	}
	if len(prior) == 0 {
		return
	}
	b.WriteString("\n### Prior consultations about this subject\n\n")
	for _, item := range prior {
		fmt.Fprintf(b, "- %s (%s)\n", item.id, item.started)
		if item.human != "" {
			fmt.Fprintf(b, "  - Human's last reply: %s\n", firstN(item.human, 600))
		}
		if item.consultant != "" {
			fmt.Fprintf(b, "  - Last suggested next step / consultant answer: %s\n", firstN(item.consultant, 1000))
		}
	}
	b.WriteString("Use these transcripts as evidence. Do not repeat advice that the transcript records as tried and unsuccessful. If the engine facts above do not verify a UI path, say that you cannot verify it instead of asserting that it exists.\n")
}

// Reserve roughly one sixteenth of the chosen consultant's context for each
// bounded dossier section (run record and, when present, task contract; the
// combined allowance is therefore about one eighth). Four bytes per token is
// the conservative text estimate. The floor keeps tiny/unknown declarations
// useful; the ceiling prevents a large remote model from turning either
// section into an event-log or document dump.
func runChatDossierBytes(contextTokens int) int {
	if contextTokens <= 0 {
		contextTokens = 32768
	}
	bytes := contextTokens / 4
	if bytes < 4096 {
		return 4096
	}
	if bytes > 32768 {
		return 32768
	}
	return bytes
}

// harnessDossier is what a consultant needs to explain Ducklab itself —
// embedded, because the chat must work offline and the answer must describe
// THIS binary, not whatever a model remembers about tools in general. Kept
// deliberately conceptual: the live half of the dossier (the guide's steps,
// the task and bug counts) is assembled beside it at chat time.
const harnessDossier = `You are answering questions about ducklab, the harness this chat runs in.
What follows is the authoritative description; prefer it over anything you
believe about other tools.

Ducklab is a full-cycle software development harness where multiple models
("ducklings" — local endpoints or API providers, mixed freely) hold real
roles under engineering discipline. Its laws:

- The cycle: intake (or adopt, for existing code) -> requirements -> spec ->
  plan -> tasks -> test-first builds -> review -> bugs -> release. Documents
  are drafted by model councils and APPROVED BY THE HUMAN; nothing is
  written into the approved set without a person accepting it.
- Review's light exit: a small, NON-CORE change amends the plan directly
  (the Cycle plan tab's "Amend the plan", or plan_extend) — one to three
  tasks, no redesign. Tasks no spec section covers wear a spec-debt marker;
  a one-click settle run (Cycle spec tab, or spec_settle) teaches the spec
  what was built and the markers come off on accept. Changes that alter what
  the product IS still go through a brief.
- Test-first: for a task, a model writes the failing test first; it lands
  red and is committed; the build then runs against it. The chain is one
  authorization.
- Roles are enforced by construction: a reviewer's toolbelt cannot write
  files; a tournament's judge reads anonymized candidates; the implementer's
  reasoning is never shown to the reviewer (independent second reading).
- The gate is deterministic: the project's verify command decides green or
  red. No model grades its own work. A run without an executable gate says
  UNVERIFIED and always waits for the human.
- Modes: solo (one implementer), pair (implementer + reviewer), tournament
  (contestants + blind judge), split (parallel subtasks). Documents use
  councils (drafter + critics).
- Budgets: tokens, dollars, turns and wallclock per run, attributed per
  model, visible live. Any cap can be lifted mid-run (one-way, recorded).
  No error discards work: budget death pauses the run resumable.
- Everything is on the record: events, every model call, diffs, verdicts,
  human decisions — replayable from disk.
- The guide rail (left edge) shows the engine's computed next steps for the
  project. It is the same introspection you are being given below.

Where things live in the UI: Now (the inbox: what needs the person), Work
(task board, bug board), Cycle (the documents and their stages), Records
(runs, reports, reviews, releases), the header (launch/stop the app under
development), Settings (sub-menu: your team, ducklings & providers,
budgets & limits, autopilot & autonomy, appearance, engine).

THE PATH FROM AN IDEA TO A RELEASE — walk a first-time user through these
steps IN ORDER, one at a time, checking the project state below to see
where they actually are. Never dump the whole list; meet them at their
step.

1. A place to work: a ducklab project is a git repository. Projects (in
   Settings) registers an existing one or initializes a new folder. Nothing
   runs without a repo — every change lands as a commit a person accepted.
2. A team: at least one provider (Settings -> ducklings & providers; an
   OpenRouter key via environment variable, or any local OpenAI-compatible
   endpoint) and at least one duckling on it. "Your team" seats them per
   mode and sets the default modes runs open with.
3. Say what you want to build (intake): from the guide rail or Cycle,
   describe the idea in plain words — "a fitness tracker where I log
   workouts and see progress". A council drafts the requirements; the
   person reads and approves them at the gate in Now. Approval is editing
   power: request changes in plain words instead of accepting, and the
   council revises.
4. Spec, then plan, the same way: each is drafted from the previous
   document and approved by the person. The plan lands as milestones and
   tasks on the Work board, each task carrying its acceptance criteria.
5. The verify gate — the single most important setting: the project's
   .ducklab/project.toml [verify] section must hold a real test command
   (pytest, npm test…). Green/red from that command is what "done" MEANS
   here; without it every run ends UNVERIFIED and waits for a human eye.
   The [run] command is what the header's Launch button starts.
6. Build the first task: the guide rail names the next buildable task.
   Test first writes a failing test that pins the acceptance criteria — it
   lands red, is committed, and the build chains against it. Gate green
   plus reviewer approval reaches the person as an accept decision, with
   the diff and the committed test in front of them. Accept commits.
7. Repeat: the rail always knows the next step. Runs live in Now while
   they need someone and in Records -> Runs forever after.
8. Bugs: File a bug on the bug board (or ask this chat to, explicitly).
   Triage classifies (one bug from its panel, all open from the list
   header), promote turns a report into a task, and the loop above fixes
   it. A fixed bug waits for the person to mark it verified.
9. Autopilot (optional, later): the switch in the rail drives the guide's
   own next steps unattended — test-first and build only, yolo, capped by
   tasks-per-activation and consecutive failures (Settings -> autopilot).
   Every human gate still stops it: documents, dissent, UNVERIFIED, money.
10. Release: Records -> Releases -> "Draft a release" collects everything
    accepted since the last tag and a scribe writes the notes; the person
    approves them (it is a run in Now), then Cut tags the version.

You have read tools (files, tasks, bugs, artifacts, git, and the run
history: run_list to trace a task's attempts, run_read for one run's
verdicts, gates and how it ended) — use them to answer from THIS project's
reality, not from generalities. "Why did X fail?" is answered by reading
the run record, not by guessing. You may file a bug only when the human
explicitly asks.

When the human asks "what should I do next", ground your answer in the
project state below. When they ask "why does ducklab do X", answer from
the laws above, plainly. When they are lost, find their place on the path
above and give them exactly the next step.
`
