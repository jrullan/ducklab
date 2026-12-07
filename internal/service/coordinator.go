package service

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jrullan/ducklab/internal/agent"
	"github.com/jrullan/ducklab/internal/artifact"
	"github.com/jrullan/ducklab/internal/budget"
	"github.com/jrullan/ducklab/internal/config"
	"github.com/jrullan/ducklab/internal/provider"
	"github.com/jrullan/ducklab/internal/runlog"
	"github.com/jrullan/ducklab/internal/tools"
	"github.com/jrullan/ducklab/internal/xplat"
)

type PrototypeInput struct {
	Target string `json:"target"`
	Key    string `json:"key,omitempty"`
}

type PrototypeCheck struct {
	Setup    []PrototypeInput `json:"setup,omitempty"`
	Target   string           `json:"target"`
	Key      string           `json:"key,omitempty"`
	Observe  string           `json:"observe"`
	Expected string           `json:"expected"`
}

type Prototype struct {
	HTML   string           `json:"html"`
	Checks []PrototypeCheck `json:"checks"`
}

type prototypeDecision struct {
	Action      string         `json:"action"`
	Worker      string         `json:"worker"`
	Instruction string         `json:"instruction"`
	Check       PrototypeCheck `json:"check"`
}

func coordinatorInterrupted(r *runlog.Run) bool {
	if r.Stage != "chat" || r.Origin != "coordinator" || r.Accepted {
		return false
	}
	if r.Status == "paused" && r.PendingKind == "chat" {
		state := r.PendingData["coordinator_status"]
		return state == nil || state == "blocked"
	}
	return (r.Status == "failed" && r.Verdict == "ABORTED") ||
		(r.Status == "paused" && (r.PendingKind == "engine_restart" || r.PendingKind == "engine_shutdown"))
}

// A stopped prototype still owns its verified artifact and conversation. Re-enter
// the ordinary coordinator turn so it probes the current fleet before delegating.
func (s *Service) resumeCoordinator(rs *runState, note, reason, actor string) (_ *runlog.Run, err error) {
	unlock, err := lockDecisionUnlessAccepting(rs, "resume")
	if err != nil {
		return nil, err
	}
	defer unlock()
	current := rs.snapshotRun()
	if !coordinatorInterrupted(current) {
		return nil, fmt.Errorf("coordinator %q cannot resume from %s (%s)", current.ID, current.Status, current.PendingKind)
	}
	entry, err := s.entryFor(rs)
	if err != nil {
		return nil, err
	}
	w, err := s.ensureWriter(rs)
	if err != nil {
		return nil, err
	}
	closeDecision, err := appendDecision(w, "resume", actor, reason)
	if err != nil {
		return nil, err
	}
	defer func() { closeDecision(err) }()

	rs.wmu.Lock()
	before := *rs.run
	setRunStatus(rs.run, "running", time.Now())
	clearPending(rs.run)
	rs.run.Failure = ""
	rs.run.Resolution = ""
	rs.run.Verdict = ""
	rs.run.EndedAt = ""
	rs.run.QueuedReason = ""
	if err = w.WriteState(); err == nil {
		err = w.AppendEvent("checkpoint", resumeCheckpointData(current, entry.Path, note, actor))
	}
	if err != nil {
		*rs.run = before
		err = errors.Join(err, w.WriteState())
		rs.wmu.Unlock()
		return nil, err
	}
	runCtx, cancel := context.WithCancel(context.Background())
	rs.cancel, rs.done = cancel, make(chan struct{})
	rs.aborting.Store(false)
	rs.wmu.Unlock()
	s.queue.submit(s, &queued{rs: rs, ctx: runCtx, parallel: true, exec: func(c context.Context) {
		s.executeChatTurn(c, rs, entry.Path, "coordinator", "", current.Roster["coordinator"], nil)
	}})
	return rs.snapshotRun(), nil
}

