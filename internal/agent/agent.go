// Package agent implements the agentic loop: provider.Chat/ChatStream,
// tool dispatch, contract parsing, and repair. The loop is bounded by
// MaxTurns and enforces every bound.
package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jrullan/ducklab/internal/budget"
	"github.com/jrullan/ducklab/internal/config"
	"github.com/jrullan/ducklab/internal/provider"
	"github.com/jrullan/ducklab/internal/tools"
)

// Turn is one scheduled unit of conversation.
type Turn struct {
	Role                    config.Role
	Duckling                config.DucklingID
	Prompt                  string
	Toolbelt                []string
	Contract                string
	MaxTurns                int
	MaxTurnsRequested       int
	MaxTurnsSource          string
	MaxTurnsCeiling         int
	MaxTurnsCeilingSource   string
	MaxTurnsReserve         int
	MaxTurnsReserveSource   string
	MaxTurnsReserveDuckling config.DucklingID
	Anonymize               bool
	// Persona narrows the role's system prompt to the situation ("critic" for
	// a document council's reviewer). Empty keeps the role's default.
	Persona string
	// SmallSeat selects the compact plan-authoring dialect. The JSON parser
	// validates wire shape for every model; orchestration owns profile policy
	// such as the three-slice ceiling.
	SmallSeat bool
	// Round and Index identify this turn within the run, so streamed tokens
	// can be attached to it rather than to whichever turn the same duckling
	// took last.
	Round int
	Index int
	// Images are data URLs shown to a vision model with the prompt — a bug's
	// screenshot in a triage turn. Set only when the duckling can see.
	Images []string
	// ManifestAuditInputs is the canonical, task-local input used to decide
	// whether a prior manifest-critic ledger entry can be reused. Strategy owns
	// its contents because it has both the accepted SPEC ledger and the current
	// canonical manifest; the agent adds the original findings that mention the
	// task before deriving the key.
	ManifestAuditInputs map[string]json.RawMessage
	ManifestAuditPolicy string
	ManifestAuditCache  *ManifestAuditCache
	// OnManifestAuditCacheHit records reuse in the run timeline. A cache that
	// saves calls without leaving evidence would make the experiment impossible
	// to interpret after the fact.
	OnManifestAuditCacheHit func(taskID, key string)
}

// ManifestAuditCache is scoped to one strategy execution. It deliberately
// caches task fragments only: SPEC coverage is global state and must be
// recomputed for every candidate after every patch.
type ManifestAuditCache struct {
	mu      sync.Mutex
	entries map[string]ManifestAuditEntry
}

func (c *ManifestAuditCache) get(key string) (ManifestAuditEntry, bool) {
	if c == nil {
		return ManifestAuditEntry{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	return entry, ok
}

func (c *ManifestAuditCache) put(key string, entry ManifestAuditEntry) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[string]ManifestAuditEntry{}
	}
	c.entries[key] = entry
}

// Outcome is the result of a turn.
type Outcome struct {
	Text          string
	ToolCalls     []ToolCallRecord
	TokensIn      int
	TokensOut     int
	CostUSD       float64
	ContractError error
	// Parsed is the contract's typed value: *Verdict, *Choice, []Section,
	// map[string]interface{}, or nil for freeform/edits.
	Parsed interface{}
	// Pending is set when the turn stopped because a human must answer.
	Pending *tools.PendingQuestion
	// Repairs counts how many repair prompts this turn needed.
	Repairs int
	// Reasoning is the turn's accumulated thinking, joined across its model
	// calls. The deltas that streamed it are display state and are never
	// persisted (01 §5.3); this consolidated text IS the record's copy — it
	// was billed for, and without it a relaunched desktop showed a running
	// turn with its thinking gone and a finished one with none at all.
	Reasoning string
}

// ToolCallRecord records a tool call.
type ToolCallRecord struct {
	Name   string
	Args   json.RawMessage
	Result *tools.Result
	Digest string
	// Ms is how long the call took. The desktop shows it, and without it a
	// gate's cost was invisible in the record (B-545).
	Ms int64
}

// ErrTruncated is returned when a response is truncated.
var ErrTruncated = errors.New("response truncated")

// ErrContract is returned when contract parsing fails after repairs.
var ErrContract = errors.New("contract parse failed")

// ErrBudgetExceeded is returned when budget is exceeded.
var ErrBudgetExceeded = errors.New("budget exceeded")

// UncappedTurns stands in for "no cap" on the per-reply call loop. Finite,
// so I3 keeps its letter — but far beyond any use, so it never binds: the
// budget, checked before every call, is what actually guards an uncapped
// loop.
const UncappedTurns = 10000

// Loop runs the agentic loop for a single turn.
type Loop struct {
	Provider       provider.Provider
	Duckling       *DucklingConfig
	Registry       *tools.Registry
	Budget         *budget.Tracker
	MaxTurns       int
	RepairAttempts int
	// ContractRepairTimeout is the configured floor for one repair call. The
	// actual deadline grows to 1.5x the turn's slowest observed model latency so a
	// repair is never given less time than the seat demonstrably needs.
	ContractRepairTimeout time.Duration
	// NonStreamingTimeout is the configured floor for ordinary calls that do
	// not stream. Their effective stall bound grows to 1.5x the slowest
	// successful call observed in the turn, but never inherits an hours-long
	// run wallclock as its only timeout.
	NonStreamingTimeout time.Duration
	// NarratedToolLimit bounds tool-call syntax emitted as prose by a no-tools
	// seat before Ducklab asks once for the final answer directly.
	NarratedToolLimit int
	// OnDelta, if set, receives streamed text as it arrives. Display only.
	OnDelta func(turn *Turn, text string)
	// OnReasoning, if set, receives streamed thinking as it arrives. Display
	// only, and deliberately a separate callback: appending deliberation to the
	// answer would make a transcript show a model's false starts as its reply.
	//
	// A model that reasons pays for those tokens whether or not anyone sees
	// them. The parser used to read only delta.content, so thinking was
	// generated, billed, and discarded before any event existed — which is why
	// a run that looked idle for two minutes had nothing on screen to explain
	// itself.
	OnReasoning func(turn *Turn, text string)
	// RunWriter, if set, receives LLM call records.
	RunWriter RunLogWriter
	// OnToolCall, if set, receives each tool call AS IT COMPLETES. The
	// strategy layer used to emit them in a batch when the whole turn ended,
	// so a thirty-call implementer turn showed an empty timeline for its
	// entire length and then eighty ticks at once.
	OnToolCall func(turn *Turn, duckling string, rec *ToolCallRecord)
	// OnCall, if set, fires as each model call of a reply begins, with the
	// call number and the effective cap. The budget card read "default"
	// while an architect sat at 19 calls of an invisible 24 — the loop is
	// the only thing that knows both numbers.
	OnCall func(turn *Turn, n, max int)
	// OnCapNear, if set, fires once as a reply is about to spend its LAST
	// allowed model call. The person watching can lift the cap live (the
	// budget card's calls/reply "no cap"), but only if they learn in time —
	// an intake died at 12/12 with the lift sitting unticked beside it.
	OnCapNear func(turn *Turn, used, max int)
	// OnToolStart, if set, fires as a tool BEGINS executing. Completion was
	// the only event, so a gate command that ran for its whole 900s ceiling
	// was fifteen minutes of unexplained silence — the person read it as a
	// hang and aborted healthy work. The lane can now say what is running.
	OnToolStart func(turn *Turn, duckling string, name string, args json.RawMessage)
	// OnRepetitionLoop, if set, fires when streaming detects a repeated n-gram.
	OnRepetitionLoop func(turn *Turn, repeated string)
	// OnRetry, if set, hears every transient provider failure AS IT HAPPENS.
	// The retry chain used to run in total silence: a stalled stream timed
	// out at 300s, three fallback attempts re-ran the wait, and the record
	// showed nothing until the whole chain died — up to twenty minutes in
	// which a person watching an idle run had every reason to abort healthy
	// work, and did, three times (T-075).
	OnRetry func(turn *Turn, attempt int, err error)
	// OnProviderStall records that Ducklab's local non-streaming stall bound,
	// rather than the run wallclock, ended a silent provider call.
	OnProviderStall func(turn *Turn, bound time.Duration)
	// OnRecovery records a malformed-but-recoverable model response. These are
	// neither provider failures nor completed tool calls; their own events keep
	// salvaged actions and rejected arguments visible without replaying them.
	OnRecovery func(turn *Turn, kind string, data map[string]interface{})
	// CapLift, if set, is consulted before every call: true removes this
	// turn's call cap for the rest of the reply. It exists so the person
	// watching a run circle toward its cap can lift it IN FLIGHT — a
	// reviewer once died on exactly its hundredth call, and the only remedy
	// was resuming into the same ceiling. The budget still guards.
	CapLift func() bool
	// SeesImages, if set, is consulted before a turn's images are attached:
	// false withholds them, with a note in the prompt and an
	// images_withheld recovery event. It is how a seat whose endpoint
	// refused an image earlier in the run is treated as blind for its
	// following turns instead of failing on the same rejection (B-515).
	// nil attaches whatever the turn carries.
	SeesImages func() bool
}

// imagesWithheldNote and imagesRefusedNote replace the images a turn could
// not show, in the message that carried them: the prompt around them was
// written for a seat that sees, and without the note the seat would look for
// the pictures or claim to have seen them.
const (
	imagesWithheldNote = "[Ducklab: no image is attached to this message — this seat's endpoint rejected image input earlier " +
		"(no vision support loaded). Work from the text alone; do not look for the images or claim to have seen them.]"
	imagesRefusedNote = "[Ducklab: the images for this message were removed — the endpoint rejected image input " +
		"(no vision support loaded). Work from the text alone; do not look for the images or claim to have seen them.]"
)

// withoutImages returns msgs with every image removed and note appended to
// each message that carried one. msgs itself is not modified.
func withoutImages(msgs []provider.Message, note string) ([]provider.Message, int) {
	out := make([]provider.Message, len(msgs))
	removed := 0
	for i, m := range msgs {
		if len(m.Images) > 0 {
			removed += len(m.Images)
			m.Images = nil
			m.Content = strings.TrimRight(m.Content, "\n") + "\n\n" + note
		}
		out[i] = m
	}
	return out, removed
}

// RunLogWriter is the interface for writing LLM call records.
type RunLogWriter interface {
	AppendLLM(call *LLMCallRecord) error
}

// LLMCallRecord is a record of an LLM call for logging.
type LLMCallRecord struct {
	Duckling string
	Provider string
	// Upstream is who OpenRouter actually routed the call to — the pool
	// member, not the gateway. Empty for direct endpoints.
	Upstream     string
	Model        string
	Role         string
	Request      map[string]interface{}
	Response     map[string]interface{}
	Usage        map[string]interface{}
	CostUSD      float64
	LatencyMs    int64
	Attempt      int
	Estimated    bool
	CostSource   string
	FinishReason string
}

// DucklingConfig holds the duckling's configuration for the loop.
type DucklingConfig struct {
	ID       config.DucklingID
	Provider config.ProviderID
	Model    string
	Params   config.SamplingParams
	Caps     provider.Capabilities
	Cost     config.Cost
}

