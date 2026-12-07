package service

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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

type PrototypeCheck struct {
	Target   string `json:"target"`
	Key      string `json:"key,omitempty"`
	Observe  string `json:"observe"`
	Expected string `json:"expected"`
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
	for _, role := range []string{"coordinator", "implementer"} {
		if team[role] == "" {
			return nil, fmt.Errorf("seat a %s in the Roster to start a coordinated prototype", role)
		}
		if _, err := s.ducklings.Get(config.DucklingID(team[role])); err != nil {
			return nil, err
		}
	}
	// Only implementation seats chosen for this project may receive work.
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
	call         func(context.Context, config.Role, string, string) (string, error)
	check        func(context.Context, Prototype) error
	browserReady func(context.Context) error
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

func (p prototypeSession) iterate(ctx context.Context) string {
	best, err := loadPrototype(p.dir)
	if err != nil {
		return "Could not read the saved prototype: " + err.Error()
	}
	const policy = `Direct this iteration of a standalone browser prototype. Honor the original brief, project preferences and latest feedback. Decide the smallest playable slice, delegate implementation, and reassign or simplify on failure. Deliver as soon as there is evidence for this iteration. Return one JSON object:
{"action":"build","worker":"<exact roster ID>","instruction":"what to implement and why","check":{"target":"CSS selector to click or focus","key":"optional Playwright key to press instead of clicking","observe":"CSS selector for a visible status","expected":"text that must appear only after the interaction"}}
Choose a check for a meaningful behavior. Another action is {"action":"deliver","instruction":"controls, what works, remaining scope"}. Deliver requires a newly verified build. Use {"action":"ask","instruction":"one necessary owner decision"} only for a genuinely blocking preference. You have at most four decisions this iteration.`
	roster, _ := json.Marshal(p.team)
	history := ""
	draft := ""
	verified := false
	for round := 1; round <= 4; round++ {
		if ctx.Err() != nil {
			return "Iteration stopped: " + ctx.Err().Error()
		}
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
				return decision.Instruction
			}
			history += "\nThere is no newly verified revision to deliver."
			continue
		case "ask":
			return decision.Instruction
		case "build":
		default:
			history += "\nUnknown action."
			continue
		}
		if !teamHas(p.team, decision.Worker) || !decision.Check.valid() {
			history += "\nSelect a seated worker and supply a target, observable and expected change."
			continue
		}
		if p.browserReady != nil {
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
		html, err := p.call(ctx, config.RoleImplementer, decision.Worker, instruction)
		var candidate Prototype
		if err == nil {
			candidate = Prototype{HTML: unfence(html), Checks: append([]PrototypeCheck(nil), best.Checks...)}
			if !strings.Contains(strings.ToLower(candidate.HTML), "<html") || len(candidate.HTML) > 512<<10 {
				err = fmt.Errorf("return a complete HTML document under 512 KiB")
			}
		}
		if err == nil {
			if !slices.Contains(candidate.Checks, decision.Check) {
				candidate.Checks = append(candidate.Checks, decision.Check)
			}
			draft = candidate.HTML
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
		best = candidate
		draft = ""
		verified = true
		msg := fmt.Sprintf("Browser verified %d interaction(s); checkpoint saved. Latest assignment: %s", len(candidate.Checks), decision.Instruction)
		history += "\n" + msg
		p.note(msg)
	}
	if verified {
		return "A browser-verified prototype is ready for feedback. The iteration reached its decision limit."
	}
	return "The iteration ended without a new verified prototype. " + strings.TrimSpace(history)
}

func (c PrototypeCheck) valid() bool {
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
	if seconds <= 0 || seconds > 3600 {
		seconds = 3600
	}
	ctx, cancel := context.WithTimeout(parent, time.Duration(seconds)*time.Second)
	defer cancel()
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
	for _, e := range events {
		if e.Type == "message" && (e.Data["role"] == "human" || e.Data["role"] == "coordinator") {
			fmt.Fprintf(&brief, "%v: %v\n", e.Data["role"], e.Data["content"])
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
	result := ""
	seats, err := s.prototypeTeam(run.ProjectID)
	if err == nil {
		seats, err = availablePrototypeTeam(ctx, seats, func(ctx context.Context, id string) error {
			return s.probePrototypeModel(ctx, id, run.ID, tracker)
		}, note)
		recordSpend(rs, tracker)
		s.publishSpend(rs, tracker)
	}
	if err != nil {
		result = "Roster preflight: " + err.Error()
	} else {
		rs.wmu.Lock()
		rs.run.Roster = seats
		rs.writer.WriteState()
		rs.wmu.Unlock()
		run = rs.snapshotRun()
		session := prototypeSession{
			dir: rs.runDir, brief: brief.String(), team: seats, call: call, note: note, check: verifyPrototype,
			browserReady: func(ctx context.Context) error { return verifyPrototype(ctx, Prototype{}) },
		}
		result = session.iterate(ctx)
	}
	rs.wmu.Lock()
	defer rs.wmu.Unlock()
	if parent.Err() != nil || rs.run.Status != "running" {
		return
	}
	note(result)
	setRunStatus(rs.run, "paused", time.Now())
	rs.run.PendingKind = "chat"
	rs.run.PendingSince = time.Now().UTC().Format(time.RFC3339)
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
	d, err := s.ducklings.Get(model)
	if err != nil {
		return err
	}
	p, err := s.ducklings.Provider(model)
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

// Return only verified seats. Keep the user's chosen lead and prefer other
// seated implementers before asking the lead to implement a slice itself.
func availablePrototypeTeam(ctx context.Context, seats map[string]string, probe func(context.Context, string) error, note func(string)) (map[string]string, error) {
	roles := slices.Sorted(maps.Keys(seats))
	online := map[string]bool{}
	var available []string
	for _, role := range roles {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		id := seats[role]
		if _, seen := online[id]; seen {
			continue
		}
		err := probe(ctx, id)
		online[id] = err == nil
		if err != nil {
			note("Unavailable: " + id + " (" + firstN(err.Error(), 320) + ")")
			continue
		}
		available = append(available, id)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(available) == 0 {
		return nil, errors.New("no seated models responded. Check the provider or change the project Roster, then retry in this conversation")
	}
	note("Available models: " + strings.Join(available, ", "))
	if !online[seats["coordinator"]] {
		return nil, fmt.Errorf("coordinator %s is unavailable. Choose an available coordinator in the project Roster or restore its endpoint, then send feedback to retry", seats["coordinator"])
	}
	team := map[string]string{"coordinator": seats["coordinator"]}
	for _, role := range roles {
		if online[seats[role]] {
			team[role] = seats[role]
		}
	}
	if team["implementer"] == "" {
		team["implementer"] = team["coordinator"]
		for _, role := range roles {
			if role != "coordinator" && online[seats[role]] {
				team["implementer"] = seats[role]
				break
			}
		}
	}
	return team, nil
}
