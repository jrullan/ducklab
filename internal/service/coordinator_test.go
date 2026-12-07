package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jrullan/ducklab/internal/agent"
	"github.com/jrullan/ducklab/internal/budget"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jrullan/ducklab/internal/config"
	"github.com/jrullan/ducklab/internal/provider"
)

const demoPage = `<html><body><button id="play" onclick="document.querySelector('#status').textContent='Playing'">Start</button><p id="status">Ready</p></body></html>`

var playCheck = PrototypeCheck{Target: "#play", Observe: "#status", Expected: "Playing"}

func decisionJSON(action, worker, instruction string) string {
	b, _ := json.Marshal(prototypeDecision{Action: action, Worker: worker, Instruction: instruction, Check: playCheck})
	return string(b)
}

func TestCoordinatorRepairsReassignsAndPreservesVerifiedCheckpoint(t *testing.T) {
	dir := t.TempDir()
	team := map[string]string{"coordinator": "lead", "implementer": "local", "implementer_1": "repair"}
	var decisions, builds int
	session := prototypeSession{dir: dir, team: team, brief: "Build a playable demo", note: func(string) {},
		check: func(_ context.Context, p Prototype) error {
			if p.HTML != demoPage {
				return errors.New("Start did nothing")
			}
			return nil
		},
		call: func(_ context.Context, role config.Role, id, prompt string) (string, error) {
			if role == config.RoleCoordinator {
				decisions++
				switch decisions {
				case 1:
					return decisionJSON("build", "local", "Implement Start"), nil
				case 2:
					if !strings.Contains(prompt, "Start did nothing") {
						t.Fatal("coordinator missing failure")
					}
					return decisionJSON("build", "repair", "Repair Start"), nil
				default:
					return decisionJSON("deliver", "", "Click Start"), nil
				}
			}
			builds++
			if builds == 1 {
				return "<html>broken</html>", nil
			}
			if id != "repair" || !strings.Contains(prompt, "broken") {
				t.Fatal("repair lost candidate or assignee")
			}
			return demoPage, nil
		}}
	if got := session.iterate(context.Background()); got != "Click Start" {
		t.Fatal(got)
	}
	session.brief += "\nFeedback: change the pace"
	session.call = func(_ context.Context, role config.Role, id, prompt string) (string, error) {
		if !strings.Contains(prompt, "change the pace") {
			t.Fatal("missing feedback")
		}
		if role == config.RoleCoordinator {
			return decisionJSON("build", "local", "Change pace"), nil
		}
		if !strings.Contains(prompt, demoPage) {
			t.Fatal("missing previous checkpoint")
		}
		return "<html>regression</html>", nil
	}
	if got := session.iterate(context.Background()); !strings.Contains(got, "without a new verified") {
		t.Fatal(got)
	}
	p, err := loadPrototype(dir)
	if err != nil || p.HTML != demoPage || len(p.Checks) != 1 {
		t.Fatalf("lost checkpoint: %+v %v", p, err)
	}
}

func TestCoordinatorCannotDeliverUnverifiedOrAssignOutsideRoster(t *testing.T) {
	calls := 0
	session := prototypeSession{dir: t.TempDir(), team: map[string]string{"coordinator": "lead"}, note: func(string) {},
		call: func(_ context.Context, role config.Role, id, prompt string) (string, error) {
			calls++
			if role != config.RoleCoordinator {
				t.Fatal("unseated model ran")
			}
			if calls == 1 {
				return decisionJSON("build", "external", "Build it"), nil
			}
			return decisionJSON("deliver", "", "done"), nil
		}}
	if got := session.iterate(context.Background()); !strings.Contains(got, "without a new verified") || calls != 4 {
		t.Fatal(got, calls)
	}
}