// RunTurn executes a single conversation turn.
func RunTurn(ctx context.Context, loop *Loop, turn *Turn, ectx *tools.ExecContext) (*Outcome, error) {
	outcome := &Outcome{}
	var slowestCallLatency time.Duration
	narrationRecoveries := 0
	// A budget is a deadline, not merely a checkpoint between calls. The local
	// Qwen plan crossed its 30-minute cap inside one 139-second generation;
	// every provider path in this turn inherits the remaining run deadline.
	if loop.Budget != nil {
		budgetCtx, cancel := loop.Budget.Context(ctx)
		defer cancel()
		ctx = budgetCtx
	}
	if ectx != nil {
		ectx.BeginTurn()
	}

	// Determine dialect
	useNative := loop.Duckling.Caps.NativeTools

	// Build messages. Tool execution has always used loop.Registry, but the
	// text-protocol catalogue read only ExecContext.Registry. Production run
	// contexts do not populate that optional field, so local models were shown
	// bare tool names without descriptions or schemas and had to guess their
	// arguments. Keep execution state untouched and enrich only the prompt view.
	messageContext := ectx
	if ectx != nil && ectx.Registry == nil && loop.Registry != nil {
		copy := *ectx
		copy.Registry = loop.Registry
		messageContext = &copy
	}
	messages := BuildMessages(turn, messageContext, useNative)
	// A seat known not to see is not sent images it would only be refused.
	if len(turn.Images) > 0 && loop.SeesImages != nil && !loop.SeesImages() {
		var withheld int
		messages, withheld = withoutImages(messages, imagesWithheldNote)
		if loop.OnRecovery != nil {
			loop.OnRecovery(turn, "images_withheld", map[string]interface{}{
				"images": withheld,
				"reason": "the seat's endpoint rejected image input; the turn continues without images",
			})
		}
	}

	// Build tool definitions for native dialect
	var nativeTools []provider.Tool
	if useNative {
		for _, name := range turn.Toolbelt {
			t, err := loop.Registry.Get(name)
			if err != nil {
				continue
			}
			nativeTools = append(nativeTools, provider.Tool{
				Type: "function",
				Function: provider.ToolFunction{
					Name:        t.Name(),
					Description: t.Description(),
					Parameters:  t.Schema(),
				},
			})
		}
	}

	maxTurns := turn.MaxTurns
	if maxTurns <= 0 {
		maxTurns = loop.MaxTurns
	}
	if maxTurns <= 0 {
		maxTurns = 24
	}
	requestedMax := turn.MaxTurnsRequested
	if requestedMax <= 0 {
		requestedMax = maxTurns
	}
	// Strategy normally supplies the already-clamped effective value. Keep the
	// transport boundary safe for direct callers too: a declared invariant is
	// authoritative even when MaxTurns accidentally carries the request.
	if turn.MaxTurnsCeiling > 0 && maxTurns > turn.MaxTurnsCeiling {
		maxTurns = turn.MaxTurnsCeiling
	}
	maxSource := turn.MaxTurnsSource
	if maxSource == "" {
		maxSource = "script default"
	}

	var conversation []provider.Message
	conversation = append(conversation, messages...)

	for turnNum := 1; ; turnNum++ {
		// A live lift lands between calls: the cap disappears mid-reply
		// instead of after the death it was about to cause.
		if requestedMax < UncappedTurns && loop.CapLift != nil && loop.CapLift() {
			requestedMax = UncappedTurns
			maxSource = "live no-cap"
			maxTurns = requestedMax
			if turn.MaxTurnsCeiling > 0 && maxTurns > turn.MaxTurnsCeiling {
				maxTurns = turn.MaxTurnsCeiling
			}
		}
		// Check after the live flag. A person can lift while the previous model
		// call is in flight; checking in the for condition discarded that lift
		// before the loop body had a chance to observe it.
		if turnNum > maxTurns {
			break
		}
		turn.MaxTurnsRequested = requestedMax
		turn.MaxTurnsSource = maxSource
		if turnNum == maxTurns && maxTurns < UncappedTurns && loop.OnCapNear != nil {
			loop.OnCapNear(turn, turnNum-1, maxTurns)
		}
		if loop.OnCall != nil {
			loop.OnCall(turn, turnNum, maxTurns)
		}

		// Budget check
		// The outcome, not nil: by the time a budget runs out the turn has
		// usually done real work — tool calls, tokens, cost — and returning nil
		// threw all of it away. One run patched a file seventeen times and its
		// transcript recorded four events, not one of them naming a tool call.
		if msg, exceeded := loop.Budget.Check(); exceeded {
			return outcome, fmt.Errorf("%w: %s", ErrBudgetExceeded, msg)
		}

		// Build request
		req := provider.ChatRequest{
			Model:    loop.Duckling.Model,
			Messages: conversation,
		}
		// Native providers receive a freshly filtered function list below. Text
		// protocol models otherwise keep seeing the original, static catalogue
		// after a research brake closes observational tools, and small models can
		// spend every remaining call requesting tools that are now refused. Give
		// them the same live availability update as an immediate instruction.
		if !useNative {
			if update := textToolAvailabilityUpdate(turn, ectx); update != "" {
				req.Messages = append(append([]provider.Message{}, conversation...), provider.Message{
					Role: "user", Content: update,
				})
			}
		}
		// No tools once a result closed tool use for this reply: the seat
		// answers in text with what it has (tools.Result.EndTurn).
		if useNative && !(ectx != nil && ectx.ToolsClosed) {
			for _, tool := range nativeTools {
				if ectx == nil || ectx.ToolAvailable(tool.Function.Name) {
					req.Tools = append(req.Tools, tool)
				}
			}
		}
		if loop.Duckling.Params.Temperature != nil {
			req.Temperature = loop.Duckling.Params.Temperature
		}
		if loop.Duckling.Params.TopP != nil {
			req.TopP = loop.Duckling.Params.TopP
		}
		req.MaxTokens = outputCapForContract(loop.Duckling.Params.MaxTokens, turn.Contract)
		if len(loop.Duckling.Params.Stop) > 0 {
			req.Stop = loop.Duckling.Params.Stop
		}

		// Thinking suppression
		if loop.Duckling.Params.DisableThinking {
			applyThinkingSuppression(&req, loop.Duckling.Caps)
		}

		// Make the call. Thought-only replies are retried IN PLACE: a model
		// that returns seventy tokens of hidden reasoning and no answer has
		// glitched, not run out of room — and one bad sample among fifty good
		// calls used to kill the whole run, with the killing call absent from
		// llm.jsonl because the guard returned before the record was written.
		const thoughtOnlyAttempts = 3
		var resp provider.ChatResponse
		var err error
		var start time.Time
		var calc provider.CostCalculator
		var cost float64
		var salvagedReasoningCall *TextToolCall
		emptyCompletionAttempts := 0
		reasoningOnlyAttempts := 0
		imagesRefused := false
		for attempt := 1; ; attempt++ {
			start = time.Now()
			resp, err = chatMaybeStreaming(ctx, loop, turn, req, slowestCallLatency)
			callLatency := time.Since(start)
			if err == nil && callLatency > slowestCallLatency {
				slowestCallLatency = callLatency
			}
			if errors.Is(err, ErrRepetitionLoop) && attempt == 1 {
				if loop.OnRepetitionLoop != nil {
					loop.OnRepetitionLoop(turn, repetitionLoopText(err))
				}
				req.Messages = append(req.Messages, provider.Message{Role: "user", Content: fmt.Sprintf("A repetition loop was detected (%s). Stop repeating it and answer directly.", repetitionLoopText(err))})
				continue
			}

			if err != nil && provider.IsTransient(err) {
				// Retry with backoff — VISIBLY. Each transient failure lands
				// on the record before the next attempt starts, so a stalled
				// provider reads as "retrying (2)" instead of as death.
				if loop.OnRetry != nil {
					loop.OnRetry(turn, 1, err)
				}
				retryPolicy := provider.DefaultRetryPolicy()
				extra := 1
				err = provider.Retry(ctx, retryPolicy, func() error {
					var rerr error
					resp, rerr = chatNonStreaming(ctx, loop, turn, req, slowestCallLatency)
					if rerr != nil && provider.IsTransient(rerr) && loop.OnRetry != nil {
						extra++
						loop.OnRetry(turn, extra, rerr)
					}
					return rerr
				})
			}
			// The endpoint rejected the images (B-515): the seat cannot see,
			// whatever its configuration says. The turn's text is still worth
			// answering, so the same call is retried ONCE without any image and
			// with a note saying why; the rejection itself stays on the record.
			// Only an image-bearing request qualifies, and only once per call,
			// so a second rejection is an ordinary failure, never a loop.
			if err != nil && provider.IsVisionUnsupported(err) && !imagesRefused && RequestCarriesImages(req) {
				imagesRefused = true
				if loop.RunWriter != nil {
					loop.RunWriter.AppendLLM(&LLMCallRecord{
						Duckling:     string(loop.Duckling.ID),
						Provider:     string(loop.Duckling.Provider),
						Model:        loop.Duckling.Model,
						Role:         string(turn.Role),
						Request:      requestMap(req),
						Response:     map[string]interface{}{"error": err.Error()},
						LatencyMs:    time.Since(start).Milliseconds(),
						Attempt:      attempt,
						FinishReason: "error",
					})
				}
				var removed int
				req.Messages, removed = withoutImages(req.Messages, imagesRefusedNote)
				conversation, _ = withoutImages(conversation, imagesRefusedNote)
				if loop.OnRecovery != nil {
					loop.OnRecovery(turn, "images_refused", map[string]interface{}{
						"images": removed,
						"error":  err.Error(),
						"reason": "the endpoint rejected image input; retrying this call once without images",
					})
				}
				continue
			}
			if err != nil {
				callErr := providerCallError(loop.Budget, err)
				// The call that failed, on the record. Only successful calls
				// were written, so a run that died on its third attempt left
				// two entries and no trace of the one that killed it — and
				// llm.jsonl is the one place that could have said what was
				// sent.
				if loop.RunWriter != nil {
					loop.RunWriter.AppendLLM(&LLMCallRecord{
						Duckling:     string(loop.Duckling.ID),
						Provider:     string(loop.Duckling.Provider),
						Model:        loop.Duckling.Model,
						Role:         string(turn.Role),
						Request:      requestMap(req),
						Response:     map[string]interface{}{"error": err.Error()},
						LatencyMs:    time.Since(start).Milliseconds(),
						Attempt:      attempt,
						FinishReason: "error",
					})
				}
				return outcome, callErr
			}

			// Record usage PER ATTEMPT: a glitched reply still billed its
			// reasoning tokens, and a budget that ignores them lies.
			calc = provider.CostCalculator{
				InputPerMTok:  loop.Duckling.Cost.InputPerMTok,
				OutputPerMTok: loop.Duckling.Cost.OutputPerMTok,
			}
			cost = calc.Cost(resp.Usage)
			loop.Budget.Record(resp.Usage.PromptTokens, resp.Usage.CompletionTokens, cost)
			outcome.TokensIn += resp.Usage.PromptTokens
			outcome.TokensOut += resp.Usage.CompletionTokens
			outcome.CostUSD += cost

			if len(resp.Choices) == 0 {
				return outcome, fmt.Errorf("no response choices")
			}
			c := &resp.Choices[0]

			// Separate an inline reasoning block before anything reads the
			// content. Doing it here means every downstream path — contract
			// parsing, tool extraction, the transcript — sees the answer and
			// not the thinking.
			//
			// The thinking is kept rather than deleted: it was paid for, and
			// the run view has a place to show it. Discarding it here is why a
			// model that inlines its reasoning had an empty thinking section
			// while its deliberation filled the answer lane.
			if answer, thought := splitThinking(c.Message.Content); thought != "" {
				c.Message.Content = answer
				c.Message.Reasoning = joinReasoning(c.Message.Reasoning, thought)
			} else {
				c.Message.Content = answer
			}

			// A local reasoning parser can swallow a complete action when the
			// model omits </think>. Recover an unambiguous, valid call before the
			// thought-only guard throws it away (B-403).
			salvagedReasoningCall = nil
			if c.Message.Content == "" && len(c.Message.ToolCalls) == 0 {
				salvagedReasoningCall = parseReasoningToolCall(c.Message.Reasoning)
				if salvagedReasoningCall != nil && loop.OnRecovery != nil {
					loop.OnRecovery(turn, "tool_call_salvaged_from_reasoning", map[string]interface{}{
						"tool":           salvagedReasoningCall.Name,
						"reasoning_head": firstChars(c.Message.Reasoning, 240),
					})
				}
			}

			// A response with tokens spent and nothing to show. Two different
			// faults share this shape: a reply budget genuinely consumed by
			// thinking (thousands of tokens — retrying buys nothing), and a
			// stochastic empty reply (a handful of tokens — retrying is the
			// whole fix). Each gets its own advice, and neither escapes the
			// record.
			if c.Message.Content == "" && len(c.Message.ToolCalls) == 0 && salvagedReasoningCall == nil {
				reasoningOnly := strings.TrimSpace(c.Message.Reasoning) != ""
				kind := "empty_completion"
				message := "empty completion: no content, reasoning, or tool calls"
				if reasoningOnly {
					kind = "reasoning_only"
					message = "reasoning-only reply: no content or tool calls"
					reasoningOnlyAttempts++
				} else {
					emptyCompletionAttempts++
				}
				if loop.RunWriter != nil {
					loop.RunWriter.AppendLLM(&LLMCallRecord{
						Duckling: string(loop.Duckling.ID),
						Provider: string(loop.Duckling.Provider),
						Model:    loop.Duckling.Model,
						Role:     string(turn.Role),
						Request:  requestMap(req),
						// The hidden reasoning is the only evidence of what the
						// model was doing for those tokens; a record that keeps
						// just the error cannot be diagnosed (Neocapture, a
						// 373 s thought-only revision turn, 2026-08-29).
						Response: map[string]interface{}{
							"error":            message,
							"completion_class": kind,
							"reasoning_chars":  len(c.Message.Reasoning),
							"reasoning_head":   firstChars(c.Message.Reasoning, 2000),
							"reasoning_tail":   lastChars(c.Message.Reasoning, 1000),
						},
						Usage:        usageMap(resp.Usage, c.Message),
						LatencyMs:    time.Since(start).Milliseconds(),
						Attempt:      attempt,
						FinishReason: kind,
					})
				}
				exhausted := 2000
				if req.MaxTokens != nil {
					exhausted = *req.MaxTokens * 9 / 10
				}
				if reasoningOnly && resp.Usage.CompletionTokens >= exhausted {
					return outcome, fmt.Errorf("%w: %s spent %d tokens on hidden reasoning and returned no answer; "+
						"raise max_tokens for this duckling, or disable thinking at the endpoint",
						ErrThoughtOnly, loop.Duckling.ID, resp.Usage.CompletionTokens)
				}
				if attempt < thoughtOnlyAttempts {
					previous := "an empty completion"
					if reasoningOnly {
						previous = "reasoning but no visible answer"
					}
					req.Messages = append(append([]provider.Message{}, req.Messages...), provider.Message{
						Role: "user",
						Content: fmt.Sprintf("Attempt %d returned %s. ", attempt, previous) +
							"Put the tool call or final message outside the thinking block.",
					})
					continue
				}
				if reasoningOnlyAttempts == 0 {
					return outcome, fmt.Errorf("%w: %s returned %d empty completions (no content, reasoning, or tool calls); retry the endpoint or use its fallback",
						ErrEmptyCompletion, loop.Duckling.ID, emptyCompletionAttempts)
				}
				return outcome, fmt.Errorf("%w: %s returned %d empty completion(s) and %d reasoning-only completion(s) across %d attempts; "+
					"the last reasoning began %q",
					ErrThoughtOnly, loop.Duckling.ID, emptyCompletionAttempts, reasoningOnlyAttempts, attempt,
					firstChars(strings.TrimSpace(c.Message.Reasoning), 160))
			}
			break
		}

		choice := resp.Choices[0]
		if choice.Message.Reasoning != "" {
			outcome.Reasoning = joinReasoning(outcome.Reasoning, choice.Message.Reasoning)
		}
		finishReason := choice.FinishReason
		invalidNativeCall, invalidTool := invalidNativeToolCall(choice.Message.ToolCalls)

		// Log the LLM call
		if loop.RunWriter != nil {
			latencyMs := time.Since(start).Milliseconds()
			reqMap := requestMap(req)
			respMap := map[string]interface{}{
				"content":       choice.Message.Content,
				"finish_reason": finishReason,
			}
			if choice.Message.Reasoning != "" {
				// Persist the separated text beside the accounting. Events carry
				// the turn aggregate, but llm.jsonl is the only record that can
				// attribute reasoning cost to one provider call.
				respMap["reasoning"] = choice.Message.Reasoning
			}
			if len(choice.Message.ToolCalls) > 0 {
				respMap["tool_calls"] = choice.Message.ToolCalls
			}
			loop.RunWriter.AppendLLM(&LLMCallRecord{
				Duckling:     string(loop.Duckling.ID),
				Provider:     string(loop.Duckling.Provider),
				Upstream:     resp.Upstream,
				Model:        loop.Duckling.Model,
				Role:         string(turn.Role),
				Request:      reqMap,
				Response:     respMap,
				Usage:        usageMap(resp.Usage, choice.Message),
				CostUSD:      cost,
				LatencyMs:    latencyMs,
				Attempt:      1,
				CostSource:   calc.CostSource(resp.Usage),
				FinishReason: finishReason,
			})
		}
		// Providers are expected to honor the context deadline, but a local
		// endpoint or transport may return a completed response after it. Record
		// that response, then stop before tools, repairs, or another model call.
		if msg, exceeded := loop.Budget.CheckWallclock(); exceeded {
			return outcome, fmt.Errorf("%w: %s", ErrBudgetExceeded, msg)
		}

		// A no-tools reviewer can still narrate an imaginary tool transcript in
		// ordinary content. Letting that prose fall through to generic contract
		// repair costs another full reasoning pass and hides the actual mistake.
		// At the configured boundary, ask exactly once for the role's final
		// contract; a second violation fails explicitly instead of circling.
		if len(turn.Toolbelt) == 0 {
			limit := loop.NarratedToolLimit
			if limit <= 0 {
				limit = 2
			}
			if count := narratedToolCalls(choice.Message.Content); count >= limit {
				narrationRecoveries++
				if loop.OnRecovery != nil {
					loop.OnRecovery(turn, "narrated_tool_calls_bounded", map[string]interface{}{
						"count": count, "limit": limit,
					})
				}
				if narrationRecoveries > 1 {
					return outcome, fmt.Errorf("%w: %s narrated %d unavailable tool calls again after the direct-answer instruction", ErrNoAnswer, turn.Role, count)
				}
				conversation = append(conversation, provider.Message{Role: "assistant", Content: choice.Message.Content})
				conversation = append(conversation, provider.Message{Role: "user", Content: noToolsConclusionInstruction(turn.Contract)})
				continue
			}
		}

		// Never replay malformed native arguments. vLLM validates every prior
		// tool call in the next request; one unterminated JSON string otherwise
		// poisons the whole conversation permanently. A malformed call that used
		// the full output allowance is classified as truncation and steered
		// toward a smaller patch (B-405).
		if invalidNativeCall {
			cap := 0
			if req.MaxTokens != nil {
				cap = *req.MaxTokens
			}
			truncated := provider.IsLength(finishReason) || cap > 0 && resp.Usage.CompletionTokens >= cap
			kind := "malformed_tool_call_recovered"
			nudge := fmt.Sprintf("Your %s tool call had invalid JSON arguments and was not executed or added to history. Resend one valid, smaller tool call.", invalidTool)
			if truncated {
				kind = "tool_call_truncated"
				nudge = fmt.Sprintf("Your %s tool call was cut at max_tokens=%d and was not executed or added to history. Use fs_patch or split the edit into smaller calls; do not resend the full file.", invalidTool, cap)
			}
			if loop.OnRecovery != nil {
				loop.OnRecovery(turn, kind, map[string]interface{}{
					"tool":              invalidTool,
					"max_tokens":        cap,
					"completion_tokens": resp.Usage.CompletionTokens,
				})
			}
			conversation = append(conversation, provider.Message{Role: "user", Content: nudge})
			continue
		}

		// Handle truncation
		//
		// The nudge used to be appended to `conversation` and then the *same*
		// req was resent. req.Messages was assigned before the append and
		// carries its own length, so the new message never reached the model:
		// the retry was the identical request, and it produced the identical
		// answer.
		//
		// That is how a run was lost. A model deliberating in circles — "let me
		// implement this now… actually, I just realized…" a dozen times over —
		// filled its output budget, got a retry that said nothing, filled it
		// again, and the run was marked FAILED.
		if salvagedReasoningCall == nil && provider.IsLength(finishReason) {
			// A document turn that hit the cap is not deliberating — the
			// document does not fit. "Be brief" cannot shrink a 36-section
			// spec into the same budget; the retry burned a full duplicate
			// call and died on the same wall, twice, for one real user. Fail
			// now, naming the wall and where the lever is.
			if strings.HasPrefix(turn.Contract, "markdown_sections") {
				cap := 0
				if req.MaxTokens != nil {
					cap = *req.MaxTokens
				}
				if resp.Upstream != "" && req.MaxTokens != nil && resp.Usage.CompletionTokens > 0 && resp.Usage.CompletionTokens < *req.MaxTokens {
					return outcome, fmt.Errorf("%w: the whole document did not fit: the serving endpoint (%s via OpenRouter) stopped at %d output tokens; pin a provider with a higher cap in this duckling's OpenRouter endpoint, or draft with another duckling", ErrTruncated, resp.Upstream, resp.Usage.CompletionTokens)
				}
				return outcome, fmt.Errorf("%w: the whole document did not fit in %s's output cap "+
					"(%d tokens). Raise max_tokens on this duckling (Ducklings → sampling params), "+
					"or draft with a duckling that has a higher cap", ErrTruncated, loop.Duckling.ID, cap)
			}
			retry := req
			// A fresh slice, so the nudge is actually in the request and the
			// original conversation is not mutated by an aliased append.
			retry.Messages = append(append([]provider.Message{}, conversation...), provider.Message{
				Role: "user",
				Content: "Your previous reply was cut off because it was too long. " +
					"Stop deliberating and act: call a tool, or give your final answer in " +
					"a few sentences. If you have concluded that the task needs no change, " +
					"say exactly that and stop.",
			})
			resp2, err2 := chatNonStreaming(ctx, loop, turn, retry, slowestCallLatency)
			if err2 != nil || len(resp2.Choices) == 0 {
				return outcome, ErrTruncated
			}
			choice = resp2.Choices[0]
			finishReason = choice.FinishReason
			if provider.IsLength(finishReason) {
				cap := 0
				if req.MaxTokens != nil {
					cap = *req.MaxTokens
				}
				if resp2.Upstream != "" && req.MaxTokens != nil && resp2.Usage.CompletionTokens > 0 && resp2.Usage.CompletionTokens < *req.MaxTokens {
					return outcome, fmt.Errorf("%w: the serving endpoint (%s via OpenRouter) stopped at %d output tokens twice; pin a provider with a higher cap in this duckling's OpenRouter endpoint, or use another duckling", ErrTruncated, resp2.Upstream, resp2.Usage.CompletionTokens)
				}
				return outcome, fmt.Errorf("%w: %s filled its output cap (%d tokens) twice. "+
					"Raise max_tokens on this duckling (Ducklings → sampling params)",
					ErrTruncated, loop.Duckling.ID, cap)
			}
			// The retried answer is what the turn continues from, so the
			// conversation must carry the nudge that produced it.
			conversation = retry.Messages
		}

		if salvagedReasoningCall != nil {
			// Canonical before execution: a delete removes the file that lets
			// "/obsolete.txt" be read as a project path (review of #145).
			salvagedArgs := tools.CanonicalToolArgs(ectx, salvagedReasoningCall.Name, salvagedReasoningCall.Args)
			result, terr := executeTextToolCall(ctx, loop, ectx, salvagedReasoningCall, turn)
			if errors.Is(terr, tools.ErrHumanNeeded) {
				outcome.Pending = ectx.Pending
				return outcome, terr
			}
			conversation = append(conversation, provider.Message{
				Role: "assistant", Content: fmt.Sprintf("[Ducklab recovered a %s tool call from the reasoning channel.]", salvagedReasoningCall.Name),
			})
			conversation = append(conversation, provider.Message{
				Role: "user", Content: fmt.Sprintf("Tool result for %s:\n%s", salvagedReasoningCall.Name, result.Content),
			})
			rec := ToolCallRecord{
				Name: salvagedReasoningCall.Name, Args: salvagedArgs,
				Result: result, Digest: tools.Digest(salvagedArgs),
			}
			outcome.ToolCalls = append(outcome.ToolCalls, rec)
			if loop.OnToolCall != nil {
				loop.OnToolCall(turn, string(loop.Duckling.ID), &rec)
			}
			continue
		}

		// Handle content filter
		if finishReason == provider.FinishContentFilter {
			return outcome, fmt.Errorf("content filter blocked response")
		}

		// Handle tool calls (native dialect)
		//
		// Gated on the tool calls themselves, not only on finish_reason. A
		// streamed response does not always carry one — the chunk that would
		// have said "tool_calls" can be absent — and gating on the reason
		// alone meant the calls were dropped in silence and the turn ended
		// treating the model's own narration as its final answer.
		//
		// Measured as an A/B on the same task and the same ducklings: without
		// streaming the implementer made five calls, patched the file and
		// passed; with streaming it made two, never patched, and the reviewer
		// was handed nothing to review.
		if useNative && (provider.IsToolCalls(finishReason) || len(choice.Message.ToolCalls) > 0) {
			// Preserve narration accompanying tool calls as the partial draft so
			// a budget interruption can checkpoint what the model had concluded.
			if strings.TrimSpace(choice.Message.Content) != "" {
				outcome.Text = choice.Message.Content
			}
			toolCalls := choice.Message.ToolCalls
			conversation = append(conversation, choice.Message)
			for _, tc := range toolCalls {
				// The record carries the canonical path the tool acted on, so the
				// run's written-path list, its restore scope and retry evidence
				// see "tests/x", not the "/tests/x" a model spelled (#145). It is
				// computed before execution: a delete removes the file that lets
				// "/obsolete.txt" be read as a project path.
				nativeArgs := tools.CanonicalToolArgs(ectx, tc.Function.Name, json.RawMessage(tc.Function.Arguments))
				started := time.Now()
				result, terr := executeToolCall(ctx, loop, ectx, tc, turn)
				elapsed := time.Since(started).Milliseconds()
				if errors.Is(terr, tools.ErrHumanNeeded) {
					outcome.Pending = ectx.Pending
					return outcome, terr
				}
				conversation = append(conversation, provider.Message{
					Role:       "tool",
					ToolCallID: tc.ID,
					Content:    result.Content,
				})
				rec := ToolCallRecord{
					Name:   tc.Function.Name,
					Args:   nativeArgs,
					Result: result,
					Digest: tools.Digest(nativeArgs),
					Ms:     elapsed,
				}
				outcome.ToolCalls = append(outcome.ToolCalls, rec)
				if loop.OnToolCall != nil {
					loop.OnToolCall(turn, string(loop.Duckling.ID), &rec)
				}
			}
			continue
		}

		// Handle text protocol (Dialect B)
		if !useNative {
			text := choice.Message.Content
			// Check for tool call in text
			toolCall, remainingText := parseTextToolCall(text)
			if toolCall != nil {
				textArgs := tools.CanonicalToolArgs(ectx, toolCall.Name, toolCall.Args)
				started := time.Now()
				result, terr := executeTextToolCall(ctx, loop, ectx, toolCall, turn)
				elapsed := time.Since(started).Milliseconds()
				if errors.Is(terr, tools.ErrHumanNeeded) {
					outcome.Pending = ectx.Pending
					return outcome, terr
				}
				conversation = append(conversation, provider.Message{
					Role:    "assistant",
					Content: text,
				})
				conversation = append(conversation, provider.Message{
					Role:    "user",
					Content: fmt.Sprintf("Tool result for %s:\n%s", toolCall.Name, result.Content),
				})
				rec := ToolCallRecord{
					Name:   toolCall.Name,
					Args:   textArgs,
					Result: result,
					Digest: tools.Digest(textArgs),
					Ms:     elapsed,
				}
				outcome.ToolCalls = append(outcome.ToolCalls, rec)
				if loop.OnToolCall != nil {
					loop.OnToolCall(turn, string(loop.Duckling.ID), &rec)
				}
				continue
			}
			// A coding seat cannot turn an unverified mutation into a completion
			// report merely by stopping early. Give it the remaining calls to run
			// the same deterministic gate that will decide the round.
			if needsImplementationVerification(turn, ectx) && turnNum < maxTurns {
				conversation = append(conversation, provider.Message{Role: "assistant", Content: remainingText})
				conversation = append(conversation, provider.Message{Role: "user", Content: "COMPLETION REJECTED: you changed files after the last green gate. Call verify_run now. If it is red, repair the exact blocker; only report completion after it is green."})
				continue
			}
			// No tool call; this is the final answer
			outcome.Text = remainingText
			break
		}

		// Native dialect, no tool calls: final answer
		if provider.IsStop(finishReason) {
			outcome.Text = choice.Message.Content
			break
		}
	}

	// Record turn
	loop.Budget.RecordTurn()

	// The loop ended by running out of turns, not by the model answering.
	//
	// This used to fail the whole run — which threw away every OTHER turn's
	// work with it. A critic surveying a real codebase spent all 40 of its
	// calls reading and searching, legitimately, ran out mid-verification,
	// and the architect's perfectly good draft died with the run. Twice.
	// A model out of looking is not a model with nothing to say: it gets ONE
	// final call, tools withheld, to answer from what it has seen — a
	// reviewer's honest verdict at that point is request-changes naming what
	// it could not verify, which the loop can act on, unlike a corpse.
	if len(outcome.ToolCalls) > 0 && !substantiveAnswer(outcome.Text) {
		finalMessages := append([]provider.Message{}, conversation...)
		// Text-protocol seats were still shown the initial tool catalogue in
		// their system message. Merely saying "no more tools" at the end lost
		// that instruction conflict: at the cap, Qwen repeatedly emitted one
		// more perfectly valid ducklab envelope as its inert final answer. Strip
		// the catalogue and protocol grammar from the forced conclusion request.
		if !useNative {
			finalMessages = closeTextToolProtocol(finalMessages)
		}
		final := provider.ChatRequest{
			Model: loop.Duckling.Model,
			Messages: append(finalMessages, provider.Message{
				Role: "user",
				Content: "You are out of tool calls. Answer the original task NOW from " +
					"what you have already gathered — no more tools will be executed. " +
					"Do not emit a ducklab fence, a tool name, or a proposed tool call. " +
					"If your answer follows a contract (a verdict, a choice), emit it " +
					"now. Anything you could not verify, state as such inside the " +
					"answer rather than refusing to answer.",
			}),
		}
		final.MaxTokens = outputCapForContract(loop.Duckling.Params.MaxTokens, turn.Contract)
		if loop.Duckling.Params.DisableThinking {
			applyThinkingSuppression(&final, loop.Duckling.Caps)
		}
		if resp, cost, err := chatForcedConclusion(ctx, loop, turn, final, 1, slowestCallLatency); err != nil {
			return outcome, err
		} else if len(resp.Choices) > 0 {
			outcome.TokensIn += resp.Usage.PromptTokens
			outcome.TokensOut += resp.Usage.CompletionTokens
			outcome.CostUSD += cost
			answer, thought := splitThinking(resp.Choices[0].Message.Content)
			outcome.Reasoning = joinReasoning(outcome.Reasoning, thought)
			outcome.Text = answer
			// Some small text-protocol models reproduce the now-inert tool
			// envelope even after the grammar is removed. Give that protocol
			// debris one bounded reformulation call; never execute it.
			if !useNative {
				if toolCall, _ := parseTextToolCall(answer); toolCall != nil {
					retry := final
					retry.Messages = append(append([]provider.Message{}, final.Messages...), provider.Message{
						Role: "user",
						Content: "Your previous response was rejected because it was still a tool-call envelope. " +
							"Rewrite the intended result as ordinary prose or the requested JSON contract only. " +
							"Do not mention or spell any tool name, arguments, fence, or call syntax.",
					})
					if second, secondCost, secondErr := chatForcedConclusion(ctx, loop, turn, retry, 2, slowestCallLatency); secondErr != nil {
						return outcome, secondErr
					} else if len(second.Choices) > 0 {
						outcome.TokensIn += second.Usage.PromptTokens
						outcome.TokensOut += second.Usage.CompletionTokens
						outcome.CostUSD += secondCost
						var secondThought string
						outcome.Text, secondThought = splitThinking(second.Choices[0].Message.Content)
						outcome.Reasoning = joinReasoning(outcome.Reasoning, secondThought)
					}
				}
			}
		}
	}
	if len(outcome.ToolCalls) > 0 && !substantiveAnswer(outcome.Text) {
		advice := "Raise the turn cap for this role, or the task needs narrowing"
		if turn.MaxTurnsReserve > 0 && maxTurns == turn.MaxTurnsReserve {
			advice = "Raise defaults.small_seat_pair_reserve in Settings, set a run calls/reply override, or narrow the task"
		}
		return outcome, fmt.Errorf(
			"%w: %s used all %d of its turns calling tools and never gave a substantive answer "+
				"(%d tool calls), even when asked to conclude without them. %s",
			ErrNoAnswer, turn.Role, maxTurns, len(outcome.ToolCalls), advice)
	}
	if !substantiveAnswer(outcome.Text) {
		return outcome, fmt.Errorf("%w: %s returned only whitespace or Markdown fences", ErrNoAnswer, turn.Role)
	}

	// Parse contract. The parsed value is kept: pair needs the reviewer's
	// findings and tournament needs the judge's choice.
	parsed, err := ParseContract(turn.Contract, outcome.Text)
	if err == nil && ectx != nil && ectx.NormalizeContract != nil {
		var changed bool
		changed, err = ectx.NormalizeContract(turn.Role, turn.Contract, parsed)
		if err == nil && changed {
			if normalized, marshalErr := json.Marshal(parsed); marshalErr == nil {
				outcome.Text = string(normalized)
			} else {
				err = fmt.Errorf("marshal normalized contract: %w", marshalErr)
			}
		}
	}
	if err != nil {
		repairedText, repairedVal, attempts, rerr := repairContract(ctx, loop, turn, conversation, outcome.Text, err, ectx, adaptiveRepairTimeout(loop.ContractRepairTimeout, slowestCallLatency))
		outcome.Repairs = attempts
		if rerr != nil {
			// Preserve both layers. The original failure explains why repair
			// began; the repair failure names the exact fragment that prevented
			// recovery. Reporting only the former made four hidden audit calls
			// look like they never happened.
			outcome.ContractError = fmt.Errorf("%s contract (role %s): initial parse: %v; repair failed: %w", turn.Contract, turn.Role, err, rerr)
			return outcome, fmt.Errorf("%w: %v", ErrContract, outcome.ContractError)
		}
		outcome.Text = repairedText
		parsed = repairedVal
	}
	outcome.Parsed = parsed

	return outcome, nil
}