func (s *Service) prototypeTeam(project string) (map[string]string, error) {
	cfg, err := s.projectConfig(project)
	if err != nil {
		return nil, err
	}
	common, _ := s.resolveCanonicalRoster(cfg, "")
	solo, _ := s.resolveCanonicalRoster(cfg, "solo")
	team := map[string]string{"coordinator": string(common[config.RoleCoordinator]), "implementer": string(solo[config.RoleImplementer])}
	if team["implementer"] == "" {
		team["implementer"] = team["coordinator"]
	}
	if team["coordinator"] == "" {
		return nil, errors.New("seat a coordinator in the Roster to start a coordinated prototype")
	}
	if _, err := s.ducklings.Get(config.DucklingID(team["coordinator"])); err != nil {
		return nil, err
	}
	// Configured workers get first choice when the fleet is checked.
	for _, id := range s.rosterIDs(cfg, "split", config.RoleImplementer) {
		if id == "" || id == team["implementer"] || id == team["coordinator"] {
			continue
		}
		if _, err := s.ducklings.Get(config.DucklingID(id)); err == nil && !teamHas(team, id) {
			team[fmt.Sprintf("implementer_%d", len(team)-1)] = id
		}
	}
	return team, nil
}

func teamHas(team map[string]string, id string) bool {
	if id == "" {
		return false
	}
	for _, seat := range team {
		if seat == id {
			return true
		}
	}
	return false
}

func loadPrototype(dir string) (Prototype, error) {
	var p Prototype
	b, err := os.ReadFile(filepath.Join(dir, "prototype.json"))
	if errors.Is(err, os.ErrNotExist) {
		return p, nil
	}
	if err != nil {
		return p, err
	}
	err = json.Unmarshal(b, &p)
	return p, err
}

func (s *Service) RunPrototype(id string) (Prototype, error) {
	dir := s.RunDir(id)
	if dir == "" {
		return Prototype{}, fmt.Errorf("unknown run %q", id)
	}
	return loadPrototype(dir)
}

// Only the browser verifier can advance the checkpoint. Model replies and
// failed revisions remain in the run record without replacing a playable build.
type prototypeSession struct {
	startChecks  *int
	delivered    bool
	question     bool
	call         func(context.Context, config.Role, string, string) (string, error)
	check        func(context.Context, Prototype) error
	browserReady func(context.Context) error
	setTeam      func(map[string]string) error
	note         func(string)
	dir          string
	brief        string
	team         map[string]string
}

func unfence(text string) string {
	text = strings.TrimSpace(text)
	if strings.HasPrefix(text, "```") && strings.HasSuffix(text, "```") {
		if _, body, ok := strings.Cut(text, "\n"); ok {
			return strings.TrimSpace(strings.TrimSuffix(body, "```"))
		}
	}
	return text
}

