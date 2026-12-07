package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/jrullan/ducklab/internal/config"
	"github.com/jrullan/ducklab/internal/tools"
	"github.com/jrullan/ducklab/internal/xplat"
)

type prototypeMilestone struct {
	Goal        string           `json:"goal"`
	Acceptance  string           `json:"acceptance"`
	Evidence    string           `json:"evidence,omitempty"`
	StartChecks *int             `json:"start_checks,omitempty"`
	Checks      []PrototypeCheck `json:"checks,omitempty"`
}

type prototypePlan struct {
	Product    string               `json:"product"`
	Milestones []prototypeMilestone `json:"milestones"`
	Deferred   []string             `json:"deferred"`
	OwnerSeq   int                  `json:"owner_seq"`
}

// The planning model may split the product description into vision and scope.
// Both forms become the same durable text before the pending milestones run.
type planningProduct string

func (p *planningProduct) UnmarshalJSON(data []byte) error {
	var description string
	if err := json.Unmarshal(data, &description); err == nil {
		*p = planningProduct(description)
		return nil
	}
	var parts struct {
		Vision string `json:"vision"`
		Scope  string `json:"assumed_release_scope"`
	}
	if err := json.Unmarshal(data, &parts); err != nil {
		return err
	}
	if strings.TrimSpace(parts.Vision) == "" || strings.TrimSpace(parts.Scope) == "" {
		return errors.New("product needs a description or both vision and assumed_release_scope")
	}
	*p = planningProduct(strings.TrimSpace(parts.Vision) + "\n\n" + strings.TrimSpace(parts.Scope))
	return nil
}

func (p prototypePlan) markdown(status string, checks []PrototypeCheck) string {
	var out strings.Builder
	fmt.Fprintf(&out, "# Project implementation plan\n\n%s\n\n%s\n\n## Milestones\n", p.Product, status)
	for _, m := range p.Milestones {
		box := " "
		if m.Evidence != "" {
			box = "x"
		}
		fmt.Fprintf(&out, "\n- [%s] %s\n  Acceptance: %s\n", box, m.Goal, m.Acceptance)
		if m.Evidence != "" {
			fmt.Fprintf(&out, "  Verified delivery: %s\n", m.Evidence)
			for _, c := range m.Checks {
				fmt.Fprintf(&out, "  Browser check: %s → %s\n", c.Target, c.Expected)
			}
		}
	}
	if len(p.Deferred) > 0 {
		out.WriteString("\n## Later product scope\n")
		for _, item := range p.Deferred {
			fmt.Fprintf(&out, "\n- %s", item)
		}
		out.WriteByte('\n')
	}
	out.WriteString("\n## Browser evidence\n")
	for _, c := range checks {
		fmt.Fprintf(&out, "\n- %s → %s (%s)\n", c.Target, c.Expected, c.Observe)
	}
	return out.String()
}