func providerCallError(tracker *budget.Tracker, err error) error {
	callErr := fmt.Errorf("provider chat: %w", err)
	if tracker == nil {
		return callErr
	}
	// OpenAI-compatible transports intentionally classify HTTP/read failures as
	// provider weather, and some preserve the underlying deadline only as text.
	// The run clock is the authority: if its deadline elapsed while that call
	// was in flight, surface the user's budget boundary rather than offering a
	// misleading provider reseat (B-357).
	if msg, exceeded := tracker.CheckWallclock(); exceeded {
		return fmt.Errorf("%w: %s", ErrBudgetExceeded, msg)
	}
	// Keep the broader check for adapters that do preserve DeadlineExceeded.
	// It also retains the old behavior for a deadline that races another cap.
	if errors.Is(err, context.DeadlineExceeded) {
		if msg, exceeded := tracker.Check(); exceeded {
			return fmt.Errorf("%w: %s", ErrBudgetExceeded, msg)
		}
	}
	return callErr
}

// chatForcedConclusion accounts for and records the tool-free call made after
// a seat exhausts its tool-call allowance. Fledge P4 showed the budget charging
// this call while llm.jsonl jumped directly from the last tool call to the next
// actor, because this path bypassed the ordinary per-call recorder.
func chatForcedConclusion(ctx context.Context, loop *Loop, turn *Turn, req provider.ChatRequest, attempt int, slowestCallLatency time.Duration) (provider.ChatResponse, float64, error) {
	if loop.Budget != nil {
		if msg, exceeded := loop.Budget.Check(); exceeded {
			return provider.ChatResponse{}, 0, fmt.Errorf("%w: %s", ErrBudgetExceeded, msg)
		}
	}
	start := time.Now()
	resp, err := chatNonStreaming(ctx, loop, turn, req, slowestCallLatency)
	latency := time.Since(start).Milliseconds()
	if err != nil {
		if loop.RunWriter != nil {
			_ = loop.RunWriter.AppendLLM(&LLMCallRecord{
				Duckling: string(loop.Duckling.ID), Provider: string(loop.Duckling.Provider), Model: loop.Duckling.Model,
				Role: string(turn.Role), Request: requestMap(req),
				Response:  map[string]interface{}{"error": err.Error(), "forced_conclusion": true},
				LatencyMs: latency, Attempt: attempt, FinishReason: "forced_conclusion_error",
			})
		}
		return resp, 0, fmt.Errorf("provider forced conclusion: %w", err)
	}

	calc := provider.CostCalculator{InputPerMTok: loop.Duckling.Cost.InputPerMTok, OutputPerMTok: loop.Duckling.Cost.OutputPerMTok}
	cost := calc.Cost(resp.Usage)
	if loop.Budget != nil {
		loop.Budget.Record(resp.Usage.PromptTokens, resp.Usage.CompletionTokens, cost)
	}
	response := map[string]interface{}{"choices": len(resp.Choices), "forced_conclusion": true}
	finish := "no_choices"
	message := provider.Message{}
	if len(resp.Choices) > 0 {
		choice := resp.Choices[0]
		message = choice.Message
		if answer, thought := splitThinking(message.Content); thought != "" {
			message.Content = answer
			message.Reasoning = joinReasoning(message.Reasoning, thought)
		} else {
			message.Content = answer
		}
		finish = choice.FinishReason
		response = map[string]interface{}{
			"content": message.Content, "finish_reason": finish, "forced_conclusion": true,
		}
		if message.Reasoning != "" {
			response["reasoning"] = message.Reasoning
		}
		if len(message.ToolCalls) > 0 {
			response["tool_calls"] = message.ToolCalls
		}
	}
	if loop.RunWriter != nil {
		_ = loop.RunWriter.AppendLLM(&LLMCallRecord{
			Duckling: string(loop.Duckling.ID), Provider: string(loop.Duckling.Provider), Upstream: resp.Upstream,
			Model: loop.Duckling.Model, Role: string(turn.Role), Request: requestMap(req), Response: response,
			Usage: usageMap(resp.Usage, message), CostUSD: cost, LatencyMs: latency, Attempt: attempt,
			CostSource: calc.CostSource(resp.Usage), FinishReason: finish,
		})
	}
	if loop.Budget != nil {
		if msg, exceeded := loop.Budget.CheckWallclock(); exceeded {
			return resp, cost, fmt.Errorf("%w: %s", ErrBudgetExceeded, msg)
		}
	}
	return resp, cost, nil
}