func (p *prototypeSession) iterate(ctx context.Context) string {
	p.delivered, p.question = false, false
	best, err := loadPrototype(p.dir)
	if err != nil {
		return "Could not read the saved prototype: " + err.Error()
	}
	const policy = `Direct this iteration of a standalone browser prototype. Honor the original brief, project preferences and latest feedback. Decide the smallest playable slice, delegate implementation, and reassign or simplify on failure. Deliver as soon as there is evidence for this iteration. Return one JSON object:
{"action":"build","worker":"<exact roster ID>","instruction":"what to implement and why","check":{"target":"CSS selector to click or focus","key":"optional Playwright key to press instead of clicking","observe":"CSS selector for a visible status","expected":"text that must appear only after the interaction"}}
Delegate builds to a verified implementer. Implement personally only when all other workers are unavailable. Choose a check for a meaningful behavior through ordinary player controls. For a sequence include "setup":[{"target":"CSS selector","key":"optional key"}] before the final interaction. Avoid test-only controls, self-reported success and shortcuts invented to pass a check. Use action "verify" to exercise a new behavior on the existing build without regenerating HTML. Another action is {"action":"deliver","instruction":"controls, what works, remaining scope"}. Deliver requires a newly verified build. Use {"action":"ask","instruction":"one necessary owner decision"} only for a genuinely blocking preference. Report delivery as soon as the current milestone meets acceptance. Four decisions without verified progress will stop this attempt.`

	history := ""
	draft := ""
	verified := p.startChecks != nil && len(best.Checks) > *p.startChecks
	for round := 1; round <= 4; round++ {
		if ctx.Err() != nil {
			return "Iteration stopped: " + ctx.Err().Error()
		}
		roster, _ := json.Marshal(p.team)
		workers := prototypeWorkers(p.team)
		checks, _ := json.Marshal(best.Checks)
		prompt := fmt.Sprintf("%s\nAvailable roster: %s.\n%s\nVerified interactions: %s\nNew checkpoint this iteration: %t. Decision %d/4.\n%s", policy, roster, p.brief, checks, verified, round, history)
		raw, err := p.call(ctx, config.RoleCoordinator, p.team["coordinator"], prompt)
		if err != nil {
			return "Coordinator stopped: " + err.Error()
		}
		var decision prototypeDecision
		if err := json.Unmarshal([]byte(unfence(raw)), &decision); err != nil || strings.TrimSpace(decision.Instruction) == "" {
			history += "\nInvalid decision. Supply the requested JSON and a nonempty instruction."
			continue
		}
		p.note(decision.Action + ": " + decision.Instruction)
		switch decision.Action {
		case "deliver":
			if verified {
				p.delivered = true
				return decision.Instruction
			}
			history += "\nThere is no newly verified revision to deliver."
			continue
		case "ask":
			p.question = true
			return decision.Instruction
		case "build", "verify":
		default:
			history += "\nUnknown action."
			continue
		}
		if !teamHas(p.team, decision.Worker) && len(workers) > 0 && workers[0] != p.team["coordinator"] {
			decision.Worker = workers[0]
		}
		if (decision.Action == "build" && !teamHas(p.team, decision.Worker)) || !decision.Check.valid() {
			history += "\nSelect a seated worker and supply a target, observable and expected change."
			continue
		}
		if p.browserReady != nil {
			p.note("Checking the prototype browser")
			if err := p.browserReady(ctx); err != nil {
				return "Browser preflight failed before implementation: " + err.Error()
			}
			p.browserReady = nil
		}
		checkJSON, _ := json.Marshal(decision.Check)
		instruction := "Produce a complete self-contained HTML document with inline CSS and JS. Browser network requests are disabled. The coordinator delegated: " + decision.Instruction + "\nOwner context:\n" + p.brief + "\nRequired interaction: " + string(checkJSON) + "\nPreserve previous interactions: " + string(checks) + "\nCurrent verified document:\n" + best.HTML
		if draft != "" {
			instruction += "\nLatest failed candidate (repair it or start from the verified build):\n" + draft + "\nVerification history:\n" + history
		}
		html := best.HTML
		if decision.Action == "build" {
			html, decision.Worker, err = p.implement(ctx, decision.Worker, instruction)
		} else {
			decision.Worker = p.team["coordinator"]
		}
		var candidate Prototype
		if err == nil {
			candidate = Prototype{HTML: unfence(html), Checks: append([]PrototypeCheck(nil), best.Checks...)}
			if !strings.Contains(strings.ToLower(candidate.HTML), "<html") || len(candidate.HTML) > 512<<10 {
				err = fmt.Errorf("return a complete HTML document under 512 KiB")
			}
		}
		if err == nil {
			if !slices.ContainsFunc(candidate.Checks, decision.Check.equal) {
				candidate.Checks = append(candidate.Checks, decision.Check)
			}
			draft = candidate.HTML
			p.note("Verifying the prototype in Chromium")
			err = p.check(ctx, candidate)
		}
		if err != nil {
			msg := "Attempt by " + decision.Worker + " failed: " + firstN(err.Error(), 800)
			p.note(msg)
			history += "\n" + decision.Instruction + "\n" + msg
			if errors.Is(err, errPrototypeBrowser) {
				return msg
			}
			continue
		}
		if ctx.Err() != nil {
			return "Iteration stopped: " + ctx.Err().Error()
		}
		data, err := json.Marshal(candidate)
		if err == nil {
			err = xplat.AtomicWrite(filepath.Join(p.dir, "prototype.json"), data, 0600)
		}
		if err != nil {
			return "Could not save the verified revision: " + err.Error()
		}
		addedCheck := len(candidate.Checks) > len(best.Checks)
		best = candidate
		draft = ""
		if p.startChecks == nil || addedCheck {
			verified = true
		}
		if p.startChecks != nil && addedCheck {
			round = 0
		}
		msg := fmt.Sprintf("Browser verified %d interaction(s); checkpoint saved. Latest assignment: %s", len(candidate.Checks), decision.Instruction)
		history += "\n" + msg
		p.note(msg)
	}
	if verified {
		return "The last verified prototype is saved. Four decisions did not establish further progress on this milestone."
	}
	return "The iteration ended without a new verified prototype. " + strings.TrimSpace(history)
}

