package engineapi

import (
	"net/http"

	"github.com/jrullan/ducklab/internal/agenttoken"
	"github.com/jrullan/ducklab/internal/artifact"
	"github.com/jrullan/ducklab/internal/config"
	"github.com/jrullan/ducklab/internal/duckling"
	"github.com/jrullan/ducklab/internal/provider"
	"github.com/jrullan/ducklab/internal/report"
	"github.com/jrullan/ducklab/internal/runlog"
	"github.com/jrullan/ducklab/internal/service"
)

// Route describes one endpoint.
//
// This table is the SINGLE source for both the mux and the OpenAPI document.
// A hand-written spec alongside hand-written handlers drifts the moment
// someone adds a route and forgets the other file; deriving both from one
// table makes that impossible by construction (07 §7.3).
type Route struct {
	Method string
	Path   string
	// Auth is false only for /v1/health, which a client must reach before it
	// has read the token file.
	Auth bool
	// Request and Response are zero values of the DTOs. Their Go types are
	// reflected into JSON Schema, so the schema can never disagree with what
	// the handler actually encodes.
	Request any
	// RequestOptional documents a body the handler accepts being absent:
	// Request describes what MAY be sent, and no body keeps the endpoint's
	// older meaning. Without it the document marked every body required, and
	// POST /resume — callable with no body since before it took a note —
	// read as demanding one (review of #155).
	RequestOptional bool
	Response        any
	Summary         string
	// ClientMethod names the generated client method. Empty means the endpoint
	// is not exposed on the generated clients.
	ClientMethod string
	handler      func(*Server) http.HandlerFunc
}

// listOf documents a `{items, total}` envelope.
type listOf struct {
	Items any `json:"items"`
	Total int `json:"total"`
}

type healthResponse struct {
	OK         bool           `json:"ok"`
	Version    string         `json:"version"`
	Provenance string         `json:"provenance,omitempty"`
	UptimeS    int            `json:"uptime_s"`
	Queue      map[string]int `json:"queue"`
}

type acceptRequest struct {
	Message                  string   `json:"message"`
	ResolveAdditiveConflicts bool     `json:"resolve_additive_conflicts,omitempty"`
	HumanVerified            []int    `json:"human_verified,omitempty"`
	LaneWidening             []string `json:"lane_widening,omitempty"`
}

type restartRequest struct {
	Requester string `json:"requester"`
}

type recoveryRequest struct {
	CommitSHA string `json:"commit_sha"`
	Requester string `json:"requester"`
}

type recoveryResponse struct {
	CommitSHA string `json:"commit_sha"`
}

type remoteRequest struct {
	Actor  string `json:"actor"`
	Origin string `json:"origin,omitempty"`
	Branch string `json:"branch,omitempty"`
	Title  string `json:"title,omitempty"`
}

// abortRequest is the optional abort body. No body aborts as it always did;
// a reason is recorded with the abort, attributed to actor (B-524).
type abortRequest struct {
	Reason string `json:"reason,omitempty"`
	// Actor names the decider when it is not a person: "mcp:<client>".
	Actor string `json:"actor,omitempty"`
}

type rejectRequest struct {
	Reason string `json:"reason"`
	// Actor names the decider when it is not a person: "mcp:<client>". The
	// MCP used to fold it into the reason, and the record said a person
	// rejected what an operator did (review of #177).
	Actor      string `json:"actor,omitempty"`
	Resolution string `json:"resolution,omitempty"`
	CommitSHA  string `json:"commit_sha,omitempty"`
}

type rejectReceipt struct {
	Message string `json:"message"`
	Action  string `json:"action"`
}

type landRequest struct {
	CommitSHA string `json:"commit_sha"`
	Note      string `json:"note,omitempty"`
}

type answerRequest struct {
	QuestionID string `json:"question_id"`
	Answer     string `json:"answer"`
	Actor      string `json:"actor,omitempty"`
}

// candidateCriteriaRequest is the PUT body: the configured criteria per role.
type candidateCriteriaRequest struct {
	Criteria map[string][]string `json:"criteria"`
}

type rosterSetRequest struct {
	Mode      string   `json:"mode"`
	Role      string   `json:"role"`
	Duckling  string   `json:"duckling"`
	Ducklings []string `json:"ducklings"`
}

type ducklingTestRequest struct {
	Prompt string `json:"prompt"`
	Stream bool   `json:"stream"`
}

type ducklingTestResponse struct {
	Text      string  `json:"text"`
	TokensIn  int     `json:"tokens_in"`
	TokensOut int     `json:"tokens_out"`
	CostUSD   float64 `json:"cost_usd"`
}

type skillNewRequest struct {
	Name string `json:"name"`
	// Runnable scaffolds a run.sh too. Documentation-only is the default,
	// because it is the cheap and safe form (05 §7).
	Runnable bool `json:"runnable"`
}

type skillSaveRequest struct {
	// Content is the whole SKILL.md, frontmatter included.
	Content string `json:"content"`
}

type skillRunRequest struct {
	Args map[string]interface{} `json:"args"`
}

type benchRequest struct {
	Suite     string   `json:"suite"`
	Ducklings []string `json:"ducklings"`
	Modes     []string `json:"modes"`
	Keep      bool     `json:"keep"`
}

type diffResponse struct {
	Diff string `json:"diff"`
	// Tests is the part of Diff that touches test files, when the run was
	// flagged for editing tests the task never asked about (05 §5.3). Sent
	// separately so a client shows it first rather than hoping the reader
	// scrolls to it.
	Tests string `json:"tests,omitempty"`
	// Warning is what to tell the reader about Tests. Sent by the engine
	// rather than composed by each client: the CLI may not import verify
	// (AC-16), and three clients inventing three wordings for the same
	// finding is three things to keep in step.
	Warning string `json:"warning,omitempty"`
}

type verifyResponse struct {
	Output string `json:"output"`
}

type transcriptResponse struct {
	Markdown string `json:"markdown"`
}

type traceCheckResponse struct {
	Errors []map[string]string `json:"errors"`
}