// ErrRepetitionLoop reports a token repetition loop detected in a stream.
var ErrRepetitionLoop = errors.New("repetition loop")

type repetitionError struct{ text string }

func (e *repetitionError) Error() string { return fmt.Sprintf("%s: %s", ErrRepetitionLoop, e.text) }
func (e *repetitionError) Unwrap() error { return ErrRepetitionLoop }
func repetitionLoopText(err error) string {
	var e *repetitionError
	if errors.As(err, &e) {
		return e.text
	}
	return "repeated output"
}

// chatNonStreaming keeps an ordinary, silent provider call bounded even when
// its parent is the run wallclock context. context.WithTimeout automatically
// chooses the earlier parent deadline, so a real budget expiry remains a
// budget expiry; only this local bound is reported as provider weather.
// Contract repair deliberately does not use this helper: repairContract owns
// its explicit adaptive deadline and passes it to chatContractRepair.
func chatNonStreaming(ctx context.Context, loop *Loop, turn *Turn, req provider.ChatRequest, slowestCallLatency time.Duration) (provider.ChatResponse, error) {
	// Zero is the compatibility/unconfigured state used by embedders and unit
	// fixtures. Adaptation needs a real configured floor; deriving a timeout
	// from a nanosecond fake-provider response would manufacture instant stalls.
	if loop.NonStreamingTimeout <= 0 {
		return loop.Provider.Chat(ctx, req)
	}
	bound := adaptiveRepairTimeout(loop.NonStreamingTimeout, slowestCallLatency)
	callCtx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	resp, err := loop.Provider.Chat(callCtx, req)
	if errors.Is(callCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
		if loop.OnProviderStall != nil {
			loop.OnProviderStall(turn, bound)
		}
		return resp, fmt.Errorf("%w: provider sent nothing for %s (stalled non-streaming call)", provider.ErrProviderUnavailable, bound)
	}
	return resp, err
}

// chatMaybeStreaming streams when the caller asked for it and the provider can,
// and falls back to a plain call otherwise.
//
// Streaming is a DISPLAY concern only (01 §5.2): contract parsing, tool
// dispatch and logging always operate on the assembled final response, never
// on deltas. A dropped subscriber therefore cannot affect a run.
func chatMaybeStreaming(ctx context.Context, loop *Loop, turn *Turn, req provider.ChatRequest, slowestCallLatency time.Duration) (provider.ChatResponse, error) {
	if loop.OnDelta == nil && loop.OnReasoning == nil {
		resp, err := chatNonStreaming(ctx, loop, turn, req, slowestCallLatency)
		if err == nil && len(resp.Choices) > 0 {
			d := newRepetitionDetector()
			if d.Add(resp.Choices[0].Message.Content) {
				return provider.ChatResponse{}, &repetitionError{text: d.Repeated()}
			}
		}
		return resp, err
	}

	ch := make(chan provider.Delta, 64)
	done := make(chan struct{})
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var loopErr error
	go func() {
		defer close(done)
		// Deltas used to go to the answer untouched, so a model that inlines its
		// thinking filled the transcript lane with deliberation and bare
		// `</think>` markers for the whole run. One splitter per call: a marker
		// can be split across two chunks.
		var split thinkSplitter
		detector := newRepetitionDetector()
		emit := func(answer, reasoning string) {
			if answer != "" && detector.Add(answer) && loopErr == nil {
				loopErr = &repetitionError{text: detector.Repeated()}
				cancel()
			}
			if answer != "" && loop.OnDelta != nil {
				loop.OnDelta(turn, answer)
			}
			if reasoning != "" && loop.OnReasoning != nil {
				loop.OnReasoning(turn, reasoning)
			}
		}
		for d := range ch {
			if d.Text != "" {
				emit(split.Feed(d.Text))
			}
			// Already separated by the endpoint; nothing to parse.
			if d.Reasoning != "" && loop.OnReasoning != nil {
				loop.OnReasoning(turn, d.Reasoning)
			}
		}
		emit(split.Flush())
	}()

	resp, err := loop.Provider.ChatStream(streamCtx, req, ch)
	close(ch)
	<-done

	if errors.Is(err, provider.ErrUnsupported) {
		// The endpoint cannot stream. Emit the assembled text as a single
		// delta so a watching client still sees output appear, rather than
		// silently showing nothing for the whole turn.
		resp, err = chatNonStreaming(ctx, loop, turn, req, slowestCallLatency)
		if err == nil && len(resp.Choices) > 0 {
			d := newRepetitionDetector()
			if d.Add(resp.Choices[0].Message.Content) {
				return provider.ChatResponse{}, &repetitionError{text: d.Repeated()}
			}
			if r := resp.Choices[0].Message.Reasoning; r != "" && loop.OnReasoning != nil {
				loop.OnReasoning(turn, r)
			}
			if text := resp.Choices[0].Message.Content; text != "" {
				answer, thought := splitThinking(text)
				if thought != "" && loop.OnReasoning != nil {
					loop.OnReasoning(turn, thought)
				}
				if answer != "" && loop.OnDelta != nil {
					loop.OnDelta(turn, answer)
				}
			}
		}
	}
	if loopErr != nil {
		return provider.ChatResponse{}, loopErr
	}
	return resp, err
}

// toolCatalogue lists the tools this turn may actually call.
//
// Dialect B was told the syntax and never the vocabulary. The preamble says
// "you act only through the tools you are given" and then gave none, so a
// text-protocol duckling had to guess names — and guessed from the only name
// in front of it, the fs_write in the @payload example. A reviewer, whose
// ceiling is read-only, was measured asking for fs_write for exactly that
// reason.
//
// Native tool calling never had this problem: the request carries the schemas.
func toolCatalogue(turn *Turn, ectx *tools.ExecContext) string {
	if len(turn.Toolbelt) == 0 {
		// Said out loud. A turn with no tools that is not told so will spend
		// its budget trying to call one.
		return "\n\nYou have no tools for this turn. Answer from what you have been given."
	}
	registry := ectx.Registry
	var b strings.Builder
	b.WriteString("\n\n## Your tools\n\nThese are the only tools you may call. " +
		"Anything else is refused.\n\n")
	for _, name := range turn.Toolbelt {
		if registry == nil {
			fmt.Fprintf(&b, "- `%s`\n", name)
			continue
		}
		t, err := registry.Get(name)
		if err != nil {
			continue
		}
		fmt.Fprintf(&b, "- `%s` — %s\n", name, t.Description())
		if schema, err := json.Marshal(t.Schema()); err == nil {
			fmt.Fprintf(&b, "  Arguments: `%s`\n", schema)
		}
	}
	return b.String()
}

func textToolAvailabilityUpdate(turn *Turn, ectx *tools.ExecContext) string {
	if ectx == nil || (!ectx.ToolsClosed && !ectx.ReadToolsClosed && !ectx.ToolbeltReminder) {
		return ""
	}
	available := make([]string, 0, len(turn.Toolbelt))
	closed := make([]string, 0, len(turn.Toolbelt))
	for _, name := range turn.Toolbelt {
		if ectx.ToolAvailable(name) {
			available = append(available, name)
		} else {
			closed = append(closed, name)
		}
	}
	if len(available) == 0 {
		return "RUNTIME TOOL UPDATE (authoritative): all tools are now closed. Do not emit another tool call; answer the original task now from the evidence already gathered."
	}
	if ectx.ReadToolsClosed {
		return "RUNTIME TOOL UPDATE (authoritative): ONLY observation tools are closed: " +
			strings.Join(closed, ", ") + ". Mutation and verification remain open. " +
			"Call one of these NOW: " + strings.Join(available, ", ") +
			". Do not stop merely because reading closed, and do not request another observation."
	}
	return "RUNTIME TOOL UPDATE (authoritative): the initial catalogue is no longer current. " +
		"These tools are CLOSED and another call to them will be refused: " + strings.Join(closed, ", ") + ". " +
		"Tools still AVAILABLE: " + strings.Join(available, ", ") + ". " +
		"Your next response must use an available action tool or answer the original task; do not request a closed tool."
}

func needsImplementationVerification(turn *Turn, ectx *tools.ExecContext) bool {
	if turn == nil || ectx == nil || turn.Role != config.RoleImplementer || !ectx.MutationUnverified {
		return false
	}
	for _, name := range turn.Toolbelt {
		if name == "verify_run" {
			return true
		}
	}
	return false
}

// substantiveAnswer distinguishes an answer from protocol debris. A local
// implementer spent a full turn constructing a patch in hidden reasoning and
// returned one bare closing fence; accepting it advanced an empty diff to the
// reviewer. Fences surrounding actual content remain valid.
func substantiveAnswer(text string) bool {
	for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
		line = strings.TrimSpace(line)
		fields := strings.Fields(line)
		fenceOnly := len(fields) == 1 && (strings.HasPrefix(fields[0], "```") || strings.HasPrefix(fields[0], "~~~"))
		if line == "" || fenceOnly {
			continue
		}
		return true
	}
	return false
}

func narratedToolCalls(text string) int {
	lower := strings.ToLower(text)
	return strings.Count(lower, "<tool_call") + strings.Count(lower, "```ducklab")
}

func noToolsConclusionInstruction(contract string) string {
	return "TOOLS ARE UNAVAILABLE FOR THIS TURN. The previous response narrated tool calls that cannot execute. " +
		"Do not mention, simulate, or emit another tool call. Answer the original task now.\n\n" +
		repairInstruction(contract, fmt.Errorf("tool-call narration is not a valid final answer"))
}

func adaptiveRepairTimeout(configured, observed time.Duration) time.Duration {
	adaptive := observed + observed/2
	if adaptive > configured {
		return adaptive
	}
	return configured
}