// Try the requested worker first and the coordinator last. A short probe can
// succeed even when the provider rejects a full implementation request.
func (p *prototypeSession) implement(ctx context.Context, selected, instruction string) (string, string, error) {
	lead := p.team["coordinator"]
	order := prototypeWorkers(p.team)
	order = slices.DeleteFunc(order, func(id string) bool { return id == lead || id == selected })
	if selected != lead {
		order = append([]string{selected}, order...)
	}
	order = append(order, lead)
	for _, id := range order {
		p.note("Implementing: " + id)
		html, err := p.call(ctx, config.RoleImplementer, id, instruction)
		if err == nil || id == lead || ctx.Err() != nil || !workerUnavailable(err) {
			return html, id, err
		}
		p.note("Unavailable during implementation: " + id + " (" + firstN(err.Error(), 320) + ")")
		remaining := slices.DeleteFunc(prototypeWorkers(p.team), func(worker string) bool { return worker == id })
		p.team = prototypeSeats(lead, remaining)
		if p.setTeam != nil {
			if err := p.setTeam(p.team); err != nil {
				return "", id, err
			}
		}
	}
	return "", lead, errors.New("no available implementer")
}

func workerUnavailable(err error) bool {
	return errors.Is(err, provider.ErrAuth) || errors.Is(err, provider.ErrProviderUnavailable) || errors.Is(err, provider.ErrChatUnavailable) || errors.Is(err, provider.ErrRateLimit) || errors.Is(err, context.DeadlineExceeded)
}

func (c PrototypeCheck) equal(other PrototypeCheck) bool {
	return c.Target == other.Target && c.Key == other.Key && c.Observe == other.Observe && c.Expected == other.Expected && slices.Equal(c.Setup, other.Setup)
}

func (c PrototypeCheck) valid() bool {
	for _, step := range c.Setup {
		if strings.TrimSpace(step.Target) == "" {
			return false
		}
	}
	return strings.TrimSpace(c.Target) != "" && strings.TrimSpace(c.Observe) != "" && strings.TrimSpace(c.Expected) != ""
}

func (s *Service) prototypeBudget(cfg *config.Project) budget.Budget {
	d := s.BudgetDefaults()
	b := projectBudget(budget.Budget{MaxUSD: d.MaxUSD, MaxTokens: d.MaxTokens, MaxTurns: d.MaxTurns}, cfg.Budget)
	// Feedback can arrive days later. Each active iteration has its own deadline.
	b.MaxWallclockS = 0
	return b
}