// routeTable is the complete API surface.
func routeTable() []Route {
	return []Route{
		{Method: "GET", Path: "/v1/health", Auth: false,
			Response: healthResponse{}, Summary: "Engine liveness. No auth: a client must reach it before reading the token file.",
			ClientMethod: "Health", handler: func(s *Server) http.HandlerFunc { return s.handleHealth }},

		{Method: "GET", Path: "/v1/engine", Auth: true,
			Summary: "Engine info", ClientMethod: "Engine",
			handler: func(s *Server) http.HandlerFunc { return s.handleEngine }},

		{Method: "POST", Path: "/v1/shutdown", Auth: true,
			Summary: "Request a graceful stop",
			handler: func(s *Server) http.HandlerFunc { return s.handleShutdown }},
		{Method: "POST", Path: "/v1/restart", Auth: true,
			Request: restartRequest{}, Summary: "Checkpoint active runs for an attributed restart request", ClientMethod: "Restart",
			handler: func(s *Server) http.HandlerFunc { return s.handleRestart }},

		// Projects
		{Method: "GET", Path: "/v1/projects", Auth: true,
			Response: listOf{Items: []service.Project{}}, Summary: "List registered projects",
			ClientMethod: "ProjectList", handler: func(s *Server) http.HandlerFunc { return s.handleProjectList }},
		{Method: "POST", Path: "/v1/projects", Auth: true,
			Request: service.InitRequest{}, Response: service.Project{},
			Summary: "Open or initialise a project", ClientMethod: "ProjectInit",
			handler: func(s *Server) http.HandlerFunc { return s.handleProjectCreate }},
		{Method: "GET", Path: "/v1/project-presets", Auth: true,
			Response: listOf{Items: []service.ProjectPreset{}},
			Summary:  "The kinds of project the start flow can set up (run command, URL, smoke, conventions)", ClientMethod: "ProjectPresets",
			handler: func(s *Server) http.HandlerFunc { return s.handleProjectPresets }},
		{Method: "POST", Path: "/v1/projects/start", Auth: true,
			Request: service.ProjectStartRequest{}, Response: service.ProjectStartResult{},
			Summary: "Start a project from an idea: create it (git included) and start its intake run", ClientMethod: "ProjectStart",
			handler: func(s *Server) http.HandlerFunc { return s.handleProjectStart }},
		{Method: "GET", Path: "/v1/projects/{id}/doctor", Auth: true,
			Response: []config.Finding{}, Summary: "Deterministic project configuration findings", ClientMethod: "ConfigDoctor",
			handler: func(s *Server) http.HandlerFunc { return s.handleConfigDoctor }},
		{Method: "GET", Path: "/v1/projects/{id}/diagnostics", Auth: true,
			Response: service.ConfigDiagnostics{}, Summary: "Read-only remote and git tooling diagnostics", ClientMethod: "ConfigDiagnostics",
			handler: func(s *Server) http.HandlerFunc { return s.handleConfigDiagnostics }},
		{Method: "GET", Path: "/v1/projects/{id}/gate", Auth: true,
			Response:     service.GateStatus{},
			Summary:      "The configured gate beside the one detection finds today",
			ClientMethod: "ProjectGate",
			handler:      func(s *Server) http.HandlerFunc { return s.handleProjectGate }},
		{Method: "POST", Path: "/v1/projects/{id}/gate", Auth: true,
			Request: service.GateAdoptRequest{}, RequestOptional: true,
			Response:     service.GateStatus{},
			Summary:      "Adopt the detected gate. Never automatic: a gate decides what a verdict means.",
			ClientMethod: "ProjectGateAdopt",
			handler:      func(s *Server) http.HandlerFunc { return s.handleProjectGateAdopt }},
		{Method: "GET", Path: "/v1/projects/{id}/visual-check", Auth: true,
			Response:     service.VisualCheckView{},
			Summary:      "The visual gate: capture command, comparisons, recent captures and stored reference images",
			ClientMethod: "VisualCheck",
			handler:      func(s *Server) http.HandlerFunc { return s.handleVisualCheck }},
		{Method: "PUT", Path: "/v1/projects/{id}/visual-check", Auth: true,
			Request:      service.VisualCheckSetRequest{},
			Response:     service.VisualCheckView{},
			Summary:      "Replace the visual gate's capture command and comparisons",
			ClientMethod: "VisualCheckSet",
			handler:      func(s *Server) http.HandlerFunc { return s.handleVisualCheckSet }},
		{Method: "GET", Path: "/v1/projects/{id}/reference-images", Auth: true,
			Response:     listOf{Items: []service.ReferenceImageInfo{}},
			Summary:      "The project's stored reference images, newest first",
			ClientMethod: "ReferenceImages",
			handler:      func(s *Server) http.HandlerFunc { return s.handleReferenceImages }},
		{Method: "POST", Path: "/v1/projects/{id}/reference-images", Auth: true,
			Request:      service.ReferenceImportRequest{},
			Response:     service.ReferenceImageInfo{},
			Summary:      "Copy an image into the project's references and return its REF-IMG id",
			ClientMethod: "ReferenceImport",
			handler:      func(s *Server) http.HandlerFunc { return s.handleReferenceImport }},
		{Method: "GET", Path: "/v1/projects/{id}/reference-images/{ref}", Auth: true,
			Summary: "One stored reference image", ClientMethod: "ReferenceImage",
			handler: func(s *Server) http.HandlerFunc { return s.handleReferenceImage }},
		{Method: "POST", Path: "/v1/projects/{id}/gate/run", Auth: true,
			Response:     service.GateResult{},
			Summary:      "Run the gate now and report what happened. On demand: a gate can be a whole test suite.",
			ClientMethod: "GateRun",
			handler:      func(s *Server) http.HandlerFunc { return s.handleGateRun }},
		{Method: "GET", Path: "/v1/projects/{id}", Auth: true,
			Response: service.Project{}, Summary: "Get a project", ClientMethod: "ProjectGet",
			handler: func(s *Server) http.HandlerFunc { return s.handleProjectGet }},
		{Method: "PATCH", Path: "/v1/projects/{id}", Auth: true,
			Request: map[string]string{}, Response: service.Project{},
			Summary: "Update project config keys", ClientMethod: "ProjectUpdate",
			handler: func(s *Server) http.HandlerFunc { return s.handleProjectUpdate }},
		{Method: "DELETE", Path: "/v1/projects/{id}", Auth: true,
			Summary: "Unregister a project", ClientMethod: "ProjectForget",
			handler: func(s *Server) http.HandlerFunc { return s.handleProjectForget }},
		{Method: "GET", Path: "/v1/projects/{id}/app", Auth: true,
			Response:     service.AppStatus{},
			Summary:      "The application's run configuration and managed-process state",
			ClientMethod: "AppStatus",
			handler:      func(s *Server) http.HandlerFunc { return s.handleAppStatus }},
		{Method: "POST", Path: "/v1/projects/{id}/app/start", Auth: true,
			Response:     service.AppStatus{},
			Summary:      "Start the app via run.command as an engine-managed process",
			ClientMethod: "AppStart",
			handler:      func(s *Server) http.HandlerFunc { return s.handleAppStart }},
		{Method: "POST", Path: "/v1/projects/{id}/app/stop", Auth: true,
			Summary:      "Stop the managed app (kills the whole process group)",
			ClientMethod: "AppStop",
			handler:      func(s *Server) http.HandlerFunc { return s.handleAppStop }},
		{Method: "POST", Path: "/v1/projects/{id}/pull", Auth: true, Request: remoteRequest{}, Response: service.RemoteResult{}, Summary: "Explicitly fetch then fast-forward only; divergence always asks the person", ClientMethod: "ProjectPull", handler: func(s *Server) http.HandlerFunc { return s.handleProjectPull }},
		{Method: "POST", Path: "/v1/projects/{id}/push", Auth: true, Request: remoteRequest{}, Response: service.RemoteResult{}, Summary: "Explicitly push the current or named branch using the user's git credentials", ClientMethod: "ProjectPush", handler: func(s *Server) http.HandlerFunc { return s.handleProjectPush }},
		{Method: "POST", Path: "/v1/projects/{id}/pr", Auth: true, Request: remoteRequest{}, Response: service.RemoteResult{}, Summary: "Explicitly push and create a PR, or return a compare URL when gh is unavailable", ClientMethod: "ProjectPR", handler: func(s *Server) http.HandlerFunc { return s.handleProjectPR }},
		{Method: "GET", Path: "/v1/projects/{id}/status", Auth: true,
			Response: service.Status{}, Summary: "Project status, including ahead/behind publication state when divergent", ClientMethod: "ProjectStatus",
			handler: func(s *Server) http.HandlerFunc { return s.handleProjectStatus }},
		{Method: "POST", Path: "/v1/projects/{id}/recover/{action}", Auth: true,
			Request: recoveryRequest{}, Response: recoveryResponse{}, Summary: "Person-initiated orphan recovery: cherry-pick-chain or restore-as-fresh-commit", ClientMethod: "ProjectRecover",
			handler: func(s *Server) http.HandlerFunc { return s.handleProjectRecover }},

		// Ducklings
		{Method: "GET", Path: "/v1/ducklings", Auth: true,
			Response: listOf{Items: []duckling.Duckling{}}, Summary: "List ducklings",
			ClientMethod: "DucklingList", handler: func(s *Server) http.HandlerFunc { return s.handleDucklingList }},
		{Method: "GET", Path: "/v1/ducklings/scorecards", Auth: true,
			Response: listOf{Items: []service.Scorecard{}}, Summary: "Comparable duckling scorecards",
			ClientMethod: "Scorecards", handler: func(s *Server) http.HandlerFunc { return s.handleScorecards }},
		{Method: "PUT", Path: "/v1/ducklings/{id}", Auth: true,
			Request: service.DucklingUpdate{}, Summary: "Add or update a duckling; omitted fields keep their current values",
			ClientMethod: "DucklingSet",
			handler:      func(s *Server) http.HandlerFunc { return s.handleDucklingSet }},
		{Method: "DELETE", Path: "/v1/ducklings/{id}", Auth: true,
			Summary: "Remove a duckling", ClientMethod: "DucklingRemove",
			handler: func(s *Server) http.HandlerFunc { return s.handleDucklingRemove }},
		{Method: "GET", Path: "/v1/defaults/projects", Auth: true,
			Response: service.ProjectDefaultsView{}, Summary: "Where projects started from an idea go when no folder is named", ClientMethod: "ProjectDefaults",
			handler: func(s *Server) http.HandlerFunc { return s.handleProjectDefaults }},
		{Method: "PUT", Path: "/v1/defaults/projects", Auth: true,
			Request: service.ProjectDefaultsView{}, Response: service.ProjectDefaultsView{}, Summary: "Set the folder for new projects; empty restores ~/Ducklab", ClientMethod: "ProjectDefaultsSet",
			handler: func(s *Server) http.HandlerFunc { return s.handleProjectDefaultsSet }},
		{Method: "GET", Path: "/v1/defaults/engine", Auth: true,
			Response: service.EngineDefaultsView{}, Summary: "Engine concurrency cap and CPU ceiling", ClientMethod: "EngineDefaults",
			handler: func(s *Server) http.HandlerFunc { return s.handleEngineDefaults }},
		{Method: "PUT", Path: "/v1/defaults/engine", Auth: true,
			Request: service.EngineDefaultsView{}, Summary: "Replace the engine concurrency cap", ClientMethod: "EngineDefaultsSet",
			handler: func(s *Server) http.HandlerFunc { return s.handleEngineDefaultsSet }},
		{Method: "GET", Path: "/v1/defaults/diagnostics", Auth: true,
			Response: service.DiagnosticDefaultsView{}, Summary: "Registered harness project available to cross-project consultant diagnostics", ClientMethod: "DiagnosticDefaults",
			handler: func(s *Server) http.HandlerFunc { return s.handleDiagnosticDefaults }},
		{Method: "PUT", Path: "/v1/defaults/diagnostics", Auth: true,
			Request: service.DiagnosticDefaultsView{}, Response: service.DiagnosticDefaultsView{}, Summary: "Select the registered harness project used by consultant diagnostics", ClientMethod: "DiagnosticDefaultsSet",
			handler: func(s *Server) http.HandlerFunc { return s.handleDiagnosticDefaultsSet }},
		{Method: "GET", Path: "/v1/defaults/budget", Auth: true,
			Response:     service.BudgetView{},
			Summary:      "The budget every run starts with. It was invisible and immutable, so a run that hit the ceiling failed with a number nobody had chosen.",
			ClientMethod: "BudgetDefaults",
			handler:      func(s *Server) http.HandlerFunc { return s.handleBudgetDefaults }},
		{Method: "PUT", Path: "/v1/defaults/budget", Auth: true,
			Request: service.BudgetUpdate{}, Summary: "Update the default run budget; a field omitted keeps its current value",
			ClientMethod: "BudgetDefaultsSet",
			handler:      func(s *Server) http.HandlerFunc { return s.handleBudgetDefaultsSet }},
		{Method: "GET", Path: "/v1/defaults/autopilot", Auth: true,
			Summary:      "Autopilot and autonomy defaults",
			ClientMethod: "AutopilotDefaults",
			handler:      func(s *Server) http.HandlerFunc { return s.handleAutopilotDefaults }},
		{Method: "PUT", Path: "/v1/defaults/autopilot", Auth: true,
			Request: service.AutopilotDefaultsView{}, Summary: "Replace autopilot and autonomy defaults",
			ClientMethod: "AutopilotDefaultsSet",
			handler:      func(s *Server) http.HandlerFunc { return s.handleAutopilotDefaultsSet }},
		{Method: "POST", Path: "/v1/projects/{id}/install", Auth: true,
			Response:     service.InstallResult{},
			Summary:      "Run the project's declared install chain ([install] command in project.toml) so accepted work becomes the running app without leaving ducklab",
			ClientMethod: "ProjectInstall",
			handler:      func(s *Server) http.HandlerFunc { return s.handleProjectInstall }},
		{Method: "GET", Path: "/v1/defaults/candidates", Auth: true,
			Response:     service.CandidateCriteriaView{},
			Summary:      "Seat-suggestion criteria per role: what is in effect, the engine's defaults, and the catalog to choose from",
			ClientMethod: "CandidateCriteria",
			handler:      func(s *Server) http.HandlerFunc { return s.handleCandidateCriteria }},
		{Method: "PUT", Path: "/v1/defaults/candidates", Auth: true,
			Request: candidateCriteriaRequest{}, Response: service.CandidateCriteriaView{},
			Summary:      "Replace the configured seat-suggestion criteria (a role omitted keeps the default; an empty list turns its suggestions off)",
			ClientMethod: "CandidateCriteriaSet",
			handler:      func(s *Server) http.HandlerFunc { return s.handleCandidateCriteriaSet }},
		{Method: "GET", Path: "/v1/defaults/modes", Auth: true,
			Response:     service.ModeDefaultsView{},
			Summary:      "Per-mode defaults: rounds, the duckling line-up, and the per-turn model-call cap. All lived only in the scripts and the config.",
			ClientMethod: "ModeDefaults",
			handler:      func(s *Server) http.HandlerFunc { return s.handleModeDefaults }},
		{Method: "PUT", Path: "/v1/defaults/modes", Auth: true,
			Request: service.ModeDefaultsView{}, Summary: "Replace the per-mode defaults",
			ClientMethod: "ModeDefaultsSet",
			handler:      func(s *Server) http.HandlerFunc { return s.handleModeDefaultsSet }},
		{Method: "GET", Path: "/v1/providers", Auth: true,
			Response:     listOf{Items: []service.ProviderView{}},
			Summary:      "Configured providers. Carries the name of the key's environment variable, never a key (I10).",
			ClientMethod: "ProviderList",
			handler:      func(s *Server) http.HandlerFunc { return s.handleProviderList }},
		{Method: "GET", Path: "/v1/providers/{id}/model-endpoints", Auth: true,
			Response:     listOf{Items: []provider.ModelEndpoint{}},
			Summary:      "Concrete OpenRouter serving endpoints for a model, with exact price, quantization, and disclosed data policy",
			ClientMethod: "ProviderModelEndpoints",
			handler:      func(s *Server) http.HandlerFunc { return s.handleProviderModelEndpoints }},
		{Method: "GET", Path: "/v1/providers/{id}/models", Auth: true,
			Response:     listOf{Items: []string{}},
			Summary:      "Live model ids from a configured provider",
			ClientMethod: "ProviderModels",
			handler:      func(s *Server) http.HandlerFunc { return s.handleProviderModels }},
		{Method: "PUT", Path: "/v1/providers/{id}", Auth: true,
			Request: service.ProviderView{}, Summary: "Add or replace a provider",
			ClientMethod: "ProviderSet",
			handler:      func(s *Server) http.HandlerFunc { return s.handleProviderSet }},
		{Method: "DELETE", Path: "/v1/providers/{id}", Auth: true,
			Summary: "Remove a provider", ClientMethod: "ProviderRemove",
			handler: func(s *Server) http.HandlerFunc { return s.handleProviderRemove }},
		{Method: "POST", Path: "/v1/providers/{id}/login", Auth: true,
			Response:     service.ProviderLoginView{},
			Summary:      "Start a subscription sign-in (codex providers): returns the page and the one-time code the person approves; the engine collects the tokens, which never leave it. Person only.",
			ClientMethod: "ProviderLoginStart",
			handler:      func(s *Server) http.HandlerFunc { return s.handleProviderLoginStart }},
		{Method: "GET", Path: "/v1/providers/{id}/login", Auth: true,
			Response:     service.ProviderLoginView{},
			Summary:      "The sign-in waiting for approval, or the stored one",
			ClientMethod: "ProviderLoginStatus",
			handler:      func(s *Server) http.HandlerFunc { return s.handleProviderLoginStatus }},
		{Method: "DELETE", Path: "/v1/providers/{id}/login", Auth: true,
			Summary: "Forget a subscription sign-in. Person only.", ClientMethod: "ProviderLogout",
			handler: func(s *Server) http.HandlerFunc { return s.handleProviderLogout }},
		// Per-agent tokens (B-550)
		{Method: "GET", Path: "/v1/agent-tokens", Auth: true,
			Response: agentTokenList{}, Summary: "The person's per-agent tokens and whether the shared agent token is on. Person only.",
			ClientMethod: "AgentTokenList",
			handler:      func(s *Server) http.HandlerFunc { return s.handleAgentTokenList }},
		{Method: "POST", Path: "/v1/agent-tokens", Auth: true,
			Request: agentTokenCreateRequest{}, Response: agentTokenCreated{},
			Summary:      "Issue a token for one agent with its project grants; the secret is in this answer only. Person only.",
			ClientMethod: "AgentTokenCreate",
			handler:      func(s *Server) http.HandlerFunc { return s.handleAgentTokenCreate }},
		{Method: "GET", Path: "/v1/agent-tokens/self", Auth: true,
			Response: agentTokenSelf{}, Summary: "Which credential this request carries and, for an agent token, the projects it may reach",
			ClientMethod: "AgentTokenSelf",
			handler:      func(s *Server) http.HandlerFunc { return s.handleAgentTokenSelf }},
		{Method: "PUT", Path: "/v1/agent-tokens/legacy", Auth: true,
			Request: agentTokenLegacyRequest{}, Response: agentTokenLegacyResponse{},
			Summary:      "Turn the shared engine.json agent token on or off. Person only.",
			ClientMethod: "AgentTokenLegacySet",
			handler:      func(s *Server) http.HandlerFunc { return s.handleAgentTokenLegacy }},
		{Method: "PATCH", Path: "/v1/agent-tokens/{tok}", Auth: true,
			Request: agentTokenUpdateRequest{}, Response: agenttoken.View{},
			Summary:      "Rename a token or replace its project grants. Person only.",
			ClientMethod: "AgentTokenUpdate",
			handler:      func(s *Server) http.HandlerFunc { return s.handleAgentTokenUpdate }},
		{Method: "DELETE", Path: "/v1/agent-tokens/{tok}", Auth: true,
			Response: agenttoken.View{}, Summary: "Revoke a token for good. Person only.",
			ClientMethod: "AgentTokenRevoke",
			handler:      func(s *Server) http.HandlerFunc { return s.handleAgentTokenRevoke }},
		{Method: "POST", Path: "/v1/ducklings/{id}/test", Auth: true,
			Request: ducklingTestRequest{}, Response: ducklingTestResponse{},
			Summary: "One round-trip against a duckling", ClientMethod: "DucklingTest",
			handler: func(s *Server) http.HandlerFunc { return s.handleDucklingTest }},
		{Method: "POST", Path: "/v1/ducklings/{id}/probe", Auth: true,
			Response: duckling.Capabilities{}, Summary: "Force a capability re-probe",
			ClientMethod: "DucklingProbe", handler: func(s *Server) http.HandlerFunc { return s.handleDucklingProbe }},

		// Roster
		{Method: "GET", Path: "/v1/defaults/roster", Auth: true, Response: service.RosterView{}, Summary: "Global canonical roster", ClientMethod: "GlobalRosterGet", handler: func(s *Server) http.HandlerFunc { return s.handleGlobalRosterGet }},
		{Method: "PUT", Path: "/v1/defaults/roster", Auth: true, Request: rosterSetRequest{}, Response: service.RosterView{}, Summary: "Set global canonical roster", ClientMethod: "GlobalRosterSet", handler: func(s *Server) http.HandlerFunc { return s.handleGlobalRosterSet }},
		{Method: "GET", Path: "/v1/projects/{id}/roster", Auth: true,
			Response: service.RosterView{}, Summary: "Resolved roster", ClientMethod: "RosterGet",
			handler: func(s *Server) http.HandlerFunc { return s.handleRosterGet }},
		{Method: "PUT", Path: "/v1/projects/{id}/roster", Auth: true,
			Request: rosterSetRequest{}, Response: service.RosterView{},
			Summary: "Assign a duckling to a role", ClientMethod: "RosterSet",
			handler: func(s *Server) http.HandlerFunc { return s.handleRosterSet }},
		{Method: "DELETE", Path: "/v1/projects/{id}/roster", Auth: true,
			Request: rosterSetRequest{}, Response: service.RosterView{}, Summary: "Remove project roster pin", ClientMethod: "RosterUnpin",
			handler: func(s *Server) http.HandlerFunc { return s.handleRosterUnpin }},
		{Method: "GET", Path: "/v1/projects/{id}/roster/suggest", Auth: true,
			Response: listOf{Items: []service.Suggestion{}}, Summary: "Ranked roster suggestion",
			ClientMethod: "RosterSuggest", handler: func(s *Server) http.HandlerFunc { return s.handleRosterSuggest }},
		{Method: "POST", Path: "/v1/projects/{id}/roster/suggest", Auth: true,
			Response: service.RosterView{}, Summary: "Apply the suggestion",
			ClientMethod: "RosterApply", handler: func(s *Server) http.HandlerFunc { return s.handleRosterApply }},

		// Runs
		{Method: "POST", Path: "/v1/projects/{id}/runs", Auth: true,
			Request: service.RunRequest{}, Response: runlog.Run{},
			Summary: "Start a run", ClientMethod: "RunStart",
			handler: func(s *Server) http.HandlerFunc { return s.handleRunStart }},
		{Method: "GET", Path: "/v1/projects/{id}/skills", Auth: true,
			Response:     listOf{Items: []service.SkillSummary{}},
			Summary:      "Skills available to a project, project shadowing global",
			ClientMethod: "SkillList",
			handler:      func(s *Server) http.HandlerFunc { return s.handleSkillList }},
		{Method: "GET", Path: "/v1/projects/{id}/skills/{name}", Auth: true,
			Summary: "One skill, with its body and any validation problems", ClientMethod: "SkillGet",
			handler: func(s *Server) http.HandlerFunc { return s.handleSkillGet }},
		{Method: "POST", Path: "/v1/projects/{id}/skills", Auth: true,
			Request: skillNewRequest{}, Summary: "Scaffold a skill directory",
			ClientMethod: "SkillNew",
			handler:      func(s *Server) http.HandlerFunc { return s.handleSkillNew }},
		{Method: "PUT", Path: "/v1/projects/{id}/skills/{name}", Auth: true,
			Request: skillSaveRequest{}, Summary: "Replace a skill's SKILL.md; answers with the saved text's validation problems",
			ClientMethod: "SkillSave",
			handler:      func(s *Server) http.HandlerFunc { return s.handleSkillSave }},
		{Method: "DELETE", Path: "/v1/projects/{id}/skills/{name}", Auth: true,
			Summary:      "Delete a skill's directory, project or global",
			ClientMethod: "SkillDelete",
			handler:      func(s *Server) http.HandlerFunc { return s.handleSkillDelete }},
		{Method: "POST", Path: "/v1/projects/{id}/skills/{name}/run", Auth: true,
			Request: skillRunRequest{}, RequestOptional: true, Summary: "Run a skill. No model is involved.",
			ClientMethod: "SkillRun",
			handler:      func(s *Server) http.HandlerFunc { return s.handleSkillRun }},
		{Method: "POST", Path: "/v1/bench/start", Auth: true,
			Request:      benchRequest{},
			Summary:      "Start a bench without holding the request open: cells run as ordinary runs and the result appears in the list when done.",
			ClientMethod: "BenchStart",
			handler:      func(s *Server) http.HandlerFunc { return s.handleBenchStart }},
		{Method: "POST", Path: "/v1/bench", Auth: true,
			Request:      benchRequest{},
			Summary:      "Run a benchmark suite. No project; every cell is a throwaway.",
			ClientMethod: "Bench",
			handler:      func(s *Server) http.HandlerFunc { return s.handleBench }},
		{Method: "GET", Path: "/v1/bench", Auth: true,
			Response: listOf{Items: []service.BenchSummary{}},
			Summary:  "Past bench results, newest first", ClientMethod: "BenchList",
			handler: func(s *Server) http.HandlerFunc { return s.handleBenchList }},
		{Method: "GET", Path: "/v1/bench/{suite}/{stamp}", Auth: true,
			Summary: "One bench result", ClientMethod: "BenchGet",
			handler: func(s *Server) http.HandlerFunc { return s.handleBenchGet }},
		{Method: "GET", Path: "/v1/runs", Auth: true,
			Response: listOf{Items: []runlog.Run{}}, Summary: "List runs", ClientMethod: "RunList",
			handler: func(s *Server) http.HandlerFunc { return s.handleRunList }},
		{Method: "GET", Path: "/v1/runs/{id}", Auth: true,
			Response: service.RunDetail{}, Summary: "Run detail with events", ClientMethod: "RunGet",
			handler: func(s *Server) http.HandlerFunc { return s.handleRunGet }},
		{Method: "GET", Path: "/v1/runs/{id}/captures/{name}", Auth: true,
			Summary: "Attached render capture", ClientMethod: "RunCapture",
			handler: func(s *Server) http.HandlerFunc { return s.handleRunCapture }},
		{Method: "GET", Path: "/v1/runs/{id}/diff", Auth: true,
			Response: diffResponse{}, Summary: "Working diff", ClientMethod: "RunDiff",
			handler: func(s *Server) http.HandlerFunc { return s.handleRunDiff }},
		{Method: "GET", Path: "/v1/runs/{id}/candidates", Auth: true,
			Response:     listOf{Items: []service.CandidateView{}},
			Summary:      "Anonymised candidates. Carries no authorship, by design (I7).",
			ClientMethod: "RunCandidates", handler: func(s *Server) http.HandlerFunc { return s.handleRunCandidates }},
		{Method: "GET", Path: "/v1/runs/{id}/prototype", Auth: true,
			Response: service.Prototype{}, Summary: "The last browser-verified prototype in this coordinator session", ClientMethod: "RunPrototype",
			handler: func(s *Server) http.HandlerFunc { return s.handleRunPrototype }},
		{Method: "GET", Path: "/v1/runs/{id}/brief", Auth: true,
			Summary: "What a person asked this run for, verbatim", ClientMethod: "RunBrief",
			handler: func(s *Server) http.HandlerFunc { return s.handleRunBrief }},
		{Method: "POST", Path: "/v1/runs/{id}/app/start", Auth: true,
			Response:     service.AppStatus{},
			Summary:      "Start the project's app from a paused run's worktree, so the person can verify its live checks on the change awaiting decision. Uses the registered run.command; shares the project's one managed-app slot; stopped by the decision",
			ClientMethod: "RunAppStart",
			handler:      func(s *Server) http.HandlerFunc { return s.handleRunAppStart }},
		{Method: "GET", Path: "/v1/runs/{id}/verify", Auth: true,
			Response: verifyResponse{}, Summary: "Gate output", ClientMethod: "RunVerify",
			handler: func(s *Server) http.HandlerFunc { return s.handleRunVerify }},
		{Method: "GET", Path: "/v1/runs/{id}/transcript", Auth: true,
			Response: transcriptResponse{}, Summary: "Rendered transcript", ClientMethod: "RunTranscript",
			handler: func(s *Server) http.HandlerFunc { return s.handleRunTranscript }},
		{Method: "GET", Path: "/v1/runs/{id}/llm", Auth: true,
			Summary: "Recorded model calls, redacted", ClientMethod: "RunLLM",
			handler: func(s *Server) http.HandlerFunc { return s.handleRunLLM }},
		{Method: "POST", Path: "/v1/runs/{id}/accept", Auth: true,
			Request: acceptRequest{}, RequestOptional: true, Response: service.AcceptResult{},
			Summary: "Accept, commit, then publish according to the configured remote.on_accept policy", ClientMethod: "RunAccept",
			handler: func(s *Server) http.HandlerFunc { return s.handleRunAccept }},
		{Method: "POST", Path: "/v1/runs/{id}/reject", Auth: true,
			Request: rejectRequest{}, RequestOptional: true, Response: rejectReceipt{}, Summary: "Reject; a reasoned document discard returns the request-changes signpost", ClientMethod: "RunReject",
			handler: func(s *Server) http.HandlerFunc { return s.handleRunReject }},
		{Method: "POST", Path: "/v1/runs/{id}/land", Auth: true,
			Request: landRequest{}, Summary: "Record a manual landing", ClientMethod: "RunLand",
			handler: func(s *Server) http.HandlerFunc { return s.handleRunLand }},
		{Method: "POST", Path: "/v1/runs/{id}/abort", Auth: true,
			Request: abortRequest{}, RequestOptional: true,
			Summary: "Abort; an optional reason is recorded with the decision", ClientMethod: "RunAbort",
			handler: func(s *Server) http.HandlerFunc { return s.handleRunAbort }},
		{Method: "POST", Path: "/v1/runs/{id}/resume", Auth: true,
			Request: resumeRequest{}, RequestOptional: true, Response: runlog.Run{},
			Summary: "Resume a paused run; an optional note rides its next turns beside the launch note", ClientMethod: "RunResume",
			handler: func(s *Server) http.HandlerFunc { return s.handleRunResume }},
		{Method: "POST", Path: "/v1/runs/{id}/reseat", Auth: true,
			Response: runlog.Run{}, Summary: "Reseat a weather-paused run onto a fixed or Flock-ranked fallback and resume", ClientMethod: "RunReseat",
			handler: func(s *Server) http.HandlerFunc { return s.handleRunReseat }},
		{Method: "POST", Path: "/v1/runs/{id}/findings/file", Auth: true,
			Response:     bugItems{},
			Summary:      "File the run's final reviewer findings as bug reports, with provenance",
			ClientMethod: "RunFileFindings",
			handler:      func(s *Server) http.HandlerFunc { return s.handleRunFileFindings }},
		{Method: "POST", Path: "/v1/runs/{id}/budget/lift", Auth: true,
			Request: liftRequest{}, Response: runlog.Run{},
			Summary:      "Remove one budget cap (tokens, usd, turns, wallclock, calls) from a live run — one-way, recorded",
			ClientMethod: "RunBudgetLift",
			handler:      func(s *Server) http.HandlerFunc { return s.handleRunBudgetLift }},
		{Method: "POST", Path: "/v1/runs/{id}/answer", Auth: true,
			Request: answerRequest{}, Summary: "Answer a pending question", ClientMethod: "RunAnswer",
			handler: func(s *Server) http.HandlerFunc { return s.handleRunAnswer }},
		// B-530: an agent's door to a decision only the person may make.
		{Method: "POST", Path: "/v1/runs/{id}/approval-requests", Auth: true,
			Request: service.ApprovalRequestInput{}, Response: runlog.ApprovalRequest{},
			Summary:      "File an approval request: an agent asks the person to make a human-only decision (accept with lane widening or manual verification, an oracle answer)",
			ClientMethod: "ApprovalRequestFile",
			handler:      func(s *Server) http.HandlerFunc { return s.handleApprovalRequestFile }},
		{Method: "POST", Path: "/v1/runs/{id}/approval-requests/{req}/approve", Auth: true,
			Response:     service.ApprovalDecision{},
			Summary:      "The person confirms an approval request; the decision runs as human and records both actors. Person's credential only",
			ClientMethod: "ApprovalRequestApprove",
			handler:      func(s *Server) http.HandlerFunc { return s.handleApprovalRequestApprove }},
		{Method: "POST", Path: "/v1/runs/{id}/approval-requests/{req}/decline", Auth: true,
			Request: declineRequest{}, RequestOptional: true, Response: runlog.ApprovalRequest{},
			Summary:      "The person declines an approval request; nothing is decided. Person's credential only",
			ClientMethod: "ApprovalRequestDecline",
			handler:      func(s *Server) http.HandlerFunc { return s.handleApprovalRequestDecline }},

		// The cycle
		{Method: "GET", Path: "/v1/projects/{id}/bugs", Auth: true,
			Summary: "List bugs", ClientMethod: "BugList",
			handler: func(s *Server) http.HandlerFunc { return s.handleBugList }},
		{Method: "POST", Path: "/v1/projects/{id}/bugs", Auth: true,
			Request: service.BugRequest{}, Summary: "Report a bug", ClientMethod: "BugAdd",
			handler: func(s *Server) http.HandlerFunc { return s.handleBugAdd }},
		{Method: "GET", Path: "/v1/projects/{id}/bugs/{bug}", Auth: true,
			Summary: "Read one bug's full report", ClientMethod: "BugGet",
			handler: func(s *Server) http.HandlerFunc { return s.handleBugGet }},
		{Method: "PUT", Path: "/v1/projects/{id}/bugs/{bug}", Auth: true,
			Request:      service.BugEditRequest{},
			Summary:      "Correct what a report says. A bug could be moved, triaged and promoted but never edited.",
			ClientMethod: "BugEdit",
			handler:      func(s *Server) http.HandlerFunc { return s.handleBugEdit }},
		{Method: "PUT", Path: "/v1/projects/{id}/tasks/{task}", Auth: true,
			Response: service.TaskView{}, Summary: "Amend one existing task in the approved plan; neighbouring sections remain unchanged", ClientMethod: "TaskBodyUpdate",
			handler: func(s *Server) http.HandlerFunc { return s.handleTaskBodyUpdate }},
		{Method: "POST", Path: "/v1/projects/{id}/tasks/{task}/land", Auth: true,
			Request: service.TaskLandRequest{}, Response: runlog.Run{},
			Summary: "Declare a task completed by a commit already reachable from the default branch", ClientMethod: "TaskLand",
			handler: func(s *Server) http.HandlerFunc { return s.handleTaskLand }},
		{Method: "DELETE", Path: "/v1/projects/{id}/tasks/{task}", Auth: true,
			Summary:      "Remove a task from the plan. Refused once a run has named it.",
			ClientMethod: "TaskRemove",
			handler:      func(s *Server) http.HandlerFunc { return s.handleTaskRemove }},
		{Method: "DELETE", Path: "/v1/projects/{id}/artifacts/{kind}/proposal", Auth: true,
			Summary:      "Discard a pending proposal. A rejected one stays on disk by design (05 §1.1); this is the person's explicit act of letting it go.",
			ClientMethod: "ArtifactDiscard",
			handler:      func(s *Server) http.HandlerFunc { return s.handleArtifactDiscard }},
		{Method: "POST", Path: "/v1/projects/{id}/bugs/triage", Auth: true,
			Request: service.BugTriageRequest{}, Response: runlog.Run{},
			Summary: "Triage the open bugs, or relaunch a triage's bugs with another triager", ClientMethod: "BugTriage",
			handler: func(s *Server) http.HandlerFunc { return s.handleBugTriage }},
		{Method: "POST", Path: "/v1/projects/{id}/bugs/{bug}/promote", Auth: true,
			Summary: "Promote a bug to a task", ClientMethod: "BugPromote",
			handler: func(s *Server) http.HandlerFunc { return s.handleBugPromote }},
		{Method: "POST", Path: "/v1/projects/{id}/bugs/{bug}/status", Auth: true,
			Summary: "Move a bug", ClientMethod: "BugMove",
			handler: func(s *Server) http.HandlerFunc { return s.handleBugMove }},
		{Method: "GET", Path: "/v1/projects/{id}/reviews", Auth: true,
			Summary: "List reviews", ClientMethod: "ReviewList",
			handler: func(s *Server) http.HandlerFunc { return s.handleReviewList }},
		{Method: "GET", Path: "/v1/projects/{id}/reviews/{task}", Auth: true,
			Summary: "Read a review", ClientMethod: "ReviewGet",
			handler: func(s *Server) http.HandlerFunc { return s.handleReviewGet }},
		{Method: "GET", Path: "/v1/projects/{id}/releases", Auth: true,
			Summary: "List releases", ClientMethod: "ReleaseList",
			handler: func(s *Server) http.HandlerFunc { return s.handleReleaseList }},
		{Method: "GET", Path: "/v1/projects/{id}/releases/{version}", Auth: true,
			Summary: "Read a release", ClientMethod: "ReleaseGet",
			handler: func(s *Server) http.HandlerFunc { return s.handleReleaseGet }},
		{Method: "POST", Path: "/v1/projects/{id}/releases", Auth: true,
			Request: service.ReleaseRequest{}, Response: runlog.Run{},
			Summary: "Plan a release", ClientMethod: "ReleasePlan",
			handler: func(s *Server) http.HandlerFunc { return s.handleReleasePlan }},
		{Method: "POST", Path: "/v1/projects/{id}/releases/{version}/cut", Auth: true,
			Summary: "Cut a planned release", ClientMethod: "ReleaseCut",
			handler: func(s *Server) http.HandlerFunc { return s.handleReleaseCut }},
		{Method: "GET", Path: "/v1/projects/{id}/autonomy", Auth: true,
			Summary: "The project's declared autonomy", ClientMethod: "ProjectAutonomy",
			handler: func(s *Server) http.HandlerFunc { return s.handleProjectAutonomyGet }},
		{Method: "PUT", Path: "/v1/projects/{id}/autonomy", Auth: true,
			Summary: "Set the project's autonomy", ClientMethod: "ProjectAutonomySet",
			handler: func(s *Server) http.HandlerFunc { return s.handleProjectAutonomySet }},
		{Method: "GET", Path: "/v1/projects/{id}/autopilot", Auth: true,
			Summary: "Autopilot state for a project", ClientMethod: "AutopilotStatus",
			handler: func(s *Server) http.HandlerFunc { return s.handleAutopilotGet }},
		{Method: "POST", Path: "/v1/projects/{id}/autopilot", Auth: true,
			Summary: "Turn the autopilot on or off", ClientMethod: "AutopilotSet",
			handler: func(s *Server) http.HandlerFunc { return s.handleAutopilotSet }},
		{Method: "POST", Path: "/v1/projects/{id}/reviews", Auth: true,
			Request: service.ReviewRequest{}, Response: runlog.Run{},
			Summary: "Review an accepted task", ClientMethod: "ReviewStart",
			handler: func(s *Server) http.HandlerFunc { return s.handleReviewStart }},
		{Method: "POST", Path: "/v1/projects/{id}/chats", Auth: true,
			Request: service.ChatStartRequest{}, Response: runlog.Run{},
			Summary:      "Start a conversation with a chosen duckling about a bug, task, or document section, with its history as context",
			ClientMethod: "ChatStart",
			handler:      func(s *Server) http.HandlerFunc { return s.handleChatStart }},
		{Method: "POST", Path: "/v1/runs/{id}/chat/end", Auth: true,
			Response: runlog.Run{}, Summary: "End a chat as finished — a done consultation is not an abort",
			ClientMethod: "ChatEnd",
			handler:      func(s *Server) http.HandlerFunc { return s.handleChatEnd }},
		{Method: "POST", Path: "/v1/runs/{id}/chat", Auth: true,
			Request: chatSendRequest{}, Response: runlog.Run{},
			Summary:      "Send the next message in a paused chat",
			ClientMethod: "ChatSend",
			handler:      func(s *Server) http.HandlerFunc { return s.handleChatSend }},
		{Method: "POST", Path: "/v1/runs/{id}/chat/consultant", Auth: true,
			Request: chatSwitchRequest{}, Response: runlog.Run{},
			Summary:      "Switch a paused chat's consultant duckling; the next reply comes from the new one with the whole conversation so far",
			ClientMethod: "ChatSwitch",
			handler:      func(s *Server) http.HandlerFunc { return s.handleChatSwitch }},
		{Method: "POST", Path: "/v1/projects/{id}/tests", Auth: true,
			Request: service.TestFirstRequest{}, Response: runlog.Run{},
			Summary:      "Write the failing test for a task, before the code exists",
			ClientMethod: "TestStart",
			handler:      func(s *Server) http.HandlerFunc { return s.handleTestStart }},
		{Method: "POST", Path: "/v1/projects/{id}/bugs/{bug}/attachments", Auth: true,
			Request:      attachRequest{},
			Summary:      "Attach a file (base64) to a bug — the screenshot that says what a paragraph cannot",
			ClientMethod: "BugAttach",
			handler:      func(s *Server) http.HandlerFunc { return s.handleBugAttach }},
		{Method: "GET", Path: "/v1/projects/{id}/bugs/{bug}/attachments/{name}", Auth: true,
			Summary:      "Serve one bug attachment",
			ClientMethod: "BugAttachment",
			handler:      func(s *Server) http.HandlerFunc { return s.handleBugAttachment }},
		{Method: "POST", Path: "/v1/projects/{id}/tasks/{task}/retire-test", Auth: true,
			Response:     runlog.Run{},
			Summary:      "Withdraw a committed failing test: revert its commit, free the task and the queue",
			ClientMethod: "TestRetire",
			handler:      func(s *Server) http.HandlerFunc { return s.handleTestRetire }},
		{Method: "POST", Path: "/v1/projects/{id}/stages/{stage}", Auth: true,
			Request: service.StageRequest{}, RequestOptional: true, Response: runlog.Run{},
			Summary: "Run intake, spec or plan", ClientMethod: "StageStart",
			handler: func(s *Server) http.HandlerFunc { return s.handleStageStart }},
		{Method: "GET", Path: "/v1/projects/{id}/artifacts/{kind}", Auth: true,
			Summary: "Read an artifact and any pending proposal", ClientMethod: "ArtifactGet",
			handler: func(s *Server) http.HandlerFunc { return s.handleArtifactGet }},
		{Method: "POST", Path: "/v1/projects/{id}/artifacts/{kind}/lint", Auth: true,
			Request: service.ArtifactLintRequest{}, Response: service.ArtifactLintResult{},
			Summary: "Preflight candidate artifact grammar without writing a proposal or running graph/semantic checks", ClientMethod: "ArtifactLint",
			handler: func(s *Server) http.HandlerFunc { return s.handleArtifactLint }},
		{Method: "POST", Path: "/v1/projects/{id}/artifacts/{kind}/promote", Auth: true,
			Summary: "Accept a pending proposal", ClientMethod: "ArtifactPromote",
			handler: func(s *Server) http.HandlerFunc { return s.handleArtifactPromote }},
		{Method: "GET", Path: "/v1/projects/{id}/tasks", Auth: true,
			Response: listOf{Items: []service.TaskView{}}, Summary: "Tasks from the plan",
			ClientMethod: "TaskList", handler: func(s *Server) http.HandlerFunc { return s.handleTaskList }},
		{Method: "GET", Path: "/v1/projects/{id}/next", Auth: true,
			Response: listOf{Items: []service.NextStep{}}, Summary: "The project's suggested next steps",
			ClientMethod: "ProjectNext", handler: func(s *Server) http.HandlerFunc { return s.handleProjectNext }},
		{Method: "GET", Path: "/v1/projects/{id}/next/{ref}", Auth: true,
			Response: service.Journey{}, Summary: "One bug's or task's journey: its ladder position and the door that is next",
			ClientMethod: "NextFor", handler: func(s *Server) http.HandlerFunc { return s.handleNextFor }},
		{Method: "GET", Path: "/v1/projects/{id}/tasks/next", Auth: true,
			Response: service.TaskView{}, Summary: "First task whose dependencies are met",
			ClientMethod: "TaskNext", handler: func(s *Server) http.HandlerFunc { return s.handleTaskNext }},
		{Method: "GET", Path: "/v1/projects/{id}/trace/{anyID}", Auth: true,
			Response: artifact.Node{}, Summary: "Walk the spine from an id",
			ClientMethod: "TraceShow", handler: func(s *Server) http.HandlerFunc { return s.handleTraceShow }},

		// Reporting
		{Method: "GET", Path: "/v1/projects/{id}/report", Auth: true,
			Response: report.Report{}, Summary: "Solo-baseline comparison", ClientMethod: "Report",
			handler: func(s *Server) http.HandlerFunc { return s.handleReport }},
		{Method: "GET", Path: "/v1/projects/{id}/report/flow", Auth: true,
			Response: renderedResponse{}, Summary: "Flow report: where delivery time goes — model turns, gates and owner waits, what the owner was waited on for, bug lead time and owner actions, first-pass builds. Deterministic, model-free.",
			ClientMethod: "FlowReport",
			handler:      func(s *Server) http.HandlerFunc { return s.handleFlowReport }},
		{Method: "GET", Path: "/v1/projects/{id}/trace/check", Auth: true,
			Response: traceCheckResponse{}, Summary: "Traceability check (deterministic, model-free)",
			ClientMethod: "TraceCheck",
			handler:      func(s *Server) http.HandlerFunc { return s.handleTraceCheck }},
		{Method: "GET", Path: "/v1/projects/{id}/trace/report", Auth: true,
			Response:     renderedResponse{},
			Summary:      "The development report: narrative from the approved requirements, the requirement→spec→task matrix with statuses, bug fixes, releases, spine health. Deterministic — no model writes the record.",
			ClientMethod: "TraceReport",
			handler:      func(s *Server) http.HandlerFunc { return s.handleTraceReport }},

		// Stream
		{Method: "GET", Path: "/v1/events", Auth: true,
			Summary: "SSE event stream, filtered by ?project= and/or ?run= (unknown parameters are refused). Accepts ?token= because EventSource cannot set headers. Last-Event-ID resumes a single-run stream; the all-runs stream has no cursor, so a reconnecting client resyncs from a snapshot.",
			handler: func(s *Server) http.HandlerFunc { return s.handleEvents }},
	}
}