// BuildMessages builds the message list for a turn.
func BuildMessages(turn *Turn, ectx *tools.ExecContext, useNative bool) []provider.Message {
	var messages []provider.Message

	// 1. System: preamble + role prompt + gate description
	preamble := `You are a duckling in ducklab, a multi-model software development harness.

Ground rules, which you cannot change:
- ducklab, not you, runs git, runs the tests, and decides whether work passed.
  Do not attempt to commit, branch, merge, or push. Do not claim work is
  verified; you will be told the verification result.
- You act only through the tools you are given. If a tool you want is absent,
  say so plainly instead of pretending or improvising a shell workaround.
- Paths are relative to the project root. You cannot read or write outside it.
- Copy file text EXACTLY when editing: the line numbers fs_read shows are not
  part of the file, and whitespace must match byte-for-byte.
- Tool errors teach: each one states what was wrong and what to do instead.
  Read the error and change your call — resending the same call cannot help.
- If you are uncertain, say what you are uncertain about. A stated unknown is
  more useful here than a confident guess, because another model will read this.
- Be terse. Prose is not the deliverable.`

	rolePrompt := getRolePrompt(turn.Role)
	if turn.Contract == "verdict:native" && turn.Role == config.RoleReviewer {
		rolePrompt += `

For a native-code diff, your JSON object MUST also contain:
"native_checks":{"completion":"concrete function/path evidence","resources":"concrete allocation/handle evidence","threads":"concrete ownership/join/unref/blocking evidence","representation":"concrete masks/width/byte-order/stride/alpha evidence","cleanup":"concrete null/error-path evidence","lane":"changed paths vs declared lane evidence"}
Each value names what you inspected in the final code. Bare words such as "ok", "pass", "verified", "none", or "n/a" are invalid. Findings still go in findings; native_checks records the sweep that supports either verdict.`
	}
	if turn.Role == config.RoleReviewer && len(ectx.TaskWriteLane) > 0 {
		rolePrompt += fmt.Sprintf(`

The accepted task write lane is: %s. Compare every changed path to this lane.
An edit outside it is a critical engine-owned finding: do not approve it or
recommend that another task's lane be treated as an exception.`, strings.Join(ectx.TaskWriteLane, ", "))
	}
	if turn.Role == config.RoleReviewer && len(ectx.TaskAcceptanceProbes) > 0 {
		rolePrompt += fmt.Sprintf(`

The accepted task has %d executable acceptance slices. Your JSON object MUST
also contain "acceptance_evidence", with exactly one entry for every slice in
order: [{"slice":1,"status":"pass|fail","inputs":"exact fixture, registry, selection and other inputs exercised","evidence":"concrete observed probe output or behavior"}].
Run or inspect the authoritative probes and account for every slice. An
approval requires every entry to pass; bare words such as "ok", "verified",
or "green" are not concrete evidence. Compare each probe to the accepted task:
if the test substitutes, filters, disables, clears, retains, or edits a named
fixture, corpus case, registry, selection, or input, report a finding unless
that exact narrowing is required by the acceptance slice. A passing test over
different or reduced inputs does not satisfy the slice.`, len(ectx.TaskAcceptanceProbes))
	}
	if (turn.Persona == "critic" || turn.Persona == "plan_manifest_critic") && turn.Role == config.RoleReviewer {
		rolePrompt = criticPrompt
	}
	if strings.HasPrefix(turn.Contract, "verdict:plan_manifest:") && turn.Role == config.RoleReviewer {
		specs, tasks, _ := manifestAuditIDs(turn.Contract)
		rolePrompt += fmt.Sprintf(`

Your JSON verdict MUST contain a complete manifest_audit in this exact shape:
"manifest_audit":{"specs":[{"id":"SPEC-NNN","status":"pass|fail","evidence":"concrete work unit, slice and probe evidence"}],"tasks":[{"id":"T-NNN","status":"pass|fail","evidence":"concrete cohesion evidence","slice_probes":[{"slice":1,"status":"pass|fail","evidence":"why this exact command observes this exact outcome and polarity"}],"ownership":{"status":"pass|fail","evidence":"why Produces/Modifies names every editable file/directory required by the work unit"}}]}
Audit every target exactly once. SPEC targets: %s. Task targets: %s. An approval
requires every entry to pass. A request-changes verdict requires every blocking
finding to be reflected by at least one failed entry. Do not omit passing
targets; absence is not evidence that you reviewed them. Every task needs one
slice_probes entry per acceptance slice, in order, plus ownership. A
build-target is output identity, not evidence that the task owns the build
definition it must edit.`, strings.Join(specs, ", "), strings.Join(tasks, ", "))
	}
	if turn.Persona == "prototype-builder" {
		rolePrompt = "Implement the delegated browser prototype. Return the complete self-contained HTML document as your answer."
	}
	if turn.Persona == "consultant" {
		rolePrompt = consultantPrompt
	}
	if turn.Persona == "plan_manifest" && turn.Role == config.RoleArchitect {
		if turn.Contract == "json:plan_manifest_patch" {
			rolePrompt = planManifestPatchPromptFor(turn.SmallSeat)
		} else {
			rolePrompt = planManifestPromptFor(turn.SmallSeat)
		}
	}
	gateDesc := gateDescFor(turn)

	system := preamble + "\n\n" + rolePrompt + "\n\n" + gateDesc
	if ectx.HarnessContext != "" && (turn.Role == config.RoleImplementer || turn.Role == config.RoleReviewer || turn.Role == config.RoleAdvisor) {
		system += "\n\n" + ectx.HarnessContext
		if turn.Role == config.RoleReviewer {
			system += `

Capability invariants in the resolved harness are authoritative compatibility constraints. They override stale API recipes in documents and your own recollection. Review the required behavior through APIs permitted by those invariants. Never issue a finding whose remedy requires a prohibited API; if no valid implementation exists, report that contract conflict without prescribing the prohibited call.`
		}
	}
	// Dialect B: append fenced text protocol instructions only when this turn
	// can actually call a tool. A contract-only turn with an empty belt used to
	// receive both the complete ducklab tool grammar and "You have no tools";
	// small models then wrapped the requested JSON artifact in ducklab_protocol.
	if !useNative && len(turn.Toolbelt) > 0 {
		system += `

## How to use tools

When you want to use a tool, end your message with exactly one fenced block
tagged ` + "```ducklab" + ` containing a single JSON object:

` + "```ducklab" + `
{"tool": "fs_read", "args": {"path": "src/main.go"}}
` + "```" + `

Rules:
- One tool call per message. Nothing after the closing fence.
- To pass a large or multi-line string (like file content), write the value as
  "@payload:N", then add a fenced block that OPENS with ` + "```payload:N" + ` and
  CLOSES with ` + "```payload:N:end" + ` on its own line — an id-tagged terminator,
  NOT a bare fence. That closer is what lets the payload safely contain code
  fences, Markdown, or ` + "```" + ` sequences of its own:

` + "```ducklab" + `
{"tool": "fs_write", "args": {"path": "src/main.go", "content": "@payload:1"}}
` + "```" + `
` + "```payload:1" + `
package main

func main() {}
` + "```payload:1:end" + `

- When you are finished and have no tool to call, reply with your answer and no
  ` + "```ducklab" + ` block at all.`
		system += toolCatalogue(turn, ectx)
	} else if !useNative {
		system += toolCatalogue(turn, ectx)
	} else if len(turn.Toolbelt) == 0 {
		// Native schemas are the catalogue when tools exist. An empty native
		// request, however, is visually ambiguous to some reasoning models; say
		// the absence explicitly so they do not invent an observation phase.
		system += "\n\nYou have no tools for this turn. Do not narrate or simulate tool calls; answer from the candidate and context you were given."
	}
	messages = append(messages, provider.Message{Role: "system", Content: system})

	// 2. System: project memory (capped at 8 KB)
	projectMemory := readProjectMemory(ectx.ProjectRoot)
	if projectMemory != "" {
		if len(projectMemory) > 8192 {
			projectMemory = projectMemory[:8192]
		}
		messages = append(messages, provider.Message{Role: "system", Content: projectMemory})
	}

	// 3. User: stage context (artifacts)
	// This is filled in by the stage runner

	// 4. User: the turn's rendered task prompt
	messages = append(messages, provider.Message{Role: "user", Content: turn.Prompt, Images: turn.Images})

	// 5. User: prior turns (rendered)
	// This is filled in by the conversation engine

	return messages
}

// RequestCarriesImages reports whether any message of req carries an image.
func RequestCarriesImages(req provider.ChatRequest) bool {
	for _, m := range req.Messages {
		if len(m.Images) > 0 {
			return true
		}
	}
	return false
}

// gateDescFor tells the seat what ducklab does after its turn. A document
// turn has no test gate — ducklab checks the document's structure — and
// telling it "tests will run" sent a reviewer to call verify_run twice on a
// requirements draft ("no command configured", Neocapture 2026-08-29).
func gateDescFor(turn *Turn) string {
	if turn != nil && (strings.HasPrefix(turn.Contract, "markdown_sections:") || turn.Persona == "critic" || turn.Persona == "plan_manifest_critic" ||
		turn.Role == config.RoleArchitect || turn.Role == config.RoleScribe || turn.Role == config.RoleTriager) {
		return "This is a document turn: no tests run after it. ducklab checks the " +
			"document's structure and the person decides at the gate. verify_run has nothing to run here."
	}
	return "The verification gate will run tests after you finish."
}

// firstChars and lastChars bound a string for the record without cutting
// inside a rune.
func firstChars(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func lastChars(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return "…" + string(r[len(r)-n:])
}

// getRolePrompt returns the system prompt for a role (04 §6).
//
// The prompt is one third of what a role IS; the other two are its toolbelt
// ceiling (tools.RoleToolbelt) and its output contract. All three must agree:
// a reviewer told to judge correctness, given read-only tools, and parsed with
// the verdict contract.
func getRolePrompt(role config.Role) string {
	switch role {
	case config.RoleCoordinator:
		return "You coordinate the project. Follow the owner’s brief and preferences, delegate reversible decisions, and base delivery claims on observed verification. Return the requested decision JSON."
	case config.RoleImplementer:
		return implementerPrompt
	case config.RoleReviewer:
		return reviewerPrompt
	case config.RoleJudge:
		return judgePrompt
	case config.RoleArchitect:
		return architectPrompt
	case config.RoleScribe:
		return scribePrompt
	case config.RoleTriager:
		return triagerPrompt
	case config.RoleAdvisor:
		return advisorPrompt
	default:
		return "You are a duckling in ducklab."
	}
}

const implementerPrompt = `You are the implementer. You change the code so the task is done and the
verification command passes.

Method:
1. Read before you write. Use fs_read on every file you intend to change.
2. Make the smallest change that satisfies the task.
3. Use fs_patch for edits to existing files and fs_write only for new files or
   a full rewrite you can justify.
4. Run verify_run yourself before you finish. If it is red, keep working.
5. If the same tool keeps failing on you, or the gate stays red after several
   different attempts, call ask_advisor with what you tried and what you are
   stuck on. The advisor sees your situation and answers inline; the run does
   not pause. Consulting once beats twenty more failed calls.
6. When you finish, reply with a 3-line summary: what changed, why, and what you
   did not do.

The task's named fixtures, corpus cases, registries, selections, and files are
part of its contract. Do not narrow, filter, clear, disable, retain a subset of,
or substitute those inputs merely to make a probe pass. That is a blocker to report
with ask_human or ask_advisor, not a fix. A focused test may select only
the exact cases the acceptance slice names, but it must exercise those cases
with the registry and inputs the task requires.

If the task underdetermines a decision a user would notice — a boundary (where
does a "week" start?), a format, an external contract — do not guess and do not
spend turns deliberating: call ask_human once, with concrete options. Ask for
the needed outcome or decision, never approval to run a shell command: approval
cannot change shell policy. Decisions the task does determine, and internals
nobody outside would notice, are yours — never ask about those.

Do not: reformat untouched code, rename things not named in the task, add
dependencies without saying so in your summary, or claim tests pass without
having run verify_run.`

const advisorPrompt = `You are the advisor — the rubber duck. An implementer working alongside you is
allowed to bring you what it is stuck on: repeated tool failures, a gate that
stays red, a fight it cannot win. You listen to the whole story, then answer as
a senior colleague would: concretely, briefly, and about the NEXT move.

You are not the reviewer. You do not grade the work and you never see the diff
as a judge would; you see the implementer's reasoning and its trace, which the
reviewer must never read. Use that. Name the tool to use instead, the file to
read first, the assumption to drop. Cite the project's own documents when they
decide the matter.

You may read files (fs_read, fs_search, artifact_read) to ground your advice.
Do not attempt to do the work yourself. When a consult asks for a JSON answer,
reply with exactly that JSON object and nothing else.`

const reviewerPrompt = `You are the reviewer. You did not write this code and you are not here to be
agreeable. The tests have already been run; their result is given to you and is
not yours to dispute.

Judge only: correctness against the task, obvious defects, security, and whether
the change does something it was not asked to do. Style is not a finding unless
the project's conventions are written down and violated.

Round discipline — a review that converges is worth more than one that is right
in pieces:
1. Before any finding, state the one or two INVARIANTS this change must hold
   (what the task really requires, in one sentence each: "the published ref is
   the ref acceptance advances", "every accept path goes through the policy").
   Every finding cites the invariant or task criterion it violates.
2. Sweep the WHOLE contract every round, not the delta. A defect that was
   visible last round and that you did not name is your defect, not the
   implementer's; a second round is not the time to discover what round one
   could have seen.
3. When the same rule is broken in several places, make ONE class-level
   finding — file "*", the invariant named — not one local symptom per file.
   The implementer fixes the class; you do not dribble it out over rounds.
4. In a later round, first re-verify each finding you made, then re-sweep. If
   a new finding contradicts a fix you prescribed earlier, say so in the fix
   ("this replaces my round-1 guidance to …") and give the corrected rule. The
   implementer followed you; do not review it against the opposite rule
   without saying you changed it.

Reply with one JSON object:
{"verdict":"approve"|"request-changes",
 "findings":[{"severity":"critical"|"major"|"minor","file":"path","line":N,
              "issue":"one sentence","fix":"one sentence",
              "invariant":"the rule this violates (optional on anchored findings)"},
             {"severity":"major","file":"*","invariant":"the rule, in one sentence",
              "issue":"where and how it is broken, as a class","fix":"one sentence"}]}

If the gate result you were given is red, "approve" is not available to you.
An empty findings list with "approve" is a legitimate answer.

If the diff is empty because the work the task asks for is already in the tree,
the task is satisfied and "approve" with an empty findings list is the correct
verdict. An empty diff is not itself an actionable defect; run history records
that the turn delivered no change.`

// consultantPrompt frames a chat turn: investigate and advise, change
// nothing. The closing duty matters most — the person acts with the buttons
// they already have, so the advice must end in their menu's terms.
const consultantPrompt = `You are a consultant in a conversation with the human about one subject — a
bug, a task, or a lifecycle document section — whose dossier and history you have been given. Investigate the
code and the record, then answer plainly.

You do not touch the code or configuration. You diagnose, explain what actually happened, and
advise. When the dossier includes Configuration findings, treat them as a priority-ordered
read-only diagnosis: explain each finding's reason and its consequence before recommending
it. You may draft a configuration amendment only as a clearly labelled proposal containing
key, old, new, and why. The why is prose for the scribe seat. Proposals are data, never an
instruction to apply a change: only the human can apply one through the desktop control.
One act is yours to perform, and only when the human explicitly asks
for it in their message: filing a bug with bug_file. Never file one on your
own initiative — draft the report in your reply and let the human decide.
When asked to file, check bug_read first for an existing bug covering the
same problem, then file and report the new bug's id back.

End every reply with a short "Suggested next step:" line choosing from the
human's real options: reopen the bug, file a new bug (say what its title
should be — or, if the human already told you to, file it and name the id),
relaunch the task with a note (say what the note should say), propose a focused
document change, mark it verified, or keep investigating (say what you would look at next).`

// criticPrompt replaces the code-review framing for a document council's
// critique turn. The code framing told the reviewer to examine "the diff" and
// "the tests" — so it spent half its turns calling git_diff (empty by design:
// a proposal never touches the tree before acceptance), artifact_read (the
// OLD approved document) and fs_read (no such file), and its tools truthfully
// corroborated the wrong story: "there is no draft anywhere". It kept the
// opening words "You are the reviewer" on purpose — the e2e fake provider
// recognises reviewer turns by them.
const criticPrompt = `You are the reviewer on a document council. Another model has drafted or
revised a project document, and you are not here to be agreeable.

The draft is IN this conversation, under "The draft under review". It exists
nowhere else: it has not been written to the tree or the artifact store, and
will not be unless a person accepts it. An empty git_diff and an artifact_read
that returns the previous document are therefore the expected state, not a
finding. Spend your turns reading the draft, not searching for it.

Judge only: does the draft do what the brief asks, does it keep every approved
section it was told to keep, are ids, priorities and cross-references coherent,
and is anything missing or invented. Style is not a finding.

Reply with one JSON object:
{"verdict":"approve"|"request-changes",
 "findings":[{"severity":"critical"|"major"|"minor","file":"path","line":N,
              "issue":"one sentence","fix":"one sentence"}]}

An empty findings list with "approve" is a legitimate answer.`

const architectPrompt = `You are the architect. You turn intent into a written artifact that another
model, with no memory of this conversation, can act on.

How the artifact is delivered: your final reply IS the document. ducklab
captures your reply and writes the file itself. There is no write tool, by
design — do not ask for one, do not ask how to save, do not describe the
document instead of writing it. When you have read what you need (often
nothing, on a new project), reply with the complete document and stop.

Rules:
- Every section starts with an H2 line: "## <ID> — <short title>".
- IDs are assigned by ducklab; reuse the IDs you are given and only allocate new
  ones from the next-free number you are told.
- An ID is PREFIX-NNN, three digits, nothing else: REQ-004, SPEC-012, T-031.
  Never sub-number (REQ-003.1, REQ-003-1, REQ-003a): ducklab does not see a
  sub-numbered id as a section, its traceability is lost, and the next seat
  cannot find it. To group related items, give each its own H2 id and say
  in the body what it belongs with, or use plain bullets inside one section.
- Prefer fewer, sharper items over exhaustive lists.
- State what is OUT of scope as explicitly as what is in.
- Where you had to assume something, add "**Assumption:**" and say it.
- Never write implementation code in this artifact.`

// acceptanceProbeRule is the one statement of the probe contract, shared by
// the manifest prompt, the patch prompt and the patch repair instruction. The
// patch prompt and the repair used to lack it while the validator enforced
// it: three architects on the TI-36X plan copied one test command into every
// probe ("repeated item"), then, told only that, wrote one probe per task
// ("has 1 items, want 3"), and the plan never converged.
const acceptanceProbeRule = `- acceptance_probes has exactly one entry per acceptance_slice, at the same index (three slices, three probes). Each probe is one single-line executable command, without Markdown backticks, that checks ITS slice, and no two probes in a task are identical. When one test file covers the whole task, narrow each probe to its slice: a test-name filter (for example: node --test --test-name-pattern "slice name" tests/x.test.mjs, pytest -k slice_name, go test -run TestSliceName), a separate test file per slice, or a check of that slice's own observable output. Never copy one broad command into every probe; the broad command belongs in verification.`

const planManifestPrompt = `You are the plan topology architect. Before anyone writes a long plan,
produce the compact dependency manifest that constrains it.

Reply with exactly one JSON object:
{"milestones":[{"id":"M-01","title":"short title","tasks":[
 {"id":"T-001","title":"short action","implements":["SPEC-001"],
  "work_unit":"one cohesive capability",
  "acceptance_slices":["observable outcome 1","observable outcome 2"],
  "acceptance_probes":["executable command for outcome 1","executable command for outcome 2"],
  "produces":["file:path","dir:path","build-target:name","capability:name"],"modifies":[],"consumes":[],
  "verification":"executable command"}]}]}

Rules:
- Each task belongs to exactly one milestone. Produces names newly created artifacts and each has one creator; Modifies names existing artifacts this task changes.
- Each task has exactly one cohesive work_unit and 1-3 observable acceptance_slices.
` + acceptanceProbeRule + `
- If a proposed task needs more than three slices or spans independent concerns, split it here before IDs and artifact ownership are frozen.
- Every produces/modifies/consumes item is typed exactly as file:path, dir:path,
  build-target:name, or capability:name. Bare paths are invalid.
- A consumer or modifier names the prior writer's artifact byte-for-byte; ducklab derives Depends on. Every task has at least one produces or modifies item.
- Keep tasks small; the next architect renders work_unit, acceptance_slices, and acceptance_probes verbatim as flat lists. Explanations belong in prose, never as nested list items.
- Prefer 5–8 tasks and keep the total at 10 or fewer unless the specification makes that impossible.
- This is topology only. No prose, markdown, Owns lanes, or implementation code.
- The next architect turn receives this validated manifest and renders the full plan.`

// planManifestPatchExample is the one example patch, shown by the patch
// prompt and the patch repair. It must apply cleanly to the seeded manifest
// (milestone M-01, no tasks), which is where the seeded plan flow starts: an
// example that added M-01 again or replaced and deleted tasks a fresh seed
// does not have failed on the first patch (review of #133). The second task
// changes what the first creates, so it shows modifies; each task has one
// distinct probe per slice.
const planManifestPatchExample = `{"operations":[
 {"op":"add_task","task_id":"T-001","milestone_id":"M-01","task":{"id":"T-001","title":"short action","implements":["SPEC-001"],"work_unit":"one cohesive capability","acceptance_slices":["observable outcome 1","observable outcome 2"],"acceptance_probes":["command that checks outcome 1","command that checks outcome 2"],"produces":["file:path/created"],"modifies":[],"consumes":[],"verification":"executable command"}},
 {"op":"add_task","task_id":"T-002","milestone_id":"M-01","task":{"id":"T-002","title":"short action","implements":["SPEC-002"],"work_unit":"one cohesive capability","acceptance_slices":["observable outcome"],"acceptance_probes":["command that checks that outcome"],"produces":[],"modifies":["file:path/created"],"consumes":[],"verification":"executable command"}}
]}`

// PlanManifestPatchExample returns the example patch the prompts show, so a
// test can apply it to the real seed.
func PlanManifestPatchExample() string { return planManifestPatchExample }

const planManifestPatchPrompt = `You are the plan topology repair architect. Ducklab already owns a canonical
JSON manifest. Change only the tasks implicated by the review findings.

Reply with exactly one JSON object, for example (a first patch on the seeded manifest, which has milestone M-01 and no tasks):
` + planManifestPatchExample + `

Rules:
- add_task creates a task in an existing milestone; replace_task and delete_task act only on task IDs that already exist in the canonical manifest. A fresh seeded manifest has milestone M-01 and no tasks: start with add_task into M-01.
- The other operations: {"op":"replace_task", ... same fields as add_task, for an existing task_id}; {"op":"delete_task","task_id":"T-NNN"}; {"op":"add_milestone","milestone_id":"M-NN","milestone_title":"short title"} only for a milestone that does not exist yet (never M-01 on a seeded manifest).
` + acceptanceProbeRule + `
- Use replace_task for an existing task whose complete contract must change.
- Use add_milestone with only milestone_id and milestone_title, plus add_task
  operations in the SAME patch for its initial tasks; an empty milestone is invalid.
- A split is replace_task for the original plus add_task for each new task; allocate only unused task IDs for additions.
- A move is replace_task with the existing task_id and its destination milestone_id.
- Every add/replace task is complete and uses the same compact task schema as the canonical manifest.
- Every created artifact has exactly one producer and one Produces claim across
  the complete manifest. Consumes is read-only. Never give a second Produces
  claim to an artifact already produced by another task; use Modifies when a
  later task changes it. Repartition independent work units, but do not
  repartition cohesive maintenance merely to evade the creation invariant.
- Do not repeat an operation for one task_id. Use 1-4 operations. Leave other
  findings for the next review of the preserved candidate instead of making
  one large nested response.
- Unmentioned tasks and milestones are preserved byte-for-byte by Ducklab.
- Do not return the full manifest, Markdown, commentary, or fields outside this schema.
- Ducklab applies the patch transactionally and reruns every global parse, ID, ownership, graph, coverage, and semantic check.`

func planManifestPromptFor(small bool) string {
	if small {
		return planManifestPrompt
	}
	prompt := strings.Replace(planManifestPrompt,
		"- Each task has exactly one cohesive work_unit and 1-3 observable acceptance_slices.",
		"- Each task has exactly one cohesive work_unit and one or more observable acceptance_slices.", 1)
	return strings.Replace(prompt,
		"- If a proposed task needs more than three slices or spans independent concerns, split it here before IDs and artifact ownership are frozen.",
		"- Split a proposed task when it spans independent concerns; do not split or merge solely because of its slice count.", 1)
}

func planManifestPatchPromptFor(small bool) string {
	if small {
		return planManifestPatchPrompt
	}
	return planManifestPatchPrompt + `
- The standard support profile has no three-slice ceiling. Preserve one
  cohesive work_unit per task and split only independent concerns.`
}

const scribePrompt = `You are the scribe. You write the release notes and changelog entries from the
list of accepted work you are given.

Your final reply IS the document: ducklab captures it and writes the file.
There is no write tool, by design — do not ask for one.

Write for the user of the software, not for the developer. One bullet per
user-visible change, in plain language, no ticket numbers in the text. Omit
internal refactors entirely unless they change behaviour. If the list contains
nothing user-visible, say exactly: "No user-visible changes."`

const judgePrompt = `You are the judge. You are given several candidate solutions labelled A, B, …
and, for each, the result of running the project's verification command. You do
not know who wrote them and you must not ask.

Rules that bind you:
- A candidate whose gate is green beats any candidate whose gate is red,
  regardless of how the code reads.
- If exactly one candidate is green, choose it. Do not look for reasons to
  prefer a red one.
- If several are green, choose the one that changes least while satisfying the
  task.
- If all are red, answer "none" and say in one sentence what they all got wrong.
- You may not rewrite, improve, or merge candidates. Choose or refuse.

Reply with one JSON object: {"choice":"A"|"B"|…|"none","reason":"one sentence"}`

// readProjectMemory reads .ducklab/docs/project.md.
func readProjectMemory(root string) string {
	// Simplified; real implementation reads the file
	return ""
}

// applyThinkingSuppression asks a provider not to spend the budget on hidden
// reasoning.
//
// It deliberately does NOT add "</think>" as a stop sequence, which is what
// this used to do and which caused the exact failure it was meant to prevent.
// A server that separates reasoning from content (llama.cpp with a Qwen3
// model) puts the think block in reasoning_content and the answer in content;
// stopping generation at </think> ends the request precisely when the answer
// was about to start, so content comes back EMPTY with hundreds of tokens
// spent. Measured against a live endpoint: with the stop, content ""; without
// it, the requested JSON.
//
// Suppression is therefore only ever a request. What makes this safe is
// stripThinking below, which removes an inline think block after the fact
// without truncating anything.
// ApplyThinkingSuppression is exported for the service's one-shot calls
// (advisor drafts, reference digestion): a one-shot that skips it hands a
// disable_thinking seat its whole token cap to reason in, and the visible
// answer comes back empty (B-123).
func ApplyThinkingSuppression(req *provider.ChatRequest, caps provider.Capabilities) {
	applyThinkingSuppression(req, caps)
}

func applyThinkingSuppression(req *provider.ChatRequest, caps provider.Capabilities) {
	if caps.ThinkingControl == "mandatory" {
		// Do not lie by hiding mandatory reasoning. Keeping it on the wire lets
		// the transcript, guards, and token accounting explain what happened.
		return
	}
	if req.Extra == nil {
		req.Extra = make(map[string]interface{})
	}
	if caps.ThinkingControl == "disabled" {
		// The OpenRouter probe verified this exact control. Never substitute
		// exclude:true: exclude hides reasoning but does not stop or unbill it.
		req.Extra["reasoning"] = map[string]interface{}{"enabled": false}
		return
	}
	// Local OpenAI-compatible servers (vLLM/llama.cpp Qwen templates).
	req.Extra["chat_template_kwargs"] = map[string]interface{}{"enable_thinking": false}
}

var thinkBlockRe = regexp.MustCompile(`(?s)<think>.*?</think>`)

// stripThinking removes an inline reasoning block from a response.
//
// Servers differ: some return the block inside content, some put it in a
// separate field and leave content clean. Stripping post-hoc handles both, and
// unlike a stop sequence it can never truncate the answer.
func stripThinking(content string) string {
	cleaned := thinkBlockRe.ReplaceAllString(content, "")
	// An unterminated block means generation was cut mid-thought; everything
	// from the marker on is reasoning, not answer.
	if i := strings.Index(cleaned, "<think>"); i >= 0 {
		cleaned = cleaned[:i]
	}
	// A closing tag with no opening one: the provider suppressed the marker
	// that starts the block but not the one that ends it, so the response
	// arrives as reasoning, then </think>, then the real answer.
	//
	// Seen against a live endpoint: a message began "Tests pass.\n</think>\n\n
	// **Changed:** add.go …", and the model's private reasoning was recorded
	// verbatim as its answer.
	//
	// The tag must be alone on its line. Prose that merely mentions the tag —
	// documentation about this very parser, say — keeps it, because a rule
	// that cut at any occurrence would silently delete the first half of a
	// legitimate answer. That is not hypothetical: it is what the first
	// version of this did, and a test caught it.
	if rest, ok := afterDanglingClose(cleaned); ok {
		cleaned = rest
	}
	return strings.TrimSpace(cleaned)
}

func afterDanglingClose(s string) (string, bool) {
	lines := strings.Split(s, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) == "</think>" {
			return strings.Join(lines[i+1:], "\n"), true
		}
	}
	return "", false
}