func TestCoordinatorPreflightVerifiesDistinctSeatsAndSkipsOfflineWorkers(t *testing.T) {
	seats := map[string]string{"coordinator": "lead", "implementer": "offline", "implementer_1": "backup", "implementer_2": "backup"}
	counts := map[string]int{}
	probe := func(_ context.Context, id string) error {
		counts[id]++
		if id == "offline" {
			return errors.New("endpoint unavailable")
		}
		return nil
	}
	team, err := availablePrototypeTeam(context.Background(), seats, []string{"discovered", "backup"}, probe, func(string) {})
	if err != nil || team["implementer"] != "backup" || teamHas(team, "offline") || counts["backup"] != 1 || !teamHas(team, "discovered") {
		t.Fatalf("team %v, probe counts %v, error %v", team, counts, err)
	}
	seats["coordinator"] = "offline"
	team, err = availablePrototypeTeam(context.Background(), seats, []string{"discovered", "backup"}, probe, func(string) {})
	if err == nil || team != nil || !strings.Contains(err.Error(), "coordinator offline") {
		t.Fatalf("unavailable lead: %v %v", team, err)
	}
}

func TestCoordinatorBrowserPreflightStopsBeforeWorker(t *testing.T) {
	session := prototypeSession{dir: t.TempDir(), team: map[string]string{"coordinator": "lead", "implementer": "worker"},
		note:         func(string) {},
		browserReady: func(context.Context) error { return errors.New("namespace denied") },
		call: func(_ context.Context, role config.Role, _, _ string) (string, error) {
			if role != config.RoleCoordinator {
				t.Fatalf("started %s with an unavailable browser", role)
			}
			return decisionJSON("build", "worker", "Add a control"), nil
		},
	}
	if got := session.iterate(context.Background()); !strings.Contains(got, "namespace denied") {
		t.Fatal(got)
	}
}