func (s *Service) coordinatePrototype(parent context.Context, rs *runState, cfg *config.Project, tracker *budget.Tracker) {
	run := rs.snapshotRun()
	s.cfgMu.RLock()
	seconds := s.cfg.Defaults.Budget.MaxWallclockS
	s.cfgMu.RUnlock()
	if cfg.Budget.MaxWallclockS > 0 {
		seconds = cfg.Budget.MaxWallclockS
	}
	ctx := parent
	if seconds > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(parent, time.Duration(seconds)*time.Second)
		defer cancel()
	}
	cache := &loopCache{svc: s, tracker: tracker, writer: s.llmWriter(rs, tracker), loops: map[config.DucklingID]*agent.Loop{}}
	events, err := runlog.ReadEvents(rs.runDir)
	if err != nil {
		s.failRun(rs, err)
		return
	}
	var brief strings.Builder
	mem, err := artifact.LoadMemory(rs.projectPath)
	if err != nil {
		s.failRun(rs, err)
		return
	}
	fmt.Fprintf(&brief, "Project preferences: %s\n%s\n", mem.Description, mem.Conventions)
	ownerSeq := 0
	for _, e := range events {
		if e.Type == "message" && e.Data["role"] == "human" {
			ownerSeq = e.Seq
			fmt.Fprintf(&brief, "%v: %v\n", e.Data["role"], e.Data["content"])
		} else if e.Type == "checkpoint" && e.Data["reason"] == "resume" {
			brief.WriteString("Continue the interrupted work from the last verified prototype.\n")
			if note, ok := e.Data["note"].(string); ok {
				ownerSeq = e.Seq
				fmt.Fprintf(&brief, "Resume instruction: %s\n", note)
			}
		}
	}
	round := chatTurnCount(rs)
	note := func(msg string) {
		rs.writer.AppendEvent("message", map[string]interface{}{"role": "coordinator", "duckling": run.Roster["coordinator"], "content": msg, "round": round})
	}
	turn := 0
	call := func(ctx context.Context, role config.Role, id, prompt string) (string, error) {
		if why, over := tracker.Check(); over {
			return "", fmt.Errorf("%s", why)
		}
		loop, err := cache.get(ctx, config.DucklingID(id))
		if err != nil {
			return "", err
		}
		if _, bounded := loop.Provider.(coordinatorProvider); !bounded {
			d := loop.Duckling
			loop.Provider = coordinatorProvider{Provider: loop.Provider, tracker: tracker, inputPrice: d.Cost.InputPerMTok, outputPrice: d.Cost.OutputPerMTok, defaultOutput: d.Caps.ContextTokens}
		}
		pid := string(loop.Duckling.Provider)
		if err := s.queue.acquireProvider(ctx, s, pid, run.ID); err != nil {
			return "", err
		}
		defer s.queue.releaseProvider(pid, run.ID)
		persona := ""
		if role == config.RoleImplementer {
			persona = "prototype-builder"
		}
		turn++
		meta := map[string]interface{}{"role": string(role), "duckling": id, "turn": turn, "round": round}
		rs.writer.AppendEvent("turn_start", meta)
		defer rs.writer.AppendEvent("turn_end", meta)
		out, err := agent.RunTurn(ctx, loop, &agent.Turn{Role: role, Duckling: config.DucklingID(id), Persona: persona, Prompt: prompt, Contract: "freeform", MaxTurns: 1, Round: round, Index: turn}, &tools.ExecContext{ProjectRoot: rs.projectPath, RunID: run.ID})
		recordSpend(rs, tracker)
		s.publishSpend(rs, tracker)
		if err != nil {
			return "", err
		}
		return out.Text, nil
	}
	result, outcome := "", "blocked"
	seats, err := s.prototypeTeam(run.ProjectID)
	if err == nil {
		s.cfgMu.RLock()
		var candidates []string
		for id, model := range s.cfg.Ducklings {
			if len(model.Roles) == 0 || slices.Contains(model.Roles, config.RoleImplementer) {
				candidates = append(candidates, string(id))
			}
		}
		s.cfgMu.RUnlock()
		slices.Sort(candidates)
		seats, err = availablePrototypeTeam(ctx, seats, candidates, func(ctx context.Context, id string) error {
			return s.probePrototypeModel(ctx, id, run.ID, tracker)
		}, note)
		recordSpend(rs, tracker)
		s.publishSpend(rs, tracker)
	}
	setTeam := func(seats map[string]string) error {
		workers := prototypeWorkers(seats)
		if err := s.savePrototypeWorkers(run.ProjectID, workers); err != nil {
			return err
		}
		rs.wmu.Lock()
		defer rs.wmu.Unlock()
		rs.run.Roster = seats
		rs.writer.AppendEvent("message", map[string]interface{}{"role": "coordinator", "duckling": seats["coordinator"], "content": "Assigned implementers: " + strings.Join(workers, ", "), "roster": seats, "round": round})
		return rs.writer.WriteState()
	}
	if err == nil {
		err = setTeam(seats)
	}
	if err != nil {
		result = "Roster preflight: " + err.Error()
	} else {
		run = rs.snapshotRun()
		session := prototypeSession{
			dir: rs.runDir, brief: brief.String(), team: seats, call: call, note: note, check: verifyPrototype, setTeam: setTeam,
			browserReady: func(ctx context.Context) error { return verifyPrototype(ctx, Prototype{}) },
		}
		result, outcome = session.workPlan(ctx, rs.projectPath, ownerSeq, func(path, doc string) {
			rs.writer.AppendEvent("message", map[string]interface{}{"role": "coordinator", "duckling": seats["coordinator"], "plan_path": path, "content": doc, "round": round})
		})
	}
	rs.wmu.Lock()
	defer rs.wmu.Unlock()
	if parent.Err() != nil || rs.run.Status != "running" {
		return
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		result = fmt.Sprintf("Work paused at the configured active time limit (%ds). The implementation plan and verified prototype are saved.", seconds)
		outcome = "blocked"
	}
	note(result)
	setRunStatus(rs.run, "paused", time.Now())
	rs.run.PendingKind = "chat"
	rs.run.PendingSince = time.Now().UTC().Format(time.RFC3339)
	rs.run.PendingData = map[string]interface{}{"coordinator_status": outcome}
	rs.writer.AppendEvent("human_needed", map[string]interface{}{"kind": "chat"})
	rs.writer.WriteState()
}