func (p *prototypeSession) workPlan(ctx context.Context, root string, ownerSeq int, publish func(string, string)) (string, string) {
	planFile := filepath.Join(p.dir, "coordinator-plan.json")
	var plan prototypePlan
	raw, err := os.ReadFile(planFile)
	if err == nil {
		err = json.Unmarshal(raw, &plan)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "Could not read the project plan: " + err.Error(), "blocked"
	}
	prototype, err := loadPrototype(p.dir)
	if err != nil {
		return err.Error(), "blocked"
	}
	save := func(status string) error {
		raw, err := json.MarshalIndent(plan, "", "  ")
		if err != nil {
			return err
		}
		if err := xplat.AtomicWrite(planFile, raw, 0600); err != nil {
			return err
		}
		name := filepath.Join("docs", "coordinator", filepath.Base(p.dir)+".md")
		path, err := tools.PathJail(root, name)
		if err != nil {
			return err
		}
		if _, err := tools.PathJail(root, name+".tmp"); err != nil {
			return err
		}
		doc := plan.markdown(status, prototype.Checks)
		if err := xplat.AtomicWrite(path, []byte(doc), 0644); err != nil {
			return err
		}
		publish(filepath.ToSlash(name), doc)
		return nil
	}
	if len(plan.Milestones) == 0 || ownerSeq > plan.OwnerSeq {
		source, err := os.OpenRoot(root)
		if err != nil {
			return err.Error(), "blocked"
		}
		product, err := source.ReadFile("PRODUCT.md")
		source.Close()
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err.Error(), "blocked"
		}
		checks, _ := json.Marshal(prototype.Checks)
		const planningPolicy = `Create the product implementation plan from ALL owner references and feedback, in the owner's language.
Infer a coherent, complete first release from the brief even when the owner supplies no milestones. For a game this means an integrated playable level with the requested genre's core systems, content variety, presentation, player choices and an ending. Treat previous checkpoints and narrow feedback as progress toward that release. Record reasonable scope assumptions in the product vision. Ask only when an unresolved decision would materially change the deliverable.
Cover every executable requirement with ordered milestones. Keep later product scope explicit with its dependencies. Do not defer core systems that can run in this environment. Finish with an end-to-end acceptance milestone exercising ordinary player controls.
Return JSON with product (a single string describing the vision and assumed release scope), milestones (pending work only, an ordered list of {goal,acceptance} strings), deferred (list of strings and reasons). For a genuinely blocking decision return {"action":"ask","instruction":"question"}.`
		prompt := planningPolicy + "\nOwner conversation:\n" + p.brief + "\nPRODUCT.md:\n" + string(product) + "\nExisting plan:\n" + string(raw) + "\nBrowser-verified interactions:\n" + string(checks)
		type planningReply struct {
			Product     planningProduct      `json:"product"`
			Milestones  []prototypeMilestone `json:"milestones"`
			Deferred    []string             `json:"deferred"`
			Action      string
			Instruction string
		}
		var revision planningReply
		var problem string
		for attempt := 0; attempt < 2; attempt++ {
			reply, err := p.call(ctx, config.RoleCoordinator, p.team["coordinator"], prompt)
			if err != nil {
				return "Planning stopped: " + err.Error(), "blocked"
			}
			revision = planningReply{}
			err = json.Unmarshal([]byte(unfence(reply)), &revision)
			if err == nil && revision.Action == "ask" && strings.TrimSpace(revision.Instruction) != "" {
				return revision.Instruction, "question"
			}
			valid := err == nil && strings.TrimSpace(string(revision.Product)) != "" && len(revision.Milestones) > 0
			for _, m := range revision.Milestones {
				valid = valid && strings.TrimSpace(m.Goal) != "" && strings.TrimSpace(m.Acceptance) != ""
			}
			if valid {
				problem = ""
				break
			}
			problem = "Coordinator did not produce a product objective and verifiable milestones."
			if err != nil {
				problem += " " + err.Error()
			}
			prompt += "\n" + problem + " Return the requested planning JSON."
		}
		if problem != "" {
			return problem, "blocked"
		}
		pending := revision.Milestones
		for i := range pending {
			pending[i] = prototypeMilestone{Goal: pending[i].Goal, Acceptance: pending[i].Acceptance}
		}
		var completed []prototypeMilestone
		for _, m := range plan.Milestones {
			if m.Evidence != "" {
				completed = append(completed, m)
			}
		}
		plan = prototypePlan{Product: string(revision.Product), Milestones: append(completed, pending...), Deferred: revision.Deferred, OwnerSeq: ownerSeq}
	}
	brief := p.brief
	for i := range plan.Milestones {
		m := &plan.Milestones[i]
		if m.Evidence != "" {
			continue
		}
		if m.StartChecks == nil {
			baseline := len(prototype.Checks)
			m.StartChecks = &baseline
		}
		if *m.StartChecks < 0 || *m.StartChecks > len(prototype.Checks) {
			return "Saved milestone evidence does not match the prototype.", "blocked"
		}
		p.startChecks = m.StartChecks
		status := fmt.Sprintf("Working on %d/%d · %s", i+1, len(plan.Milestones), m.Goal)
		if err := save(status); err != nil {
			return "Could not save the project plan: " + err.Error(), "blocked"
		}
		p.note(status)
		p.brief = brief + "\nProduct objective: " + plan.Product + "\nCurrent milestone: " + m.Goal + "\nAcceptance: " + m.Acceptance + "\nDeliver only once the checkpoint proves this milestone. Exercise normal player interactions."
		result := p.iterate(ctx)
		prototype, err = loadPrototype(p.dir)
		if err != nil {
			return err.Error(), "blocked"
		}
		if !p.delivered {
			if err := save(result); err != nil {
				return err.Error(), "blocked"
			}
			if p.question {
				return result, "question"
			}
			return result, "blocked"
		}
		m.Evidence = result
		m.Checks = prototype.Checks[*m.StartChecks:]
		if err := save("Verified · " + m.Goal); err != nil {
			return err.Error(), "blocked"
		}
		p.note("Milestone verified: " + m.Goal + " — " + result)
	}
	status := "Planned milestones complete."
	if len(plan.Deferred) > 0 {
		status += " Further product scope and its dependencies are recorded in the plan."
	}
	if err := save(status); err != nil {
		return err.Error(), "blocked"
	}
	return status, "complete"
}