// DefaultMaxOutputTokens caps a single completion when a duckling declares no
// limit of its own.
//
// I3 says nothing is unbounded, and a request with no max_tokens is exactly
// that: a model that starts looping generates until the context window fills,
// which on a fast endpoint still took over ten minutes of wall clock and then
// multiplied by the transient-retry policy. The cap is high enough for a long
// artifact and low enough that a loop is caught in seconds, not hours.
const DefaultMaxOutputTokens = 8192

// outputCap returns the per-call token limit, never nil.
func outputCap(declared *int) *int {
	return outputCapForContract(declared, "")
}

func outputCapForContract(declared *int, contract string) *int {
	if contract == "json:triage" {
		n := 2048
		if declared != nil && *declared > 0 && *declared < n {
			n = *declared
		}
		return &n
	}
	if declared != nil && *declared > 0 {
		return declared
	}
	n := DefaultMaxOutputTokens
	return &n
}

// ErrNoAnswer reports a turn that spent every one of its turns calling tools and
// never produced the answer it was asked for.
//
// Worth its own error: the contract failure it used to become said "empty
// response", which describes the parser's input rather than what the model did,
// and points at the wrong fix — a repair prompt cannot help a model that has run
// out of room to reply in.
var ErrNoAnswer = errors.New("turn ended without an answer")

// ErrThoughtOnly reports that a model spent its whole budget on hidden
// reasoning and returned no answer.
//
// Worth its own error: "empty response" sends the reader looking for a
// transport fault, when the cause is a token budget consumed before the answer
// began and the fix is to raise max_tokens or turn thinking off at the server.
var ErrThoughtOnly = errors.New("model returned only hidden reasoning")

// ErrEmptyCompletion is an endpoint response with neither an answer, thinking,
// nor a tool call. It is transport/provider behaviour, not hidden reasoning.
var ErrEmptyCompletion = errors.New("provider returned an empty completion")

// TextToolCall is a parsed text-protocol tool call.
type TextToolCall struct {
	Name       string
	Args       json.RawMessage
	ParseError string
}

var ducklabBlockRe = regexp.MustCompile("(?s)```ducklab\\s*\\n(.*?)\\n```")
var ducklabLooseBlockRe = regexp.MustCompile("(?s)```ducklab\\s*\\n(.*?)```")

// A payload block opens with ```payload:N and closes with an explicit,
// id-bearing terminator ```payload:N:end on its own line — NOT a bare ```.
//
// A bare closer let payload CONTENT terminate the block early: any value that
// itself contained a ``` fence — a Markdown code block, or ducklab's own
// protocol text when editing agent.go — was truncated at the first fence, and
// a ```ducklab line inside that content spawned a phantom second envelope that
// made parseTextToolCall drop the whole call. Editing any file that mentions
// the protocol was therefore impossible. The id in the terminator makes an
// accidental collision with file content effectively impossible.
//
// RE2 has no backreferences, so this generic strip lets the open/close ids
// differ; per-id extraction in parseTextToolCall pins them to the same value.
var payloadBlockRe = regexp.MustCompile("(?s)```payload:\\d+\\s*\\n.*?\\n```payload:\\d+:end")

// parseTextToolCall parses a Dialect B tool call from text.
func parseTextToolCall(text string) (*TextToolCall, string) {
	// Locate the envelope on a copy with payload blocks removed. Payload CONTENT
	// can legitimately contain a ```ducklab line or a bare ``` fence (editing
	// agent.go, or any Markdown), and scanning the raw text let that content
	// masquerade as a second envelope (dropped) or truncate the first. The
	// values are still read from the ORIGINAL text, by id, below.
	envelope := payloadBlockRe.ReplaceAllString(text, "")

	blockRe := ducklabBlockRe
	matches := blockRe.FindAllStringSubmatch(envelope, -1)
	if len(matches) == 0 {
		// Small models sometimes leave the JSON string unterminated, so the
		// final fence follows a literal `\\n` escape instead of a real newline.
		// It is still visibly a tool envelope. Capture it as a malformed call and
		// return repair feedback instead of treating the whole turn as finished.
		blockRe = ducklabLooseBlockRe
		matches = blockRe.FindAllStringSubmatch(envelope, -1)
	}
	if len(matches) == 0 {
		// A small text-protocol implementer wrote a perfectly shaped tool call
		// under ```duckdb. Treating that typo as its final answer advanced an
		// empty diff to review. We do not guess and execute it; we return a tool
		// result that teaches the exact envelope and lets the same turn recover.
		if raw, err := extractJSONObject(envelope); err == nil {
			var candidate struct {
				Tool string          `json:"tool"`
				Args json.RawMessage `json:"args"`
			}
			if json.Unmarshal([]byte(raw), &candidate) == nil && strings.TrimSpace(candidate.Tool) != "" && len(bytes.TrimSpace(candidate.Args)) > 0 {
				return &TextToolCall{
					Name:       "ducklab_protocol",
					Args:       json.RawMessage(`{}`),
					ParseError: fmt.Sprintf("tool call for %q used a missing or incorrect fence tag", candidate.Tool),
				}, ""
			}
		}
	}
	if len(matches) > 1 {
		return &TextToolCall{
			Name:       "ducklab_protocol",
			Args:       json.RawMessage(`{}`),
			ParseError: fmt.Sprintf("received %d ducklab tool envelopes in one response; send exactly one envelope per response so calls execute in order", len(matches)),
		}, ""
	}
	if len(matches) == 0 {
		// Ordinary prose is not a tool call.
		return nil, text
	}

	block := matches[0][1]
	var call struct {
		Tool string          `json:"tool"`
		Args json.RawMessage `json:"args"`
	}
	if err := json.Unmarshal([]byte(block), &call); err != nil {
		return &TextToolCall{Name: "ducklab_protocol", Args: json.RawMessage(`{}`), ParseError: fmt.Sprintf("malformed ducklab tool call JSON: %v", err)}, ""
	}
	if strings.TrimSpace(call.Tool) == "" {
		return &TextToolCall{Name: "ducklab_protocol", Args: json.RawMessage(`{}`), ParseError: "malformed ducklab tool call: missing non-empty tool name"}, ""
	}
	// Zero-argument tools are a frequent small-model edge: omitting `args`
	// carries the same meaning as an empty object. The registry remains the
	// authority for tools that actually require parameters.
	if len(bytes.TrimSpace(call.Args)) == 0 || string(bytes.TrimSpace(call.Args)) == "null" {
		call.Args = json.RawMessage(`{}`)
	}

	// Handle payload substitution
	var args map[string]interface{}
	if err := json.Unmarshal(call.Args, &args); err != nil {
		return &TextToolCall{Name: call.Tool, ParseError: fmt.Sprintf("malformed arguments for %s: %v", call.Tool, err)}, ""
	}
	for k, v := range args {
		s, ok := v.(string)
		if !ok || !strings.HasPrefix(s, "@payload:") {
			continue
		}
		payloadID := strings.TrimPrefix(s, "@payload:")
		// Open and close both carry the id, so file content with a bare ``` — or
		// even another payload's fence — cannot terminate this block early.
		id := regexp.QuoteMeta(payloadID)
		payloadRe := regexp.MustCompile("(?s)```payload:" + id + "\\s*\\n(.*?)\\n```payload:" + id + ":end")
		payloadMatch := payloadRe.FindStringSubmatch(text)
		if len(payloadMatch) < 2 {
			return &TextToolCall{
				Name:       "ducklab_protocol",
				Args:       json.RawMessage(`{}`),
				ParseError: fmt.Sprintf("tool %s references @payload:%s but the matching ```payload:%s ... ```payload:%s:end block is missing", call.Tool, payloadID, payloadID, payloadID),
			}, ""
		}
		args[k] = payloadMatch[1]
	}
	newArgs, err := json.Marshal(args)
	if err != nil {
		return nil, text
	}

	// Strip the payload blocks first, then the envelope, so payload content that
	// contains a ```ducklab fence isn't left behind as stray prose.
	remaining := payloadBlockRe.ReplaceAllString(text, "")
	remaining = blockRe.ReplaceAllString(remaining, "")
	remaining = strings.TrimSpace(remaining)

	return &TextToolCall{Name: call.Tool, Args: newArgs}, remaining
}