//go:embed prototype_check.py
var prototypeVerifier string
var errPrototypeBrowser = errors.New("prototype browser unavailable")

func verifyPrototype(ctx context.Context, p Prototype) error {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	python, err := exec.LookPath("python3")
	if err != nil {
		python, err = exec.LookPath("python")
	}
	if err != nil {
		return fmt.Errorf("%w: install Python, Playwright and Chromium for the engine", errPrototypeBrowser)
	}
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, python, "-c", prototypeVerifier)
	cmd.WaitDelay = 2 * time.Second
	cmd.Stdin = strings.NewReader(string(data))
	// Import the installed Playwright package away from the project checkout.
	dir, err := os.MkdirTemp("", "ducklab-browser-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	cmd.Dir = dir
	output, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		msg := firstN(string(output), 900)
		if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == 2 {
			return fmt.Errorf("%w: %s", errPrototypeBrowser, msg)
		}
		return fmt.Errorf("browser check: %s (%w)", msg, err)
	}
	return nil
}

// Check the selected model and its pinned provider route with a small chat.
// A provider's model catalog can remain reachable while inference is offline.
func (s *Service) probePrototypeModel(ctx context.Context, id, runID string, tracker *budget.Tracker) error {
	model := config.DucklingID(id)
	s.cfgMu.RLock()
	d, err := s.ducklings.Get(model)
	if err != nil {
		s.cfgMu.RUnlock()
		return err
	}
	p, err := s.ducklings.Provider(model)
	s.cfgMu.RUnlock()
	if err != nil {
		return err
	}
	if reason, over := tracker.Check(); over {
		return errors.New(reason)
	}
	timeout, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	pid := string(d.Provider)
	if err = s.queue.acquireProvider(timeout, s, pid, runID); err != nil {
		return err
	}
	defer s.queue.releaseProvider(pid, runID)
	limit := 16
	if reason, over := tracker.WouldExceed(16, limit, d.Cost.InputPerMTok, d.Cost.OutputPerMTok); over {
		return fmt.Errorf("%s", reason)
	}
	resp, err := p.Chat(timeout, provider.ChatRequest{Model: d.Model, MaxTokens: &limit, Messages: []provider.Message{{Role: "user", Content: "Reply OK."}}})
	if err == nil {
		calc := provider.CostCalculator{InputPerMTok: d.Cost.InputPerMTok, OutputPerMTok: d.Cost.OutputPerMTok}
		tracker.Record(resp.Usage.PromptTokens, resp.Usage.CompletionTokens, calc.Cost(resp.Usage))
		if len(resp.Choices) == 0 {
			err = errors.New("empty response from model")
		}
	}
	s.ducklings.RecordProviderResult(model, err)
	return err
}