func TestProjectStartCoordinatorKeepsBriefAndFeedbackOnSameRun(t *testing.T) {
	s := serviceWithDucklings(t, "lead", "local")
	s.cfg.Defaults.RolePins = map[string][]string{"coordinator": {"local"}, "implementer": {"local"}}
	fake := s.providers["fake"].(*provider.Fake)
	fake.ScriptFunc = func(req provider.ChatRequest, _ int) *provider.ChatResponse {
		return &provider.ChatResponse{Choices: []provider.Choice{{FinishReason: provider.FinishStop, Message: provider.Message{Role: "assistant", Content: decisionJSON("ask", "", "Which control scheme?")}}}}
	}
	res, err := s.ProjectStart(context.Background(), ProjectStartRequest{Path: t.TempDir(), Name: "Pilot", Brief: "Play in one minute", Coordinate: true, Coordinator: "lead", GitName: "Pilot", GitEmail: "pilot@example.com"})
	if err != nil || res.RunID == "" {
		t.Fatalf("start: %+v %v", res, err)
	}
	ctx := context.Background()
	rs := s.runs[res.RunID]
	wait := func() {
		t.Helper()
		select {
		case <-rs.done:
		case <-time.After(5 * time.Second):
			t.Fatal("coordinator timed out")
		}
	}
	wait()
	if r := rs.snapshotRun(); r.PendingKind != "chat" || r.Roster["coordinator"] != "lead" {
		t.Fatalf("unexpected run: %+v", r)
	}
	if _, err := s.ChatSend(ctx, res.RunID, "Use arrows"); err != nil {
		t.Fatal(err)
	}
	wait()
	var found bool
	for _, req := range fake.Requests() {
		for _, msg := range req.Messages {
			if strings.Contains(msg.Content, "Use arrows") && strings.Contains(msg.Content, "Play in one minute") {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("feedback and brief did not reach the same coordinator")
	}
}

func TestCoordinatorResumesAbortedRecordWithEditedTeam(t *testing.T) {
	ctx := context.Background()
	s := serviceWithDucklings(t, "lead", "local")
	s.cfg.Defaults.RolePins = map[string][]string{"coordinator": {"lead"}, "implementer": {"local"}}
	fake := s.providers["fake"].(*provider.Fake)
	fake.ScriptFunc = func(req provider.ChatRequest, _ int) *provider.ChatResponse {
		return &provider.ChatResponse{Choices: []provider.Choice{{FinishReason: provider.FinishStop, Message: provider.Message{Role: "assistant", Content: decisionJSON("ask", "", "Which control scheme?")}}}}
	}
	res, err := s.ProjectStart(ctx, ProjectStartRequest{Path: t.TempDir(), Name: "Pilot", Brief: "Save the castle", Coordinate: true, GitName: "Pilot", GitEmail: "pilot@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	rs := s.runs[res.RunID]
	<-rs.done
	checkpoint, _ := json.Marshal(Prototype{HTML: demoPage, Checks: []PrototypeCheck{playCheck}})
	if err := os.WriteFile(filepath.Join(rs.runDir, "prototype.json"), checkpoint, 0644); err != nil {
		t.Fatal(err)
	}
	// Keep the next round in flight while the user changes the ducklings.
	s.queue.mu.Lock()
	capacity, _ := s.queue.providerCap("fake")
	s.queue.mu.Unlock()
	for range capacity {
		if err := s.queue.acquireProvider(ctx, s, "fake", "busy"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.ChatSend(ctx, res.RunID, "Improve movement"); err != nil {
		t.Fatal(err)
	}
	if err := s.RunAbort(ctx, res.RunID); err != nil {
		t.Fatal(err)
	}
	for range capacity {
		s.queue.releaseProvider("fake", "busy")
	}
	before := rs.snapshotRun()
	if next := runNext(before); !slices.Equal(next, []string{"resume"}) {
		t.Fatalf("aborted coordinator offers %v", next)
	}

	// The desktop restarts its engine to pick up a new build. Rehydrate the
	// existing aborted record, just as we must do for sessions from older versions.
	rs.writer.Close()
	delete(s.runs, res.RunID)
	if err := s.RecoverRuns(ctx); err != nil {
		t.Fatal(err)
	}
	rs = s.runs[res.RunID]
	fake.ScriptFunc = func(req provider.ChatRequest, _ int) *provider.ChatResponse {
		if req.Model == "m-local" {
			return &provider.ChatResponse{}
		}
		return &provider.ChatResponse{Choices: []provider.Choice{{FinishReason: provider.FinishStop, Message: provider.Message{Role: "assistant", Content: decisionJSON("ask", "", "What next?")}}}}
	}
	after, err := s.RunResumeDecided(ctx, res.RunID, "Use arrows", "", "mcp:test")
	if err != nil || after.ID != res.RunID {
		t.Fatalf("resume: %+v %v", after, err)
	}
	<-rs.done
	after = rs.snapshotRun()
	if after.PendingKind != "chat" || after.Roster["implementer"] != "lead" || after.Verdict != "" || after.Failure != "" || after.EndedAt != "" || after.Resolution != "" || after.Budget.Tokens < before.Budget.Tokens {
		t.Fatalf("resumed state: %+v", after)
	}
	p, err := s.RunPrototype(after.ID)
	if err != nil || p.HTML != demoPage || !slices.EqualFunc(p.Checks, []PrototypeCheck{playCheck}, PrototypeCheck.equal) {
		t.Fatalf("lost checkpoint: %+v %v", p, err)
	}
	for _, req := range fake.Requests() {
		for _, msg := range req.Messages {
			if strings.Contains(msg.Content, "Save the castle") && strings.Contains(msg.Content, "Improve movement") && strings.Contains(msg.Content, "Use arrows") && strings.Contains(msg.Content, playCheck.Expected) {
				return
			}
		}
	}
	t.Fatal("resume lost brief, instruction or verified interaction")
}

func TestCoordinatorLiveBrowser(t *testing.T) {
	if os.Getenv("DUCKLAB_TEST_BROWSER") != "1" {
		t.Skip("set DUCKLAB_TEST_BROWSER=1 with Python Playwright and Chromium installed")
	}
	p := Prototype{HTML: demoPage, Checks: []PrototypeCheck{playCheck}}
	if err := verifyPrototype(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	p.HTML = strings.Replace(demoPage, "Ready", "Playing", 1)
	if err := verifyPrototype(context.Background(), p); err == nil {
		t.Fatal("preexisting text accepted as evidence of a click")
	}
}

// A scripted provider isolates orchestration from model quality. This crosses
// the actual new-project entry point, both model seats and the browser process.
func TestCoordinatorBrowserDeliveryThroughProjectStart(t *testing.T) {
	if os.Getenv("DUCKLAB_TEST_BROWSER") != "1" {
		t.Skip("requires Python Playwright and Chromium")
	}
	s := serviceWithDucklings(t, "lead", "offline", "local")
	s.cfg.Defaults.RolePins = map[string][]string{"coordinator": {"lead"}, "implementer": {"offline"}}
	page := strings.Replace(demoPage, "</body>", `<button id="finish" onclick="if(document.querySelector('#status').textContent==='Playing') document.querySelector('#status').textContent='Won'">Finish</button></body>`, 1)
	fake := s.providers["fake"].(*provider.Fake)
	fake.ScriptFunc = func(req provider.ChatRequest, _ int) *provider.ChatResponse {
		if req.Model == "m-offline" {
			return &provider.ChatResponse{}
		}
		answer := decisionJSON("build", "lead", "Make Start begin the game")
		if req.Model == "m-local" {
			answer = page
		}
		for _, m := range req.Messages {
			if req.Model == "m-lead" && strings.Contains(m.Content, "Create the product implementation plan") {
				answer = `{"product":"Playable game","milestones":[{"goal":"Start game","acceptance":"Clicking Start changes status"},{"goal":"Finish game","acceptance":"Win after starting"}]}`
			}
			if req.Model == "m-lead" && strings.Contains(m.Content, "Current milestone: Finish game") {
				answer = `{"action":"verify","instruction":"Finish a game after starting","check":{"setup":[{"target":"#play"}],"target":"#finish","observe":"#status","expected":"Won"}}`
			}
			if req.Model == "m-lead" && strings.Contains(m.Content, "New checkpoint this iteration: true") {
				answer = decisionJSON("deliver", "", "Click Start to play.")
			}
		}
		return &provider.ChatResponse{Choices: []provider.Choice{{FinishReason: provider.FinishStop, Message: provider.Message{Role: "assistant", Content: answer}}}}
	}
	result, err := s.ProjectStart(context.Background(), ProjectStartRequest{Path: t.TempDir(), Name: "Game", Brief: "A game with a Start button", Coordinate: true, GitName: "Pilot", GitEmail: "pilot@example.com"})
	if err != nil || result.RunID == "" {
		t.Fatalf("start: %+v %v", result, err)
	}
	rs := s.runs[result.RunID]
	select {
	case <-rs.done:
	case <-time.After(60 * time.Second):
		t.Fatal("delivery timed out")
	}
	cfg, err := s.projectConfig(rs.snapshotRun().ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"solo", "split"} {
		if got := cfg.ModeSeats[mode]["implementer"]; !slices.Equal(got, []string{"local"}) {
			t.Fatalf("persisted %s implementers: %v", mode, got)
		}
	}
	p, err := s.RunPrototype(result.RunID)
	if err != nil || p.HTML != page || len(p.Checks) != 2 || rs.snapshotRun().PendingData["coordinator_status"] != "complete" {
		transcript, _ := s.RunTranscript(context.Background(), result.RunID)
		t.Fatalf("delivery failed: %v\n%s", err, transcript)
	}
}

func TestCoordinatorReassignsWhenWorkerFailsAfterPreflight(t *testing.T) {
	var assigned []string
	session := prototypeSession{dir: t.TempDir(), team: map[string]string{"coordinator": "lead", "implementer": "terra", "implementer_1": "backup"}, note: func(string) {}, check: func(context.Context, Prototype) error { return nil },
		call: func(_ context.Context, role config.Role, id, prompt string) (string, error) {
			if role == config.RoleCoordinator {
				if strings.Contains(prompt, "New checkpoint this iteration: true") {
					return decisionJSON("deliver", "", "Ready"), nil
				}
				return decisionJSON("build", "lead", "Start the wave"), nil
			}
			assigned = append(assigned, id)
			if id == "terra" {
				return "", provider.ErrAuth
			}
			return demoPage, nil
		}}
	if got := session.iterate(context.Background()); got != "Ready" || !slices.Equal(assigned, []string{"terra", "backup"}) {
		t.Fatalf("result %q, assigned %v", got, assigned)
	}
}

func TestCoordinatorContinuesMilestonesAndRecoversItsProjectPlan(t *testing.T) {
	for _, interrupt := range []bool{false, true} {
		t.Run(fmt.Sprintf("interrupt-%v", interrupt), func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, ".ducklab", "runs", "session")
			if err := os.MkdirAll(dir, 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "PRODUCT.md"), []byte("Multiple heroes and portals"), 0644); err != nil {
				t.Fatal(err)
			}
			session := prototypeSession{dir: dir, brief: "build a game", team: map[string]string{"coordinator": "sol", "implementer": "worker"}, note: func(string) {}, check: func(context.Context, Prototype) error { return nil }}
			block := interrupt
			plans, workerCalls := 0, 0
			session.call = func(_ context.Context, role config.Role, id, prompt string) (string, error) {
				if role == config.RoleImplementer {
					workerCalls++
					return demoPage, nil
				}
				if strings.Contains(prompt, "Create the product implementation plan") {
					plans++
					if !strings.Contains(prompt, "Multiple heroes and portals") {
						t.Fatal("reference missing")
					}
					return `{"product":{"vision":"A complete playable level","assumed_release_scope":"Multiple heroes and portals"},"milestones":[{"goal":"Build game","acceptance":"Start a wave"},{"goal":"Finish game","acceptance":"Win through normal controls"}],"deferred":["Online co-op requires networking"]}`, nil
				}
				if strings.Contains(prompt, "New checkpoint this iteration: true") {
					return decisionJSON("deliver", "", "Milestone accepted"), nil
				}
				if strings.Contains(prompt, "Current milestone: Finish game") {
					if block {
						return "", errors.New("token budget exhausted")
					}
					return `{"action":"verify","instruction":"Play through to victory","check":{"setup":[{"target":"#play"}],"target":"#finish","observe":"#status","expected":"Won"}}`, nil
				}
				return decisionJSON("build", "worker", "Start a wave"), nil
			}
			var doc string
			publish := func(path, body string) {
				doc = body
				if path != "docs/coordinator/session.md" {
					t.Fatal(path)
				}
			}
			msg, outcome := session.workPlan(context.Background(), root, 1, publish)
			if interrupt {
				if outcome != "blocked" || !strings.Contains(msg, "budget") || !strings.Contains(doc, "[x] Build game") || !strings.Contains(doc, "[ ] Finish game") {
					t.Fatal(outcome, msg, doc)
				}
				block = false
				fresh := prototypeSession{dir: dir, brief: "build a game", team: session.team, call: session.call, note: session.note, check: session.check}
				msg, outcome = fresh.workPlan(context.Background(), root, 1, publish)
			}
			if outcome != "complete" || plans != 1 || workerCalls != 1 || !strings.Contains(doc, "A complete playable level\n\nMultiple heroes and portals") || !strings.Contains(doc, "[x] Finish game") || !strings.Contains(doc, "#finish") {
				t.Fatal(msg, plans, workerCalls, doc)
			}
			got, err := os.ReadFile(filepath.Join(root, "docs", "coordinator", "session.md"))
			if err != nil || string(got) != doc {
				t.Fatal("missing durable report", err)
			}
		})
	}
}

func TestCoordinatorBoundsProviderCallsByRemainingBudget(t *testing.T) {
	limit := 10000
	req := provider.ChatRequest{Model: "small", MaxTokens: &limit}
	p := coordinatorProvider{tracker: budget.NewTracker(&budget.Budget{MaxTokens: 500}), defaultOutput: 10000}
	out, err := p.bounded(req)
	if err != nil || out.MaxTokens == nil || *out.MaxTokens >= 500 || *out.MaxTokens <= 0 {
		t.Fatalf("bounded output: %+v %v", out, err)
	}
	p.tracker.Spend.AddTokens(499)
	if _, err := p.bounded(req); !errors.Is(err, agent.ErrBudgetExceeded) {
		t.Fatal(err)
	}
}