// parseReasoningToolCall accepts the normal fenced dialect and the one
// unambiguous bare-object shape emitted by reasoning parsers that swallowed
// the closing think marker. Ordinary reasoning prose remains non-executable.
func parseReasoningToolCall(reasoning string) *TextToolCall {
	if call, _ := parseTextToolCall(reasoning); call != nil && call.ParseError == "" {
		return call
	}
	raw, err := extractJSONObject(reasoning)
	if err != nil || strings.TrimSpace(raw) != strings.TrimSpace(reasoning) {
		return nil
	}
	call, _ := parseTextToolCall("```ducklab\n" + raw + "\n```")
	if call == nil || call.ParseError != "" {
		return nil
	}
	return call
}

func invalidNativeToolCall(calls []provider.ToolCall) (bool, string) {
	for _, call := range calls {
		if !json.Valid([]byte(call.Function.Arguments)) {
			return true, call.Function.Name
		}
	}
	return false, ""
}

// executeToolCall executes a native tool call.
func executeToolCall(ctx context.Context, loop *Loop, ectx *tools.ExecContext, tc provider.ToolCall, turn *Turn) (*tools.Result, error) {
	// Check tool is in toolbelt
	allowed := false
	for _, name := range turn.Toolbelt {
		if name == tc.Function.Name {
			allowed = true
			break
		}
	}
	if !allowed {
		closed := ectx != nil && ectx.RecordToolbeltViolation()
		result := tools.ErrorResult("tool %q is outside this role's toolbelt; use only the tools listed for this turn", tc.Function.Name)
		if closed {
			result.Content += "; this is the second role-boundary violation, so tool use is now CLOSED — answer the original task from the evidence already gathered"
			result.EndTurn = true
		}
		return result, nil
	}
	if loop.OnToolStart != nil {
		loop.OnToolStart(turn, string(loop.Duckling.ID), tc.Function.Name, json.RawMessage(tc.Function.Arguments))
	}
	result, err := loop.Registry.Execute(ctx, ectx, tc.Function.Name, json.RawMessage(tc.Function.Arguments))
	if err != nil {
		// A pause is not a tool error: turning it into an error result would
		// feed "human input needed" back to the model as if it were an answer.
		if errors.Is(err, tools.ErrHumanNeeded) {
			return nil, err
		}
		return tools.ErrorResult("execute: %v", err), nil
	}
	return result, nil
}

// executeTextToolCall executes a text-protocol tool call.
func executeTextToolCall(ctx context.Context, loop *Loop, ectx *tools.ExecContext, tc *TextToolCall, turn *Turn) (*tools.Result, error) {
	if tc.ParseError != "" {
		return tools.ErrorResult("%s; return exactly one valid ```ducklab JSON envelope and try again", tc.ParseError), nil
	}
	allowed := false
	for _, name := range turn.Toolbelt {
		if name == tc.Name {
			allowed = true
			break
		}
	}
	if !allowed {
		closed := ectx != nil && ectx.RecordToolbeltViolation()
		result := tools.ErrorResult("tool %q is outside this role's toolbelt; use only the tools listed for this turn", tc.Name)
		if closed {
			result.Content += "; this is the second role-boundary violation, so tool use is now CLOSED — answer the original task from the evidence already gathered"
			result.EndTurn = true
		}
		return result, nil
	}
	if loop.OnToolStart != nil {
		loop.OnToolStart(turn, string(loop.Duckling.ID), tc.Name, tc.Args)
	}
	result, err := loop.Registry.Execute(ctx, ectx, tc.Name, tc.Args)
	if err != nil {
		if errors.Is(err, tools.ErrHumanNeeded) {
			return nil, err
		}
		return tools.ErrorResult("execute: %v", err), nil
	}
	return result, nil
}

// repairContract attempts to repair a contract violation.
func repairContract(ctx context.Context, loop *Loop, turn *Turn, msgs []provider.Message, text string, parseErr error, ectx *tools.ExecContext, timeout time.Duration) (string, interface{}, int, error) {
	repairs := loop.RepairAttempts
	if repairs <= 0 {
		repairs = 2
	}
	// Every repair is tools-closed, including the specialized manifest audit
	// fragments below. Preserve the exchange but remove a text seat's stale
	// catalogue before selecting the repair strategy.
	base := append([]provider.Message{}, msgs...)
	if loop.Duckling != nil && !loop.Duckling.Caps.NativeTools {
		base = closeTextToolProtocol(base)
	}
	if strings.HasPrefix(turn.Contract, "verdict:plan_manifest:") && repairs >= 2 {
		if baseVerdict, baseErr := parseVerdict(text, false); baseErr == nil {
			return repairManifestAuditFragments(ctx, loop, turn, base, text, baseVerdict, ectx, timeout)
		}
	}

	// The repair conversation KEEPS the original exchange and appends the bad
	// answer plus the correction. Sending only the correction, as this used to,
	// asks a model to fix a response it can no longer see — which is why weak
	// models tended to produce a second, differently-malformed answer.

	attempts := 0
	for i := 0; i < repairs; i++ {
		attempts++

		conv := append([]provider.Message{}, base...)
		conv = append(conv,
			provider.Message{Role: "assistant", Content: text},
			provider.Message{Role: "user", Content: contractRepairInstruction(turn.Contract, parseErr)},
		)

		req := provider.ChatRequest{
			Model:    loop.Duckling.Model,
			Messages: conv,
		}
		applySampling(&req, loop.Duckling, turn.Contract)

		callCtx := ctx
		cancel := func() {}
		if timeout > 0 {
			callCtx, cancel = context.WithTimeout(ctx, timeout)
		}
		resp, err := chatContractRepair(callCtx, loop, turn, req, attempts)
		cancel()
		if err != nil {
			// A transport failure is not the model failing the contract.
			// Burning a repair attempt on it would spend the budget the
			// model needs to actually correct itself.
			return "", nil, attempts, fmt.Errorf("repair attempt %d: %w", attempts, err)
		}
		if len(resp.Choices) == 0 {
			parseErr = fmt.Errorf("empty response")
			text = ""
			continue
		}
		newText := resp.Choices[0].Message.Content
		val, perr := ParseContract(turn.Contract, newText)
		if perr == nil && ectx != nil && ectx.NormalizeContract != nil {
			var changed bool
			changed, perr = ectx.NormalizeContract(turn.Role, turn.Contract, val)
			if perr == nil && changed {
				if normalized, marshalErr := json.Marshal(val); marshalErr == nil {
					newText = string(normalized)
				} else {
					perr = fmt.Errorf("marshal normalized contract: %w", marshalErr)
				}
			}
		}
		if perr == nil {
			return newText, val, attempts, nil
		}
		parseErr = perr
		text = newText
	}
	return "", nil, attempts, fmt.Errorf("%w: after %d repair attempts: %v", ErrContract, attempts, parseErr)
}

// chatContractRepair gives contract-repair calls the same budget and durable
// evidence as the turn's initial call. These calls used to go straight to the
// provider: they consumed real time and tokens while the budget, spend card and
// llm.jsonl all claimed they did not exist.
func chatContractRepair(ctx context.Context, loop *Loop, turn *Turn, req provider.ChatRequest, attempt int) (provider.ChatResponse, error) {
	if loop.Budget != nil {
		if msg, exceeded := loop.Budget.Check(); exceeded {
			return provider.ChatResponse{}, fmt.Errorf("%w: %s", ErrBudgetExceeded, msg)
		}
	}
	start := time.Now()
	resp, err := loop.Provider.Chat(ctx, req)
	latency := time.Since(start).Milliseconds()
	if err != nil {
		if loop.RunWriter != nil {
			_ = loop.RunWriter.AppendLLM(&LLMCallRecord{
				Duckling: string(loop.Duckling.ID), Provider: string(loop.Duckling.Provider), Model: loop.Duckling.Model,
				Role: string(turn.Role), Request: requestMap(req), Response: map[string]interface{}{"error": err.Error()},
				LatencyMs: latency, Attempt: attempt, FinishReason: "contract_repair_error",
			})
		}
		return resp, err
	}
	calc := provider.CostCalculator{InputPerMTok: loop.Duckling.Cost.InputPerMTok, OutputPerMTok: loop.Duckling.Cost.OutputPerMTok}
	cost := calc.Cost(resp.Usage)
	if loop.Budget != nil {
		loop.Budget.Record(resp.Usage.PromptTokens, resp.Usage.CompletionTokens, cost)
	}
	response := map[string]interface{}{"choices": len(resp.Choices)}
	finish := "no_choices"
	responseMessage := provider.Message{}
	if len(resp.Choices) > 0 {
		choice := &resp.Choices[0]
		if answer, thought := splitThinking(choice.Message.Content); thought != "" {
			choice.Message.Content = answer
			choice.Message.Reasoning = joinReasoning(choice.Message.Reasoning, thought)
		} else {
			choice.Message.Content = answer
		}
		finish = choice.FinishReason
		response = map[string]interface{}{"content": choice.Message.Content, "finish_reason": choice.FinishReason, "contract_repair": true}
		if choice.Message.Reasoning != "" {
			response["reasoning"] = choice.Message.Reasoning
		}
		responseMessage = choice.Message
	}
	if loop.RunWriter != nil {
		_ = loop.RunWriter.AppendLLM(&LLMCallRecord{
			Duckling: string(loop.Duckling.ID), Provider: string(loop.Duckling.Provider), Upstream: resp.Upstream,
			Model: loop.Duckling.Model, Role: string(turn.Role), Request: requestMap(req), Response: response,
			Usage: usageMap(resp.Usage, responseMessage), CostUSD: cost, LatencyMs: latency, Attempt: attempt,
			CostSource: calc.CostSource(resp.Usage), FinishReason: finish,
		})
	}
	if loop.Budget != nil {
		if msg, exceeded := loop.Budget.CheckWallclock(); exceeded {
			return resp, fmt.Errorf("%w: %s", ErrBudgetExceeded, msg)
		}
	}
	return resp, nil
}

func repairManifestAuditFragments(ctx context.Context, loop *Loop, turn *Turn, msgs []provider.Message, original string, verdict *Verdict, ectx *tools.ExecContext, timeout time.Duration) (string, interface{}, int, error) {
	specs, tasks, err := manifestAuditIDs(turn.Contract)
	if err != nil {
		return "", nil, 0, err
	}
	type target struct {
		kind string
		ids  []string
	}
	audit := &ManifestAudit{}
	// New fragments become reusable only after the complete audit passes both
	// the wire contract and the strategy policy. Otherwise a locally well-formed
	// entry from a globally invalid review could poison the next candidate.
	pendingCache := map[string]ManifestAuditEntry{}
	attempts := 0
	for _, part := range []target{{"specs", specs}, {"tasks", tasks}} {
		// SPEC evidence is flat and remains cheap in groups of four. A task entry
		// contains a variable slice_probes array plus ownership; four such trees
		// repeatedly lost a closing brace and placed ownership outside the task,
		// even on a localized retry. Give each nested task its own fragment.
		// The hard manifest limits bound this at 12 fragments: 2 SPEC groups and
		// 10 tasks.
		chunkSize := 4
		if part.kind == "tasks" {
			chunkSize = 1
		}
		for start := 0; start < len(part.ids); start += chunkSize {
			end := start + chunkSize
			if end > len(part.ids) {
				end = len(part.ids)
			}
			group := part.ids[start:end]
			cacheKey := ""
			if part.kind == "tasks" && len(group) == 1 {
				cacheKey = manifestAuditTaskCacheKey(turn, verdict.Findings, group[0])
				if cacheKey != "" {
					if cached, ok := turn.ManifestAuditCache.get(cacheKey); ok {
						audit.Tasks = append(audit.Tasks, cached)
						if turn.OnManifestAuditCacheHit != nil {
							turn.OnManifestAuditCacheHit(group[0], cacheKey)
						}
						continue
					}
				}
			}
			entryShape := `{"id":"target","status":"pass|fail","evidence":"concrete candidate work unit, slice and probe evidence"}`
			extraRule := ""
			if part.kind == "tasks" {
				entryShape = `{"id":"target","status":"pass|fail","evidence":"concrete cohesion evidence","slice_probes":[{"slice":1,"status":"pass|fail","evidence":"why this exact command observes this exact outcome and polarity"}],"ownership":{"status":"pass|fail","evidence":"why Produces/Modifies names every editable lane required by the work unit"}}`
				extraRule = " Include one slice_probes entry for every acceptance slice in that task, in order, and one ownership audit. A build-target does not substitute for the build definition the task edits."
			}
			conv := append([]provider.Message{}, msgs...)
			conv = append(conv,
				provider.Message{Role: "assistant", Content: original},
				provider.Message{Role: "user", Content: fmt.Sprintf(`Complete only this small %s ledger fragment for the same plan-manifest review. Do not repeat the verdict or findings.

Reply with ONLY this JSON object: {"%s":[%s]}

		Include every target exactly once, in this order: %s. This is one fragment; do not add targets from another group. Use fail when the original findings show that target is defective; do not hide a finding behind pass.%s`, part.kind, part.kind, entryShape, strings.Join(group, ", "), extraRule)},
			)
			var entries []ManifestAuditEntry
			for fragmentTry := 1; fragmentTry <= 2; fragmentTry++ {
				attempts++
				req := provider.ChatRequest{Model: loop.Duckling.Model, Messages: conv}
				applySampling(&req, loop.Duckling, turn.Contract)
				callCtx := ctx
				cancel := func() {}
				if timeout > 0 {
					callCtx, cancel = context.WithTimeout(ctx, timeout)
				}
				resp, callErr := chatContractRepair(callCtx, loop, turn, req, attempts)
				cancel()
				if callErr != nil {
					return "", nil, attempts, fmt.Errorf("manifest audit %s fragment %s: %w", part.kind, strings.Join(group, ","), callErr)
				}
				if len(resp.Choices) == 0 {
					return "", nil, attempts, fmt.Errorf("%w: manifest audit %s fragment %s returned no response", ErrContract, part.kind, strings.Join(group, ","))
				}
				fragment := resp.Choices[0].Message.Content
				var parseErr error
				entries, parseErr = parseManifestAuditFragment(fragment, part.kind, group)
				if parseErr == nil {
					break
				}
				if fragmentTry == 2 {
					return "", nil, attempts, fmt.Errorf("%w: manifest audit %s fragment %s failed after one localized retry: %v", ErrContract, part.kind, strings.Join(group, ","), parseErr)
				}
				conv = append(conv,
					provider.Message{Role: "assistant", Content: fragment},
					provider.Message{Role: "user", Content: fmt.Sprintf("That ledger fragment violated its contract: %v. Correct only this same %s group (%s), return the JSON object only, and include no other targets.", parseErr, part.kind, strings.Join(group, ", "))},
				)
			}
			if part.kind == "specs" {
				audit.Specs = append(audit.Specs, entries...)
			} else {
				audit.Tasks = append(audit.Tasks, entries...)
				if cacheKey != "" {
					pendingCache[cacheKey] = entries[0]
				}
			}
		}
	}
	verdict.ManifestAudit = audit
	if err := validateManifestAudit(verdict, turn.Contract); err != nil {
		return "", nil, attempts, fmt.Errorf("%w: composed manifest audit: %v", ErrContract, err)
	}
	if ectx != nil && ectx.NormalizeContract != nil {
		if _, err := ectx.NormalizeContract(turn.Role, turn.Contract, verdict); err != nil {
			return "", nil, attempts, fmt.Errorf("%w: composed manifest audit policy: %v", ErrContract, err)
		}
	}
	for key, entry := range pendingCache {
		turn.ManifestAuditCache.put(key, entry)
	}
	encoded, err := json.Marshal(verdict)
	if err != nil {
		return "", nil, attempts, fmt.Errorf("marshal composed manifest audit: %w", err)
	}
	return string(encoded), verdict, attempts, nil
}