// Keep the primary first. Numbered seats preserve the project board's order.
func prototypeWorkers(seats map[string]string) []string {
	var workers []string
	add := func(id string) {
		if id != "" && !slices.Contains(workers, id) {
			workers = append(workers, id)
		}
	}
	add(seats["implementer"])
	for i := 1; i <= len(seats); i++ {
		add(seats[fmt.Sprintf("implementer_%d", i)])
	}
	return workers
}

// Persist both boards together so a project opened after a restart shows
// the same primary and alternate implementers as the session record.
func (s *Service) savePrototypeWorkers(project string, workers []string) error {
	s.rosterMu.Lock()
	defer s.rosterMu.Unlock()
	entry, err := s.registry.Get(project)
	if err != nil {
		return err
	}
	cfg, err := s.projectConfig(project)
	if err != nil {
		return err
	}
	if slices.Equal(cfg.ModeSeats["solo"]["implementer"], workers[:1]) && slices.Equal(cfg.ModeSeats["split"]["implementer"], workers) {
		return nil
	}
	if cfg.ModeSeats == nil {
		cfg.ModeSeats = map[string]map[string][]string{}
	}
	for mode, ids := range map[string][]string{"solo": workers[:1], "split": workers} {
		if cfg.ModeSeats[mode] == nil {
			cfg.ModeSeats[mode] = map[string][]string{}
		}
		cfg.ModeSeats[mode]["implementer"] = ids
	}
	return writeProjectTOML(filepath.Join(entry.Path, ".ducklab", "project.toml"), cfg)
}

func availablePrototypeTeam(ctx context.Context, seats map[string]string, candidates []string, probe func(context.Context, string) error, note func(string)) (map[string]string, error) {
	lead := seats["coordinator"]
	var workers []string
	checked := map[string]bool{}
	for _, id := range append(append([]string{lead}, prototypeWorkers(seats)...), candidates...) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if _, seen := checked[id]; seen {
			continue
		}
		err := probe(ctx, id)
		checked[id] = err == nil
		if err != nil {
			note("Unavailable: " + id + " (" + firstN(err.Error(), 320) + ")")
			continue
		}
		if id != lead {
			workers = append(workers, id)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !checked[lead] {
		return nil, fmt.Errorf("coordinator %s is unavailable. Available implementers: %s. Restore the coordinator or change its seat and retry", lead, strings.Join(workers, ", "))
	}
	if len(workers) == 0 {
		note("Only the coordinator is available to implement this iteration.")
	}
	return prototypeSeats(lead, workers), nil
}

func prototypeSeats(lead string, workers []string) map[string]string {
	if len(workers) == 0 {
		workers = []string{lead}
	}
	team := map[string]string{"coordinator": lead, "implementer": workers[0]}
	for i, id := range workers[1:] {
		team[fmt.Sprintf("implementer_%d", i+1)] = id
	}
	return team
}