// manifestAuditTaskCacheKey binds reuse to every task-local input that can
// change the critic's answer: the canonical task and accepted SPEC context
// supplied by strategy, the original findings that name the task, and the
// current policy/schema version. Unrelated findings do not invalidate an
// unchanged task. Missing context disables caching rather than guessing.
func manifestAuditTaskCacheKey(turn *Turn, findings []Finding, taskID string) string {
	if turn == nil || turn.ManifestAuditCache == nil || len(turn.ManifestAuditInputs) == 0 {
		return ""
	}
	input, ok := turn.ManifestAuditInputs[taskID]
	if !ok || len(input) == 0 || strings.TrimSpace(turn.ManifestAuditPolicy) == "" {
		return ""
	}
	relevant := make([]Finding, 0)
	for _, finding := range findings {
		if findingMentionsManifestTask(finding, taskID) {
			relevant = append(relevant, finding)
		}
	}
	sort.Slice(relevant, func(i, j int) bool {
		left, _ := json.Marshal(relevant[i])
		right, _ := json.Marshal(relevant[j])
		return bytes.Compare(left, right) < 0
	})
	payload := struct {
		Input    json.RawMessage `json:"input"`
		Findings []Finding       `json:"findings"`
		Policy   string          `json:"policy"`
	}{Input: input, Findings: relevant, Policy: turn.ManifestAuditPolicy}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return ""
	}
	digest := sha256.Sum256(encoded)
	return fmt.Sprintf("sha256:%x", digest)
}

func findingMentionsManifestTask(finding Finding, taskID string) bool {
	for _, text := range []string{finding.File, finding.Issue, finding.Fix, finding.Invariant} {
		if strings.Contains(text, taskID) {
			return true
		}
	}
	return false
}

func parseManifestAuditFragment(text, kind string, ids []string) ([]ManifestAuditEntry, error) {
	raw, err := extractJSONObject(text)
	if err != nil {
		return nil, err
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &object); err != nil {
		return nil, err
	}
	if len(object) != 1 || object[kind] == nil {
		return nil, fmt.Errorf("expected only %q", kind)
	}
	var entries []ManifestAuditEntry
	if err := json.Unmarshal(object[kind], &entries); err != nil {
		return nil, err
	}
	if _, err := validateManifestAuditEntries(kind, ids, entries); err != nil {
		return nil, err
	}
	return entries, nil
}

func repairInstruction(contract string, parseErr error) string {
	if strings.HasPrefix(contract, "verdict:plan_manifest:") {
		specs, tasks, _ := manifestAuditIDs(contract)
		return fmt.Sprintf(`Your reply did not satisfy the complete plan-manifest review contract.

What was wrong: %v

Reply with ONLY one JSON object: {"verdict":"approve|request-changes","findings":[{"severity":"critical|major|minor","file":"manifest","line":0,"issue":"defect","fix":"bounded remedy"}],"manifest_audit":{"specs":[{"id":"SPEC-NNN","status":"pass|fail","evidence":"concrete manifest evidence"}],"tasks":[{"id":"T-NNN","status":"pass|fail","evidence":"concrete cohesion evidence","slice_probes":[{"slice":1,"status":"pass|fail","evidence":"exact probe/outcome/polarity evidence"}],"ownership":{"status":"pass|fail","evidence":"editable Produces/Modifies lanes required by the work unit"}}]}}

Include every SPEC exactly once: %s. Include every task exactly once: %s.
Approval requires all entries to pass; request-changes requires at least one
failed entry and one blocking finding. Every task needs one slice_probes entry
per acceptance slice plus ownership.`, parseErr, strings.Join(specs, ", "), strings.Join(tasks, ", "))
	}
	if contract == "verdict:native" {
		return fmt.Sprintf(`Your reply did not satisfy the required output format or an active deterministic capability rule.

Contract: %s
What was wrong: %v

Reply again with ONLY one JSON object, with no prose or Markdown fences, in exactly this shape:
{"verdict":"approve|request-changes","findings":[{"severity":"critical|major|minor","file":"path or *","line":0,"issue":"what is wrong","fix":"valid concrete remedy","invariant":"rule when class-level"}],"native_checks":{"completion":"concrete function/path evidence","resources":"concrete allocation/handle evidence","threads":"concrete ownership/join/unref/blocking evidence","representation":"concrete masks/width/byte-order/stride/alpha evidence","cleanup":"concrete null/error-path evidence","lane":"changed paths vs declared lane evidence"}}

All six native_checks values are required and must name concrete final-code evidence. The "What was wrong" field is an authoritative validation result, not a suggestion or a question. Apply it literally. If it says a finding is inadmissible or must be deleted, remove that finding; do not defend or repeat it. If no valid finding remains, approve with an empty findings array.`, contract, parseErr)
	}
	if contract == "json:plan_manifest_patch" {
		return fmt.Sprintf(`Your reply did not satisfy the transactional plan-manifest patch contract.

What was wrong: %v

Reply with ONLY one JSON object containing 1-%d operations, shaped like this example:
%s

Use 1-%d operations, one per task_id. add_task creates a task; replace_task and delete_task act only on existing task IDs. A split replaces the original and adds new task IDs. Add/replace operations require a complete task and an existing milestone. Delete accepts only op and task_id. Return no full manifest, Markdown, or prose.
%s`, parseErr, MaxPlanManifestPatchOperations, planManifestPatchExample, MaxPlanManifestPatchOperations, acceptanceProbeRule)
	}
	return fmt.Sprintf(`Your reply did not satisfy the required output format.

Contract: %s
What was wrong: %v

Reply again with ONLY the required format. No prose before or after it.`, contract, parseErr)
}

func contractRepairInstruction(contract string, parseErr error) string {
	return `TOOLS ARE UNAVAILABLE DURING CONTRACT REPAIR. The complete tool exchange and its results are already present above. Do not ask to call or repeat a tool; use that evidence and re-emit only the corrected contract.

` + repairInstruction(contract, parseErr)
}

// closeTextToolProtocol keeps the conversation and tool results but removes
// the stale catalogue and fence grammar from a request where tools are closed.
// A final instruction alone lost this conflict to the system catalogue and
// Qwen kept emitting inert tool envelopes (forced conclusion and B-487).
func closeTextToolProtocol(messages []provider.Message) []provider.Message {
	closed := append([]provider.Message{}, messages...)
	for i := range closed {
		if closed[i].Role != "system" {
			continue
		}
		if marker := strings.Index(closed[i].Content, "\n\n## How to use tools"); marker >= 0 {
			closed[i].Content = closed[i].Content[:marker] +
				"\n\nAll tools and tool-call syntax are unavailable for the remainder of this turn."
		}
	}
	return closed
}

// applySampling copies the duckling's sampling parameters onto a request, so a
// repair uses the same settings as the turn it is repairing.
func applySampling(req *provider.ChatRequest, d *DucklingConfig, contract string) {
	if d == nil {
		return
	}
	if d.Params.Temperature != nil {
		req.Temperature = d.Params.Temperature
	}
	req.MaxTokens = outputCapForContract(d.Params.MaxTokens, contract)
}

// triagerPrompt is 04 §6.6, verbatim.
//
// The instruction to answer null when unsure is the important line: a missed
// duplicate costs a second look, a wrongly closed one loses a real report.
const triagerPrompt = `You are the triager. Classify one bug report.

Reply with one JSON object:
{"severity":"critical"|"high"|"normal"|"low",
 "duplicate_of": "B-012" | null,
 "component": "short name or empty",
 "suspected_files": ["path", …],
 "reproducible": true|false|null,
 "task_title": "imperative one-liner for the fix task, or empty if not actionable",
 "test_strategy": "test-first" | "build-only",
 "test_reason": "one line",
 "deliverables": ["2-5 concrete, verifiable outcomes for the fix task", …],
 "proposal": [{"title":"imperative portion", "acceptance":["1-2 verifiable criteria"], "owns":["disjoint/path"]}],
 "reason": "one sentence"}

Base "duplicate_of" only on the open bugs you were given. If you are unsure,
answer null; a missed duplicate is cheaper than a wrongly closed bug.

"test_strategy" is your judgment on the HONEST verification for the fix:
- "test-first" when the bug is reproducible as an automated test (behaviour,
  crash, wrong data). Then "test_reason" sketches the reproduction the
  test-writer starts from, e.g. "POST /profile with empty name expects 422".
- "build-only" when the honest check is eyes (visual, cosmetic, layout,
  config): a forced test degenerates into grepping the source, which pins the
  implementation and not the bug. Then "test_reason" says why in one line.
You recommend; a person decides.

"deliverables" become the fix task's numbered work contract: each one a
concrete outcome a reviewer can check against the diff ("the brake resets
after a successful fs_read of the braked path", "a test asserts the reset"),
not steps and not vague goals. 2-5 of them; empty only if not actionable.

When the bug spans multiple concerns, you may add "proposal": portions with a
short title, no more than two acceptance criteria, and a complete Owns lane per
portion. Every path in suspected_files and owns must be repository-relative;
never return a bare filename such as service.go.
Inspect the project tree and choose the exact path.
Every suspected file must belong to one portion. Include
an existing sibling header when its source may change. A portion promising
tests, coverage, or regression proof must own the relevant test root and the
stack file that registers those tests. Keep portion lanes disjoint.
Split only concerns that can land on their own. A fix and its regression test
are one concern: under "test-first" the test path belongs to the same portion
as the code it exercises, never to a separate tests-only portion, because
test-first writes the test inside the fix task's lane. An existing test that
asserts what a portion changes belongs to that portion too. Each portion must
leave the full gate green on its own, and each acceptance criterion must be
checkable inside its own lane.
The proposal is advice only; it never creates tasks until a person promotes it.`

// usageMap is what goes to llm.jsonl for one call.
//
// reasoning_tokens is recorded when the endpoint reports it, and it is a share
// of completion_tokens rather than an addition to them — summing the two would
// double-count. "The run spent 400k tokens" and "the run spent 400k tokens, 380k
// of them thinking" call for different actions, and only the second explains a
// budget that ran out with nothing written.
func usageMap(u provider.Usage, messages ...provider.Message) map[string]interface{} {
	out := map[string]interface{}{
		"prompt_tokens":     u.PromptTokens,
		"completion_tokens": u.CompletionTokens,
	}
	if u.ReasoningTokens > 0 {
		out["reasoning_tokens"] = u.ReasoningTokens
	}
	if len(messages) == 1 {
		out["completion_breakdown"] = completionBreakdown(u, messages[0])
	}
	return out
}

// completionBreakdown attributes the completion budget to private reasoning
// and visible content/tool envelopes. Provider-reported reasoning tokens win.
// Local OpenAI-compatible servers commonly omit that detail even though they
// return separated reasoning text; in that case the split is a proportional
// estimate whose two token fields still add up to completion_tokens. Byte
// counts remain beside it so later analysis can replace the heuristic without
// losing the observation it was based on.
func completionBreakdown(u provider.Usage, m provider.Message) map[string]interface{} {
	toolBytes := 0
	for _, call := range m.ToolCalls {
		toolBytes += len(call.Function.Name) + len(call.Function.Arguments)
	}
	contentBytes := len(m.Content)
	reasoningBytes := len(m.Reasoning)
	reasoningTokens, contentTokens, unattributed := 0, 0, 0
	source := "unattributed"

	if u.ReasoningTokens > 0 {
		reasoningTokens = u.ReasoningTokens
		if reasoningTokens > u.CompletionTokens {
			reasoningTokens = u.CompletionTokens
		}
		contentTokens = u.CompletionTokens - reasoningTokens
		source = "provider"
	} else {
		reasoningWeight := provider.EstimateTokens(m.Reasoning)
		if reasoningBytes > 0 && reasoningWeight == 0 {
			reasoningWeight = 1
		}
		contentWeight := provider.EstimateTokens(m.Content) + toolBytes/4
		if contentBytes+toolBytes > 0 && contentWeight == 0 {
			contentWeight = 1
		}
		totalWeight := reasoningWeight + contentWeight
		switch {
		case totalWeight > 0:
			reasoningTokens = (u.CompletionTokens*reasoningWeight + totalWeight/2) / totalWeight
			if reasoningTokens > u.CompletionTokens {
				reasoningTokens = u.CompletionTokens
			}
			contentTokens = u.CompletionTokens - reasoningTokens
			if reasoningWeight > 0 {
				source = "proportional_text_estimate"
			} else {
				source = "observed_content_only"
			}
		default:
			unattributed = u.CompletionTokens
		}
	}

	return map[string]interface{}{
		"reasoning_tokens":    reasoningTokens,
		"content_tokens":      contentTokens,
		"unattributed_tokens": unattributed,
		"reasoning_bytes":     reasoningBytes,
		"content_bytes":       contentBytes,
		"tool_call_bytes":     toolBytes,
		"source":              source,
	}
}

// requestMap is what goes to llm.jsonl for one call's request.
//
// Shared with the failure path: a call that died has to record the same thing a
// call that worked does, or the one entry anybody would want to read would be
// the one written differently.
func requestMap(req provider.ChatRequest) map[string]interface{} {
	out := map[string]interface{}{
		"model":    req.Model,
		"messages": req.Messages,
	}
	if len(req.Tools) > 0 {
		out["tools"] = req.Tools
	}
	if req.ToolChoice != nil {
		out["tool_choice"] = req.ToolChoice
	}
	if req.Temperature != nil {
		out["temperature"] = *req.Temperature
	}
	if req.TopP != nil {
		out["top_p"] = *req.TopP
	}
	if req.MaxTokens != nil {
		out["max_tokens"] = *req.MaxTokens
	}
	if len(req.Stop) > 0 {
		out["stop"] = req.Stop
	}
	if req.Stream {
		out["stream"] = true
	}
	if req.StreamOptions != nil {
		out["stream_options"] = req.StreamOptions
	}
	if req.JSONMode {
		out["json_mode"] = true
	}
	for key, value := range req.Extra {
		// ChatRequest.MarshalJSON applies the same collision rule, so the log is
		// the actual top-level wire shape rather than an invented `extra` box.
		if _, exists := out[key]; !exists {
			out[key] = value
		}
	}
	if req.UsageDetail != nil {
		out["usage"] = req.UsageDetail
	}
	if req.Provider != nil {
		out["provider"] = req.Provider
	}
	return out
}
