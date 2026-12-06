// Package engineapi implements the HTTP API for the ducklab engine.
// Handlers decode DTOs, call service methods, and encode DTOs. No logic here.
package engineapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	netpprof "net/http/pprof"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jrullan/ducklab/internal/agenttoken"
	"github.com/jrullan/ducklab/internal/bench"
	"github.com/jrullan/ducklab/internal/bug"
	"github.com/jrullan/ducklab/internal/bus"
	"github.com/jrullan/ducklab/internal/report"
	"github.com/jrullan/ducklab/internal/runlog"
	"github.com/jrullan/ducklab/internal/service"
	"github.com/jrullan/ducklab/internal/verify"
)

// Server is the engine API server.
type Server struct {
	svc *service.Service
	bus *bus.Bus
	// token is the person's credential; agentToken the agents' (B-530).
	// Which one a request presents decides every actor it records.
	token      string
	agentToken string
	// agentTokens are the person's per-agent credentials (B-550). Nil
	// means the engine knows only the two shared ones.
	agentTokens *agenttoken.Store
	version     string
	provenance  string
	allowOrigin string
	mux         *http.ServeMux

	// OnShutdown, if set, is invoked by POST /v1/shutdown. The daemon owns
	// the actual stop sequence; the API only requests it.
	OnShutdown func()

	// Seams for testing the SSE path without a full Service.
	runDirFn    func(runID string) string
	projectIDFn func(runID string) string
	// hookDuringReplay, if set, runs while the backlog is being replayed.
	// It exists so a test can emit an event exactly inside the
	// replay/subscribe window, which is the only way to prove that window
	// loses nothing.
	hookDuringReplay func()
	// acceptWait bounds how long POST /accept waits for the accept to settle
	// before answering in_progress (B-529). A field so a test can shorten it.
	acceptWait time.Duration
}

// defaultAcceptWait leaves headroom under engineclt's 30 s client timeout.
const defaultAcceptWait = 20 * time.Second

// New creates a new engine API server.
func New(svc *service.Service, b *bus.Bus, token, version, provenance string, allowOrigins ...string) *Server {
	p := provenance
	if p == "" {
		p = "unknown@unknown"
	}
	s := &Server{
		svc:        svc,
		bus:        b,
		token:      token,
		version:    version,
		provenance: p,
		allowOrigin: func() string {
			if len(allowOrigins) > 0 {
				return allowOrigins[0]
			}
			return ""
		}(),
		mux:        http.NewServeMux(),
		acceptWait: defaultAcceptWait,
	}
	s.runDirFn = func(runID string) string { return svc.RunDir(runID) }
	s.projectIDFn = func(runID string) string {
		if d, err := svc.RunGet(context.Background(), runID); err == nil && d.Run != nil {
			return d.Run.ProjectID
		}
		return ""
	}
	s.routes()
	return s
}

// ServeHTTP implements http.Handler.
//
// CORS preflight is answered here, before routing. Go's ServeMux matches
// method-specific patterns ("GET /v1/runs"), so an OPTIONS request matches no
// route and would get a 405 with no CORS headers — which means every
// browser-side fetch carrying an Authorization header fails before it is ever
// sent. The desktop app cannot talk to the engine at all without this.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		s.setCORS(w, r)
		if w.Header().Get("Access-Control-Allow-Origin") == "" {
			// Unknown origin: refuse rather than answer a preflight we would
			// not honour anyway.
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Access-Control-Max-Age", "600")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	s.setCORS(w, r)
	s.mux.ServeHTTP(w, r)
}

// routes wires the table into the mux. Both the mux and the OpenAPI document
// are built from routeTable(), so a route can never exist in one and not the
// other.
func (s *Server) routes() {
	for _, r := range routeTable() {
		h := r.handler(s)
		if r.Auth {
			h = s.auth(s.agentScope(r, h))
		}
		s.mux.HandleFunc(r.Method+" "+r.Path, h)
	}
	// Keep unknown-route 404s distinguishable from resource/data 404s. The
	// desktop uses this explicit signal for version-skew recovery; it must not
	// infer staleness from arbitrary application-level not-found responses.
	s.mux.HandleFunc("/v1/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Ducklab-Unknown-Route", "true")
		http.NotFound(w, r)
	})
	s.mux.HandleFunc("GET /v1/openapi.json", s.handleOpenAPI)
	// pprof, token-guarded, outside the route table (debug surface, not API).
	// The one time a goroutine dump was needed — an exec that survived its
	// abort — the engine's stderr pointed at /dev/null and the diagnosis ran
	// blind. Loopback-only plus auth: same trust boundary as everything else.
	s.mux.HandleFunc("GET /debug/pprof/", s.auth(s.unscopedOnly(netpprof.Index)))
	s.mux.HandleFunc("GET /debug/pprof/profile", s.auth(s.unscopedOnly(netpprof.Profile)))
}

// allowedOrigins are the only origins permitted to call the engine.
// 07 §1 forbids a wildcard: the engine is loopback-only and token-guarded,
// and a wildcard would let any page in a browser probe it.
func allowedOriginList() string {
	out := make([]string, 0, len(allowedOrigins))
	for o := range allowedOrigins {
		out = append(out, o)
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}

// The Linux webview loads "wails://" and sends Origin: wails://localhost.
// These values were MEASURED from a running app, not guessed: the earlier
// list was invented and every request the desktop made was refused, which the
// browser reports only as "Load failed" with no origin named.
var allowedOrigins = map[string]bool{
	"wails://localhost":       true, // Linux (GTK/WebKitGTK) and macOS
	"wails://wails":           true, // Windows (WebView2)
	"http://wails.localhost":  true, // Windows, older WebView2 builds
	"https://wails.localhost": true,
}

// allowedMethodList names every method the routes table registers, plus
// OPTIONS for the preflight itself. Computed once on first use: the table is
// static, and a package-level initializer would cycle through the handlers.
var (
	allowedMethodsOnce sync.Once
	allowedMethods     string
)

func allowedMethodList() string {
	allowedMethodsOnce.Do(func() {
		seen := map[string]bool{"OPTIONS": true}
		for _, rt := range routeTable() {
			seen[rt.Method] = true
		}
		methods := make([]string, 0, len(seen))
		for m := range seen {
			methods = append(methods, m)
		}
		sort.Strings(methods)
		allowedMethods = strings.Join(methods, ", ")
	})
	return allowedMethods
}

func setCORS(w http.ResponseWriter, r *http.Request) {
	(&Server{}).setCORS(w, r)
}

func (s *Server) setCORS(w http.ResponseWriter, r *http.Request) {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return // non-browser client; no CORS headers needed
	}
	if !allowedOrigins[origin] && (s.allowOrigin == "" || s.allowOrigin != origin) {
		// A refused origin is the single hardest failure to diagnose from the
		// client side: the browser reports only "Load failed" and never says
		// which origin was rejected. Say it here.
		log.Printf("cors: refused origin %q (allowed: %s)", origin, allowedOriginList())
		return
	}
	if allowedOrigins[origin] || (s.allowOrigin != "" && s.allowOrigin == origin) {
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Vary", "Origin")
		// X-Ducklab-Client must be listed: the engine REQUIRES it for version
		// skew detection, so omitting it here made every browser request fail
		// preflight against the engine's own contract.
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Last-Event-ID, X-Ducklab-Client")
		// Derived from the routes table: a literal list omitted PATCH, so the
		// desktop's only PATCH (project config edits) failed preflight and the
		// client read the thrown fetch as an engine restart (B-399).
		w.Header().Set("Access-Control-Allow-Methods", allowedMethodList())
		w.Header().Set("Access-Control-Expose-Headers", "X-Ducklab-Unknown-Route")
	}
}

func (s *Server) handleSkillList(w http.ResponseWriter, r *http.Request) {
	items, err := s.svc.SkillList(r.PathValue("id"))
	if err != nil {
		s.error(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	s.json(w, http.StatusOK, map[string]interface{}{"items": items})
}

func (s *Server) handleSkillGet(w http.ResponseWriter, r *http.Request) {
	sk, problems, err := s.svc.SkillGet(r.PathValue("id"), r.PathValue("name"))
	if err != nil {
		s.error(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	// raw is the whole SKILL.md, frontmatter included: the desktop editor
	// edits the file, not a projection of it. dir is where it lives, so a
	// person can find it on disk.
	raw, _ := os.ReadFile(filepath.Join(sk.Dir, "SKILL.md"))
	s.json(w, http.StatusOK, map[string]interface{}{
		"name": sk.Name, "description": sk.Description, "version": sk.Version,
		"scope": sk.Scope, "entry": sk.Entry, "body": sk.Body,
		"args": sk.Args, "problems": problems,
		"raw": string(raw), "dir": sk.Dir,
	})
}

func (s *Server) handleSkillSave(w http.ResponseWriter, r *http.Request) {
	var req skillSaveRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	problems, err := s.svc.SkillSave(r.PathValue("id"), r.PathValue("name"), req.Content)
	if err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, map[string]interface{}{"problems": problems})
}

func (s *Server) handleSkillDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.SkillDelete(r.PathValue("id"), r.PathValue("name")); err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, map[string]interface{}{"deleted": true})
}

func (s *Server) handleSkillNew(w http.ResponseWriter, r *http.Request) {
	var req skillNewRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	dir, err := s.svc.SkillNew(r.PathValue("id"), req.Name, req.Runnable)
	if err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, map[string]interface{}{"dir": dir})
}

func (s *Server) handleSkillRun(w http.ResponseWriter, r *http.Request) {
	var req skillRunRequest
	// An empty body is a skill with no arguments, not a malformed request.
	if r.ContentLength > 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			s.error(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
	}
	// Two different failures, kept apart. A skill that ran and exited non-zero
	// is an answer and carries its output; a project that could not be opened
	// is an error and carries a message. Collapsing them reported "the skill
	// failed" with nothing in it, for a skill that had never run.
	out, failed, err := s.svc.SkillRun(r.Context(), r.PathValue("id"), r.PathValue("name"), req.Args)
	if err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, map[string]interface{}{"output": out, "failed": failed})
}

func (s *Server) handleBenchStart(w http.ResponseWriter, r *http.Request) {
	var req benchRequest
	if r.ContentLength > 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			s.error(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
	}
	out, err := s.svc.BenchStart(service.BenchOptions{
		Suite: req.Suite, Ducklings: req.Ducklings, Modes: req.Modes, Keep: req.Keep,
	})
	if err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, out)
}

func (s *Server) handleBench(w http.ResponseWriter, r *http.Request) {
	var req benchRequest
	if r.ContentLength > 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			s.error(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
	}
	res, path, err := s.svc.BenchRun(r.Context(), service.BenchOptions{
		Suite: req.Suite, Ducklings: req.Ducklings, Modes: req.Modes, Keep: req.Keep,
	})
	if err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	// Rendered by the engine, like the report table: the CLI may not import
	// bench either (AC-16), and one renderer cannot drift from another.
	s.json(w, http.StatusOK, map[string]interface{}{
		"result": res, "path": path, "rendered": bench.Render(*res),
	})
}

func (s *Server) handleBenchList(w http.ResponseWriter, r *http.Request) {
	items, err := s.svc.BenchList()
	if err != nil {
		s.error(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	s.json(w, http.StatusOK, map[string]interface{}{"items": items})
}

func (s *Server) handleBenchGet(w http.ResponseWriter, r *http.Request) {
	res, err := s.svc.BenchGet(r.PathValue("suite"), r.PathValue("stamp"))
	if err != nil {
		s.error(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	s.json(w, http.StatusOK, map[string]interface{}{
		"result": res, "rendered": bench.Render(*res),
	})
}

func (s *Server) handleProviderList(w http.ResponseWriter, r *http.Request) {
	items := s.svc.ProviderList()
	// Provider headers can carry a static credential. A per-agent token
	// reads which headers are set, never their values (B-550).
	// A fresh map: the view shares the engine's own, and masking that in
	// place blanked the real header for every later call.
	if requestIdentity(r) != nil {
		for i := range items {
			if len(items[i].Headers) == 0 {
				continue
			}
			masked := make(map[string]string, len(items[i].Headers))
			for k := range items[i].Headers {
				masked[k] = "(set)"
			}
			items[i].Headers = masked
		}
	}
	s.json(w, http.StatusOK, map[string]interface{}{"items": items})
}

func (s *Server) handleEngineDefaults(w http.ResponseWriter, r *http.Request) {
	s.json(w, http.StatusOK, s.svc.EngineDefaults())
}

func (s *Server) handleEngineDefaultsSet(w http.ResponseWriter, r *http.Request) {
	var view service.EngineDefaultsView
	if err := json.NewDecoder(r.Body).Decode(&view); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if err := s.svc.EngineDefaultsSet(view); err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, s.svc.EngineDefaults())
}

func (s *Server) handleDiagnosticDefaults(w http.ResponseWriter, r *http.Request) {
	s.json(w, http.StatusOK, s.svc.DiagnosticDefaults(r.Context()))
}

func (s *Server) handleDiagnosticDefaultsSet(w http.ResponseWriter, r *http.Request) {
	var view service.DiagnosticDefaultsView
	if err := json.NewDecoder(r.Body).Decode(&view); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if err := s.svc.DiagnosticDefaultsSet(r.Context(), view); err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, s.svc.DiagnosticDefaults(r.Context()))
}

func (s *Server) handleBudgetDefaults(w http.ResponseWriter, r *http.Request) {
	s.json(w, http.StatusOK, s.svc.BudgetDefaults())
}

func (s *Server) handleBudgetDefaultsSet(w http.ResponseWriter, r *http.Request) {
	// The defaults are every later run's caps: raising them is a lift by
	// another name (review of B-541).
	if !s.requireHuman(w, r, "changing the budget defaults") {
		return
	}
	var update service.BudgetUpdate
	if err := json.NewDecoder(r.Body).Decode(&update); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	saved, err := s.svc.BudgetUpdateSet(update)
	if err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	// The saved values back, so a client never shows a number the engine did
	// not accept.
	s.json(w, http.StatusOK, saved)
}

func (s *Server) handleModeDefaults(w http.ResponseWriter, r *http.Request) {
	s.json(w, http.StatusOK, s.svc.ModeDefaults())
}

func (s *Server) handleProjectInstall(w http.ResponseWriter, r *http.Request) {
	res, err := s.svc.ProjectInstall(r.Context(), r.PathValue("id"))
	if err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, res)
}

func (s *Server) handleCandidateCriteria(w http.ResponseWriter, r *http.Request) {
	s.json(w, http.StatusOK, s.svc.CandidateCriteria())
}

func (s *Server) handleCandidateCriteriaSet(w http.ResponseWriter, r *http.Request) {
	var body candidateCriteriaRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if err := s.svc.CandidateCriteriaSet(body.Criteria); err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, s.svc.CandidateCriteria())
}

func (s *Server) handleModeDefaultsSet(w http.ResponseWriter, r *http.Request) {
	var view service.ModeDefaultsView
	if err := json.NewDecoder(r.Body).Decode(&view); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if err := s.svc.ModeDefaultsSet(view); err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, s.svc.ModeDefaults())
}

func (s *Server) handleProviderSet(w http.ResponseWriter, r *http.Request) {
	var view service.ProviderView
	if err := json.NewDecoder(r.Body).Decode(&view); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if err := s.svc.ProviderSet(r.PathValue("id"), view); err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, map[string]interface{}{"items": s.svc.ProviderList()})
}

func (s *Server) handleProviderModelEndpoints(w http.ResponseWriter, r *http.Request) {
	model := strings.TrimSpace(r.URL.Query().Get("model"))
	if model == "" {
		s.error(w, http.StatusBadRequest, "invalid_request", "model is required")
		return
	}
	items, err := s.svc.ProviderModelEndpoints(r.Context(), r.PathValue("id"), model)
	if err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, map[string]interface{}{"items": items})
}

func (s *Server) handleProviderModels(w http.ResponseWriter, r *http.Request) {
	items, err := s.svc.ProviderModels(r.Context(), r.PathValue("id"))
	if err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, map[string]interface{}{"items": items})
}

func (s *Server) handleProviderRemove(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.ProviderRemove(r.PathValue("id")); err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, map[string]interface{}{"items": s.svc.ProviderList()})
}

func (s *Server) handleScorecards(w http.ResponseWriter, r *http.Request) {
	items, err := s.svc.Scorecards(r.Context())
	if err != nil {
		s.error(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	s.json(w, http.StatusOK, map[string]interface{}{"items": items, "total": len(items)})
}

func (s *Server) handleDucklingSet(w http.ResponseWriter, r *http.Request) {
	var update map[string]interface{}
	if err := json.NewDecoder(r.Body).Decode(&update); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	declared, _ := update["actor"].(string)
	if update == nil {
		update = map[string]interface{}{}
	}
	update["actor"] = s.actor(r, declared)
	if err := s.svc.DucklingUpdate(r.PathValue("id"), update); err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	list, err := s.svc.DucklingList(r.Context())
	if err != nil {
		s.error(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	s.json(w, http.StatusOK, map[string]interface{}{"items": list})
}

func (s *Server) handleDucklingRemove(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.DucklingRemove(r.PathValue("id")); err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	list, err := s.svc.DucklingList(r.Context())
	if err != nil {
		s.error(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	s.json(w, http.StatusOK, map[string]interface{}{"items": list})
}

func (s *Server) handleTestStart(w http.ResponseWriter, r *http.Request) {
	var req service.TestFirstRequest
	if r.ContentLength > 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			s.error(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
	}
	if s.refuseAgentCaps(w, r, nil, req.AgentTurns) {
		return
	}
	run, err := s.svc.TestStart(r.Context(), r.PathValue("id"), req)
	if err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, run)
}

func (s *Server) handleTestRetire(w http.ResponseWriter, r *http.Request) {
	run, err := s.svc.TestRetire(r.Context(), r.PathValue("id"), r.PathValue("task"))
	if err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, run)
}

func (s *Server) handleAppStatus(w http.ResponseWriter, r *http.Request) {
	st, err := s.svc.AppStatus(r.Context(), r.PathValue("id"))
	if err != nil {
		s.error(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	s.json(w, http.StatusOK, st)
}

func (s *Server) handleAppStart(w http.ResponseWriter, r *http.Request) {
	st, err := s.svc.AppStart(r.Context(), r.PathValue("id"))
	if err != nil {
		s.error(w, http.StatusConflict, "conflict", err.Error())
		return
	}
	s.json(w, http.StatusOK, st)
}

func (s *Server) handleRunAppStart(w http.ResponseWriter, r *http.Request) {
	st, err := s.svc.RunAppStart(r.Context(), r.PathValue("id"))
	if err != nil {
		s.error(w, http.StatusConflict, "conflict", err.Error())
		return
	}
	s.json(w, http.StatusOK, st)
}

func (s *Server) handleAppStop(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.AppStop(r.Context(), r.PathValue("id")); err != nil {
		s.error(w, http.StatusConflict, "conflict", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleGateRun(w http.ResponseWriter, r *http.Request) {
	res, err := s.svc.GateRun(r.Context(), r.PathValue("id"))
	if err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, res)
}

func (s *Server) handleProjectGate(w http.ResponseWriter, r *http.Request) {
	st, err := s.svc.ProjectGate(r.Context(), r.PathValue("id"))
	if err != nil {
		s.error(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	s.json(w, http.StatusOK, st)
}

func (s *Server) handleProjectGateAdopt(w http.ResponseWriter, r *http.Request) {
	var body service.GateAdoptRequest
	// An empty body is a person's click from the desktop.
	_ = json.NewDecoder(r.Body).Decode(&body)
	st, err := s.svc.ProjectGateAdopt(r.Context(), r.PathValue("id"), s.actor(r, body.Actor))
	if err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, st)
}

func (s *Server) handleRunPrototype(w http.ResponseWriter, r *http.Request) {
	p, err := s.svc.RunPrototype(r.PathValue("id"))
	if err != nil {
		s.error(w, http.StatusBadRequest, "prototype_error", err.Error())
		return
	}
	s.json(w, http.StatusOK, p)
}

func (s *Server) handleRunBrief(w http.ResponseWriter, r *http.Request) {
	// Absent for most runs, which is not an error: only a seeded stage has one.
	brief, _ := s.svc.RunBrief(r.Context(), r.PathValue("id"))
	s.json(w, http.StatusOK, map[string]interface{}{"brief": brief})
}

func (s *Server) handleRunCapture(w http.ResponseWriter, r *http.Request) {
	data, err := s.svc.RunCapture(r.Context(), r.PathValue("id"), r.PathValue("name"))
	if err != nil {
		s.error(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (s *Server) handleRunDiff(w http.ResponseWriter, r *http.Request) {
	diff, err := s.svc.RunDiff(r.Context(), r.PathValue("id"))
	if err != nil {
		s.error(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	// tests.patch exists only for a flagged run, so its absence is the normal
	// case and not an error.
	tests, _ := s.svc.RunTestHunks(r.Context(), r.PathValue("id"))
	warning := ""
	if tests != "" {
		warning = verify.TamperMessage
	}
	s.json(w, http.StatusOK, map[string]interface{}{"diff": diff, "tests": tests, "warning": warning})
}

func (s *Server) handleRunCandidates(w http.ResponseWriter, r *http.Request) {
	cands, err := s.svc.RunCandidates(r.Context(), r.PathValue("id"))
	if err != nil {
		s.error(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	s.json(w, http.StatusOK, map[string]interface{}{"items": cands, "total": len(cands)})
}

func (s *Server) handleRunVerify(w http.ResponseWriter, r *http.Request) {
	tail := 500
	if v := r.URL.Query().Get("tail"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			tail = n
		}
	}
	out, err := s.svc.RunVerify(r.Context(), r.PathValue("id"), tail)
	if err != nil {
		s.error(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	s.json(w, http.StatusOK, map[string]interface{}{"output": out})
}

func (s *Server) handleRunTranscript(w http.ResponseWriter, r *http.Request) {
	out, err := s.svc.RunTranscript(r.Context(), r.PathValue("id"))
	if err != nil {
		s.error(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	s.json(w, http.StatusOK, map[string]interface{}{"markdown": out})
}

func (s *Server) handleRunLLM(w http.ResponseWriter, r *http.Request) {
	fromSeq := 0
	if v := r.URL.Query().Get("from_seq"); v != "" {
		fmt.Sscanf(v, "%d", &fromSeq)
	}
	calls, err := s.svc.RunLLMCalls(r.Context(), r.PathValue("id"), fromSeq)
	if err != nil {
		s.error(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	s.json(w, http.StatusOK, map[string]interface{}{"items": calls, "total": len(calls)})
}

func (s *Server) handleProjectRecover(w http.ResponseWriter, r *http.Request) {
	var req recoveryRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	sha, err := s.svc.ProjectRecover(r.Context(), r.PathValue("id"), r.PathValue("action"), req.CommitSHA, req.Requester)
	if err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, recoveryResponse{CommitSHA: sha})
}

func (s *Server) handleProjectStatus(w http.ResponseWriter, r *http.Request) {
	st, err := s.svc.ProjectStatus(r.Context(), r.PathValue("id"))
	if err != nil {
		s.error(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	s.json(w, http.StatusOK, st)
}

func (s *Server) handleGlobalRosterGet(w http.ResponseWriter, r *http.Request) {
	view, err := s.svc.GlobalRosterGet(r.Context(), r.URL.Query().Get("mode"))
	if err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, view)
}
func (s *Server) handleGlobalRosterSet(w http.ResponseWriter, r *http.Request) {
	var body rosterSetRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		s.error(w, 400, "bad_request", err.Error())
		return
	}
	ids := body.Ducklings
	if len(ids) == 0 && body.Duckling != "" {
		ids = []string{body.Duckling}
	}
	view, err := s.svc.GlobalRosterSet(r.Context(), body.Mode, body.Role, ids)
	if err != nil {
		s.error(w, 400, "bad_request", err.Error())
		return
	}
	s.json(w, 200, view)
}

func (s *Server) handleRosterGet(w http.ResponseWriter, r *http.Request) {
	view, err := s.svc.RosterGet(r.Context(), r.PathValue("id"), r.URL.Query().Get("mode"))
	if err != nil {
		s.error(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	s.json(w, http.StatusOK, view)
}

func (s *Server) handleRosterSet(w http.ResponseWriter, r *http.Request) {
	var body rosterSetRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	ids := body.Ducklings
	if len(ids) == 0 && body.Duckling != "" {
		ids = []string{body.Duckling}
	}
	view, err := s.svc.RosterSetManyMode(r.Context(), r.PathValue("id"), requestMode(r, body.Mode), body.Role, ids)
	if err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, view)
}

// handleRosterUnpin is an MCP/service route; desktop roster UI remains out of scope.
func (s *Server) handleRosterUnpin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Mode string `json:"mode"`
		Role string `json:"role"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	view, err := s.svc.RosterUnpin(r.Context(), r.PathValue("id"), requestMode(r, body.Mode), body.Role)
	if err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, view)
}

func (s *Server) handleRosterSuggest(w http.ResponseWriter, r *http.Request) {
	sugg, err := s.svc.RosterSuggest(r.Context(), r.PathValue("id"))
	if err != nil {
		s.error(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	s.json(w, http.StatusOK, map[string]interface{}{"items": sugg, "total": len(sugg)})
}

func (s *Server) handleRosterApply(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	sugg, err := s.svc.RosterSuggest(r.Context(), id)
	if err != nil {
		s.error(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	view, err := s.svc.RosterApply(r.Context(), id, sugg)
	if err != nil {
		s.error(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	s.json(w, http.StatusOK, view)
}

func (s *Server) handleDucklingProbe(w http.ResponseWriter, r *http.Request) {
	caps, err := s.svc.DucklingProbeForce(r.Context(), r.PathValue("id"))
	if err != nil {
		s.error(w, http.StatusFailedDependency, "provider", err.Error())
		return
	}
	s.json(w, http.StatusOK, caps)
}

func (s *Server) handleReport(w http.ResponseWriter, r *http.Request) {
	opts := report.Options{By: r.URL.Query().Get("by")}
	if since := r.URL.Query().Get("since"); since != "" {
		if d, err := parseSince(since); err == nil {
			opts.Since = time.Now().Add(-d)
		}
	}
	rep, err := s.svc.Report(r.Context(), r.PathValue("id"), opts)
	if err != nil {
		s.error(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	// The table travels rendered. The CLI may not import report (AC-16), so it
	// grew a second renderer that drifted — it lost the avg_wall column, the
	// underscored token counts and the estimated marker, and nothing noticed
	// because both sides passed their own tests. One renderer, one table.
	s.json(w, http.StatusOK, map[string]interface{}{
		"by": rep.By, "baseline": rep.Baseline, "rows": rep.Rows,
		"deltas": rep.Deltas, "resolved": rep.Resolved,
		"rendered": report.Render(rep),
	})
}

func (s *Server) handleFlowReport(w http.ResponseWriter, r *http.Request) {
	flow, err := s.svc.FlowReport(r.Context(), r.PathValue("id"))
	if errors.Is(err, service.ErrUnknownProject) {
		s.error(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	if err != nil {
		// A run list or bug store that failed to read is not a missing
		// project (review of B-556).
		s.error(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	s.json(w, http.StatusOK, renderedResponse{Rendered: report.RenderFlow(flow)})
}

// parseSince accepts "30d", "12h", "90m".
func parseSince(v string) (time.Duration, error) {
	if strings.HasSuffix(v, "d") {
		n, err := strconv.Atoi(strings.TrimSuffix(v, "d"))
		if err != nil {
			return 0, err
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	return time.ParseDuration(v)
}

func (s *Server) handleRunAnswer(w http.ResponseWriter, r *http.Request) {
	var body struct {
		QuestionID string   `json:"question_id"`
		Answer     string   `json:"answer"`
		WidenLane  []string `json:"widen_lane"`
		// Actor names the decider when it is not a person: an MCP operator
		// sends "mcp:<client>". Empty means human.
		Actor string `json:"actor"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	var err error
	if len(body.WidenLane) > 0 {
		err = s.svc.RunAnswerWithLaneAs(r.Context(), r.PathValue("id"), body.QuestionID, body.Answer, body.WidenLane, s.actor(r, body.Actor))
	} else {
		err = s.svc.RunAnswerAs(r.Context(), r.PathValue("id"), body.QuestionID, body.Answer, s.actor(r, body.Actor))
	}
	if err != nil {
		s.error(w, http.StatusConflict, "conflict", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// resumeRequest is the optional resume body. No body resumes as it always
// did; a note rides the run's next turns beside its launch note (B-493).
type resumeRequest struct {
	Note string `json:"note,omitempty"`
	// Reason explains the decision and is recorded as a "decision" event;
	// the run never reads it (B-524). Words for the run go in note.
	Reason string `json:"reason,omitempty"`
	// Actor names the speaker when it is not a person: "mcp:<client>".
	Actor string `json:"actor,omitempty"`
}

func (s *Server) handleRunResume(w http.ResponseWriter, r *http.Request) {
	var req resumeRequest
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			s.error(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
	}
	run, err := s.svc.RunResumeDecided(r.Context(), r.PathValue("id"), req.Note, req.Reason, s.actor(r, req.Actor))
	if err != nil {
		s.error(w, http.StatusConflict, "conflict", err.Error())
		return
	}
	s.json(w, http.StatusAccepted, run)
}

// bugItems is the filed-findings response shape.
type bugItems struct {
	Items []bug.Bug `json:"items"`
}

func (s *Server) handleRunFileFindings(w http.ResponseWriter, r *http.Request) {
	bugs, err := s.svc.RunFileFindings(r.Context(), r.PathValue("id"))
	if err != nil {
		s.error(w, http.StatusConflict, "conflict", err.Error())
		return
	}
	s.json(w, http.StatusOK, bugItems{Items: bugs})
}

// attachRequest carries one bug attachment, base64-encoded.
type attachRequest struct {
	Filename string `json:"filename"`
	Data     string `json:"data"`
}

func (s *Server) handleBugAttach(w http.ResponseWriter, r *http.Request) {
	var req attachRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 12<<20)).Decode(&req); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	data, err := base64.StdEncoding.DecodeString(req.Data)
	if err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", "data must be base64: "+err.Error())
		return
	}
	items, err := s.svc.BugAttach(r.Context(), r.PathValue("id"), r.PathValue("bug"), req.Filename, data)
	if err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, map[string]interface{}{"items": items})
}

func (s *Server) handleBugAttachment(w http.ResponseWriter, r *http.Request) {
	p, err := s.svc.BugAttachmentPath(r.Context(), r.PathValue("id"), r.PathValue("bug"), r.PathValue("name"))
	if err != nil {
		s.error(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	http.ServeFile(w, r, p)
}

type chatSendRequest struct {
	Message string   `json:"message"`
	Images  []string `json:"images,omitempty"`
	// Duckling, when it differs from the chat's consultant, switches the
	// consultant first; this message and its images go to the new one (B-513).
	Duckling string `json:"duckling,omitempty"`
}

// chatSwitchRequest names the duckling a paused chat continues with.
type chatSwitchRequest struct {
	Duckling string `json:"duckling"`
	// Actor names who switched when it is not a person: "mcp:<client>".
	// Empty means human.
	Actor string `json:"actor,omitempty"`
}

func (s *Server) handleChatSwitch(w http.ResponseWriter, r *http.Request) {
	var req chatSwitchRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	run, err := s.svc.ChatSwitch(r.Context(), r.PathValue("id"), req.Duckling, s.actor(r, req.Actor))
	if err != nil {
		if strings.HasPrefix(err.Error(), "invalid_request:") {
			s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		} else {
			s.error(w, http.StatusConflict, "conflict", err.Error())
		}
		return
	}
	s.json(w, http.StatusOK, run)
}

func (s *Server) handleChatStart(w http.ResponseWriter, r *http.Request) {
	var req service.ChatStartRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	// Harness diagnostics read, and file bugs into, a second project the
	// token was never granted (review of B-550).
	if who := requestIdentity(r); who != nil &&
		(strings.Contains(req.DiagnosticScope, "harness") || req.BugTarget == "harness") {
		s.error(w, http.StatusForbidden, "agent_scope", fmt.Sprintf(
			"agent token %q reaches only project %q; a chat that reads or files into the harness project is the person's to open",
			who.Name, r.PathValue("id")))
		return
	}
	run, err := s.svc.ChatStart(r.Context(), r.PathValue("id"), req)
	if err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, run)
}

func (s *Server) handleChatEnd(w http.ResponseWriter, r *http.Request) {
	run, err := s.svc.ChatEnd(r.Context(), r.PathValue("id"))
	if err != nil {
		s.error(w, http.StatusConflict, "conflict", err.Error())
		return
	}
	s.json(w, http.StatusOK, run)
}

func (s *Server) handleChatSend(w http.ResponseWriter, r *http.Request) {
	var req chatSendRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	run, err := s.svc.ChatSendWith(r.Context(), r.PathValue("id"), req.Message, service.ChatSendOptions{Images: req.Images, Duckling: req.Duckling})
	if err != nil {
		if strings.HasPrefix(err.Error(), "invalid_request:") || err.Error() == "say something" {
			s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		} else {
			s.error(w, http.StatusConflict, "conflict", err.Error())
		}
		return
	}
	s.json(w, http.StatusOK, run)
}

// liftRequest names the one cap to remove.
type liftRequest struct {
	Kind string `json:"kind"`
	// Actor names the lifter when it is an agent: "mcp:<client>". The MCP
	// sent it and the engine dropped it, recording "by: human" for an
	// operator's lift (B-530 audit).
	Actor string `json:"actor,omitempty"`
}

func (s *Server) handleRunBudgetLift(w http.ResponseWriter, r *http.Request) {
	var req liftRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	run, err := s.svc.RunBudgetLiftAs(r.Context(), r.PathValue("id"), req.Kind, s.actor(r, req.Actor))
	if err != nil {
		s.error(w, http.StatusConflict, "conflict", err.Error())
		return
	}
	s.json(w, http.StatusOK, run)
}

// auth middleware checks the bearer token.
// bearerToken extracts the caller's token.
//
// EventSource cannot set request headers, so the SSE endpoint alone also
// accepts ?token=. Without this the desktop app's event stream can never
// authenticate — the browser simply has no way to send the header. The
// exception is deliberately narrow: every other endpoint is reached with
// fetch, which can set headers, and a token in a query string is more likely
// to end up in a log.
func bearerToken(r *http.Request) (string, bool) {
	if auth := r.Header.Get("Authorization"); auth != "" {
		parts := strings.SplitN(auth, " ", 2)
		if len(parts) != 2 || parts[0] != "Bearer" {
			return "", false
		}
		return parts[1], true
	}
	if r.URL.Path == "/v1/events" {
		if t := r.URL.Query().Get("token"); t != "" {
			return t, true
		}
	}
	return "", false
}

func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, ok := bearerToken(r)
		if !ok {
			s.error(w, http.StatusUnauthorized, "unauthorized", "missing or malformed credentials")
			return
		}
		cred, ok := s.credentialFor(token)
		var who *agenttoken.Identity
		if !ok && s.agentTokens != nil {
			who, ok = s.agentTokens.Lookup(token)
			cred = credAgent
		}
		if !ok {
			s.error(w, http.StatusUnauthorized, "unauthorized", "invalid token")
			return
		}
		if cred == credAgent && who == nil && s.agentTokens != nil && !s.agentTokens.LegacyEnabled() {
			s.error(w, http.StatusUnauthorized, "shared_agent_token_off",
				"the shared agent token (engine.json) is turned off; this agent needs its own token. "+
					"The person issues one in Settings → Agent access (or `ducklab token create`) and the agent "+
					"presents it through DUCKLAB_TOKEN")
			return
		}
		ctx := context.WithValue(r.Context(), credentialKey{}, cred)
		if who != nil {
			ctx = context.WithValue(ctx, identityKey{}, who)
		}
		r = r.WithContext(ctx)
		// Check version
		clientVersion := r.Header.Get("X-Ducklab-Client")
		if clientVersion != "" {
			// Tags carry a v; semver comparison does not. Trim BOTH sides:
			// a stamped "v0.5.0" once locked every client out with
			// "0" != "v0" — a letter, not a version, deciding compatibility.
			clientMajor := compatibilityMajor(clientVersion)
			serverMajor := compatibilityMajor(s.version)
			if clientMajor != serverMajor {
				s.error(w, http.StatusConflict, "version_skew", fmt.Sprintf("client major version %s != server major version %s", clientMajor, serverMajor))
				return
			}
		}
		next(w, r)
	}
}

// compatibilityMajor extracts a release major while treating development
// stamps as major zero. git describe may select a nearby experiment tag such
// as "neocapture-t006-freeze-..." instead of a vN.N.N release; comparing that
// whole tag with the browser fallback "0.4.0" locked the UI out even though
// both binaries came from the same checkout.
func compatibilityMajor(version string) string {
	major := strings.Split(strings.TrimPrefix(strings.TrimSpace(version), "v"), ".")[0]
	if major == "" {
		return "0"
	}
	for _, r := range major {
		if r < '0' || r > '9' {
			return "0"
		}
	}
	return major
}

func (s *Server) error(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]interface{}{
		"error": map[string]interface{}{
			"code":    code,
			"message": message,
		},
	})
}

func (s *Server) json(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	running, waiting, limit := s.svc.QueueStats()
	s.json(w, http.StatusOK, map[string]interface{}{
		"ok":         true,
		"version":    s.version,
		"provenance": s.provenance,
		// Explicit, not parsed out of the strings above: a -dirty binary is
		// serving code that may not match its own sha, and every consumer of
		// this endpoint (footer, doctor, a person with curl) deserves the
		// fact without knowing the stamp convention.
		"dirty": strings.HasSuffix(s.version, "-dirty") || strings.HasSuffix(s.provenance, "-dirty"),
		// The queue's live counters. The one time they were needed — a run
		// stuck in "queued" with nothing visibly running — they were
		// invisible, and the diagnosis ran through disk archaeology.
		"queue": map[string]int{"running": running, "waiting": waiting, "limit": limit},
	})
}

func (s *Server) handleEngine(w http.ResponseWriter, r *http.Request) {
	s.json(w, http.StatusOK, map[string]interface{}{
		"version":    s.version,
		"provenance": s.provenance,
	})
}

func (s *Server) handleShutdown(w http.ResponseWriter, r *http.Request) {
	s.json(w, http.StatusAccepted, map[string]string{"status": "shutting down"})
	if s.OnShutdown != nil {
		s.OnShutdown()
	}
}

func (s *Server) handleRestart(w http.ResponseWriter, r *http.Request) {
	var req restartRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if strings.TrimSpace(req.Requester) == "" {
		s.error(w, http.StatusBadRequest, "invalid_request", "restart requester is required")
		return
	}
	if err := s.svc.RequestRestart(r.Context(), req.Requester); err != nil {
		s.error(w, http.StatusConflict, "conflict", err.Error())
		return
	}
	s.json(w, http.StatusAccepted, map[string]string{"status": "restart requested"})
}

func (s *Server) handleProjectList(w http.ResponseWriter, r *http.Request) {
	projects, err := s.svc.ProjectList(r.Context())
	if err != nil {
		s.error(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	projects = visibleProjects(r, projects)
	s.json(w, http.StatusOK, map[string]interface{}{"items": projects, "total": len(projects)})
}

func (s *Server) handleProjectCreate(w http.ResponseWriter, r *http.Request) {
	var req service.InitRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	project, err := s.svc.ProjectInit(r.Context(), req)
	if err != nil {
		if errors.Is(err, service.ErrGitIdentityRequired) {
			s.error(w, http.StatusBadRequest, "git_identity_required", err.Error())
			return
		}
		s.error(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	s.json(w, http.StatusCreated, project)
}

// handleProjectPresets lists the kinds of project the start flow can set up.
func (s *Server) handleProjectPresets(w http.ResponseWriter, r *http.Request) {
	items := s.svc.ProjectPresets()
	s.json(w, http.StatusOK, map[string]interface{}{"items": items, "total": len(items)})
}

func (s *Server) handleProjectDefaults(w http.ResponseWriter, r *http.Request) {
	s.json(w, http.StatusOK, s.svc.ProjectDefaults())
}

func (s *Server) handleProjectDefaultsSet(w http.ResponseWriter, r *http.Request) {
	var view service.ProjectDefaultsView
	if err := json.NewDecoder(r.Body).Decode(&view); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if err := s.svc.ProjectDefaultsSet(view); err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, s.svc.ProjectDefaults())
}

// handleProjectStart creates a project from an idea and starts its intake
// (B-456). A missing git identity is a question for the person, not a 500.
func (s *Server) handleProjectStart(w http.ResponseWriter, r *http.Request) {
	var req service.ProjectStartRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	out, err := s.svc.ProjectStart(r.Context(), req)
	if err != nil {
		if errors.Is(err, service.ErrGitIdentityRequired) {
			s.error(w, http.StatusBadRequest, "git_identity_required", err.Error())
			return
		}
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	s.json(w, http.StatusCreated, out)
}

func (s *Server) remoteRequest(r *http.Request) (service.RemoteRequest, error) {
	var req service.RemoteRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		return req, err
	}
	req.Actor = s.actor(r, req.Actor)
	return req, nil
}
func (s *Server) handleProjectPull(w http.ResponseWriter, r *http.Request) {
	req, err := s.remoteRequest(r)
	if err == nil {
		var out *service.RemoteResult
		out, err = s.svc.Pull(r.Context(), r.PathValue("id"), req)
		if err == nil {
			s.json(w, http.StatusOK, out)
			return
		}
	}
	s.error(w, http.StatusBadRequest, "bad_request", err.Error())
}
func (s *Server) handleProjectPush(w http.ResponseWriter, r *http.Request) {
	req, err := s.remoteRequest(r)
	if err == nil {
		var out *service.RemoteResult
		out, err = s.svc.Push(r.Context(), r.PathValue("id"), req)
		if err == nil {
			s.json(w, http.StatusOK, out)
			return
		}
	}
	s.error(w, http.StatusBadRequest, "bad_request", err.Error())
}
func (s *Server) handleProjectPR(w http.ResponseWriter, r *http.Request) {
	req, err := s.remoteRequest(r)
	if err == nil {
		var out *service.RemoteResult
		out, err = s.svc.PR(r.Context(), r.PathValue("id"), req)
		if err == nil {
			s.json(w, http.StatusOK, out)
			return
		}
	}
	s.error(w, http.StatusBadRequest, "bad_request", err.Error())
}

func (s *Server) handleProjectUpdate(w http.ResponseWriter, r *http.Request) {
	var keys map[string]string
	if err := json.NewDecoder(r.Body).Decode(&keys); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	source := keys["_source"]
	delete(keys, "_source")
	// The receipt names who changed the config: the credential's actor, not
	// the person whenever a source is named.
	project, err := s.svc.ProjectUpdateBy(r.Context(), r.PathValue("id"), keys, source, s.actor(r, ""))
	if err != nil {
		// An unknown or mistyped key is the caller's mistake, not a server
		// fault, and it must say which key.
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, project)
}

func (s *Server) handleBugAdd(w http.ResponseWriter, r *http.Request) {
	var req service.BugRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	// Who filed it is the credential's to say, like every other actor
	// (B-530): an agent's declared reporter may narrow, never claim the
	// person, and a per-agent token is recorded under its own name (B-550).
	req.Reporter = s.actor(r, req.Reporter)
	b, err := s.svc.BugAdd(r.Context(), r.PathValue("id"), req)
	if err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, b)
}

func (s *Server) handleBugList(w http.ResponseWriter, r *http.Request) {
	bugs, err := s.svc.BugList(r.Context(), r.PathValue("id"), r.URL.Query().Get("open") == "true")
	if err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if r.URL.Query().Get("summary") == "true" {
		for i := range bugs {
			bugs[i].Body = ""
			bugs[i].History = nil
			bugs[i].Attachments = nil
		}
	}
	s.json(w, http.StatusOK, map[string]interface{}{"items": bugs, "total": len(bugs)})
}

func (s *Server) handleBugGet(w http.ResponseWriter, r *http.Request) {
	bugs, err := s.svc.BugList(r.Context(), r.PathValue("id"), false)
	if err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	for _, b := range bugs {
		if b.ID == r.PathValue("bug") {
			s.json(w, http.StatusOK, b)
			return
		}
	}
	s.error(w, http.StatusNotFound, "not_found", "bug not found")
}

func (s *Server) handleBugEdit(w http.ResponseWriter, r *http.Request) {
	var req service.BugEditRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	b, err := s.svc.BugEdit(r.Context(), r.PathValue("id"), r.PathValue("bug"), req)
	if err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, b)
}

func (s *Server) handleTaskBodyUpdate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Body string `json:"body"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	task, err := s.svc.TaskBodyUpdate(r.Context(), r.PathValue("id"), r.PathValue("task"), req.Body)
	if err != nil {
		status := http.StatusBadRequest
		code := "invalid_request"
		if strings.Contains(err.Error(), "no task ") {
			status, code = http.StatusNotFound, "not_found"
		}
		s.error(w, status, code, err.Error())
		return
	}
	s.json(w, http.StatusOK, task)
}

func (s *Server) handleTaskRemove(w http.ResponseWriter, r *http.Request) {
	out, err := s.svc.TaskRemove(r.Context(), r.PathValue("id"), r.PathValue("task"))
	if err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, out)
}

func (s *Server) handleTaskLand(w http.ResponseWriter, r *http.Request) {
	var req service.TaskLandRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	req.Actor = s.actor(r, req.Actor)
	run, err := s.svc.TaskLand(r.Context(), r.PathValue("id"), r.PathValue("task"), req)
	if err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	s.json(w, http.StatusCreated, run)
}

func (s *Server) handleArtifactDiscard(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.ArtifactDiscard(r.Context(), r.PathValue("id"), r.PathValue("kind")); err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, map[string]interface{}{"discarded": r.PathValue("kind")})
}

func (s *Server) handleBugTriage(w http.ResponseWriter, r *http.Request) {
	// The body is optional: empty triages the whole inbox, {bug_id} one bug,
	// {bug_ids, ducklings, relaunch_of} relaunches a triage with another
	// triager (B-522). The seat picks were sent by MCP and dropped here.
	var req service.BugTriageRequest
	_ = json.NewDecoder(r.Body).Decode(&req)
	run, err := s.svc.BugTriageWith(r.Context(), r.PathValue("id"), req)
	if err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, run)
}

func (s *Server) handleBugPromote(w http.ResponseWriter, r *http.Request) {
	// The actor comes from the credential (B-530): the body may name the
	// agent ("mcp:<client>"), and the person's silence is "human". It used
	// to be self-declared here, and the empty actor an agent sent with the
	// token it read from engine.json was recorded as the person.
	var req struct {
		Actor string `json:"actor"`
		Note  string `json:"note"`
	}
	if r.Body != nil {
		json.NewDecoder(r.Body).Decode(&req)
	}
	out, err := s.svc.BugPromoteWithNote(r.Context(), r.PathValue("id"), r.PathValue("bug"), s.actor(r, req.Actor), req.Note)
	if err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, out)
}

func (s *Server) handleBugMove(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Status string `json:"status"`
		Actor  string `json:"actor"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	b, err := s.svc.BugMove(r.Context(), r.PathValue("id"), r.PathValue("bug"), req.Status, s.actor(r, req.Actor))
	if err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, b)
}

func (s *Server) handleReviewList(w http.ResponseWriter, r *http.Request) {
	items, err := s.svc.ReviewList(r.Context(), r.PathValue("id"))
	if err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, map[string]interface{}{"items": items, "total": len(items)})
}

func (s *Server) handleReviewGet(w http.ResponseWriter, r *http.Request) {
	md, err := s.svc.ReviewGet(r.Context(), r.PathValue("id"), r.PathValue("task"))
	if err != nil {
		s.error(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	s.json(w, http.StatusOK, map[string]interface{}{"markdown": md})
}

func (s *Server) handleReleaseList(w http.ResponseWriter, r *http.Request) {
	items, err := s.svc.ReleaseList(r.Context(), r.PathValue("id"))
	if err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, map[string]interface{}{"items": items, "total": len(items)})
}

func (s *Server) handleReleaseGet(w http.ResponseWriter, r *http.Request) {
	md, err := s.svc.ReleaseGet(r.Context(), r.PathValue("id"), r.PathValue("version"))
	if err != nil {
		s.error(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	s.json(w, http.StatusOK, map[string]interface{}{"markdown": md})
}

func (s *Server) handleReleasePlan(w http.ResponseWriter, r *http.Request) {
	var req service.ReleaseRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	run, err := s.svc.ReleasePlan(r.Context(), r.PathValue("id"), req)
	if err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, run)
}

func (s *Server) handleReleaseCut(w http.ResponseWriter, r *http.Request) {
	out, err := s.svc.ReleaseCut(r.Context(), r.PathValue("id"), r.PathValue("version"))
	if err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, out)
}

func (s *Server) handleAutopilotDefaults(w http.ResponseWriter, r *http.Request) {
	s.json(w, http.StatusOK, s.svc.AutopilotDefaults())
}

func (s *Server) handleAutopilotDefaultsSet(w http.ResponseWriter, r *http.Request) {
	var req service.AutopilotDefaultsView
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if err := s.svc.AutopilotDefaultsSet(req); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, s.svc.AutopilotDefaults())
}

func (s *Server) handleProjectAutonomyGet(w http.ResponseWriter, r *http.Request) {
	a, err := s.svc.ProjectAutonomy(r.PathValue("id"))
	if err != nil {
		s.error(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	s.json(w, http.StatusOK, map[string]interface{}{"autonomy": a})
}

func (s *Server) handleProjectAutonomySet(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Autonomy string `json:"autonomy"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if err := s.svc.ProjectAutonomySet(r.PathValue("id"), req.Autonomy); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, map[string]interface{}{"autonomy": req.Autonomy})
}

func (s *Server) handleAutopilotGet(w http.ResponseWriter, r *http.Request) {
	s.json(w, http.StatusOK, s.svc.AutopilotStatus(r.PathValue("id")))
}

func (s *Server) handleAutopilotSet(w http.ResponseWriter, r *http.Request) {
	var req struct {
		On       bool `json:"on"`
		MaxTasks int  `json:"max_tasks"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	st, err := s.svc.AutopilotSet(r.Context(), r.PathValue("id"), req.On, req.MaxTasks)
	if err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, st)
}

func (s *Server) handleReviewStart(w http.ResponseWriter, r *http.Request) {
	var req service.ReviewRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	run, err := s.svc.ReviewStart(r.Context(), r.PathValue("id"), req)
	if err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, run)
}

func (s *Server) handleProjectForget(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.ProjectForget(r.Context(), r.PathValue("id")); err != nil {
		s.error(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	// The id is free for the next project with that name; no token may
	// carry access over to it (B-550).
	if s.agentTokens != nil {
		if err := s.agentTokens.DropProject(r.PathValue("id")); err != nil {
			s.error(w, http.StatusInternalServerError, "internal", "project forgotten, but its agent grants were not removed: "+err.Error())
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleConfigDoctor(w http.ResponseWriter, r *http.Request) {
	findings, err := s.svc.ConfigDoctor(r.Context(), r.PathValue("id"))
	if err != nil {
		s.error(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	s.json(w, http.StatusOK, findings)
}

func (s *Server) handleConfigDiagnostics(w http.ResponseWriter, r *http.Request) {
	diagnostics, err := s.svc.ConfigDiagnostics(r.Context(), r.PathValue("id"))
	if err != nil {
		s.error(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	s.json(w, http.StatusOK, diagnostics)
}

func (s *Server) handleProjectGet(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	project, err := s.svc.ProjectGet(r.Context(), id)
	if err != nil {
		s.error(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	s.json(w, http.StatusOK, project)
}

func (s *Server) handleDucklingList(w http.ResponseWriter, r *http.Request) {
	ducklings, err := s.svc.DucklingList(r.Context())
	if err != nil {
		s.error(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	s.json(w, http.StatusOK, map[string]interface{}{"items": ducklings, "total": len(ducklings)})
}

func (s *Server) handleDucklingTest(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var body struct {
		Prompt string `json:"prompt"`
		Stream bool   `json:"stream"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	text, tokensIn, tokensOut, cost, err := s.svc.DucklingTest(r.Context(), id, body.Prompt, body.Stream)
	if err != nil {
		s.error(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	s.json(w, http.StatusOK, map[string]interface{}{
		"text":       text,
		"tokens_in":  tokensIn,
		"tokens_out": tokensOut,
		"cost_usd":   cost,
	})
}

func (s *Server) handleRunStart(w http.ResponseWriter, r *http.Request) {
	projectID := r.PathValue("id")
	var req service.RunRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if s.refuseAgentCaps(w, r, req.Budget, req.AgentTurns) {
		return
	}
	run, err := s.svc.RunStart(r.Context(), projectID, req)
	if err != nil {
		// A refused request is the caller's to fix, and its message is
		// written to be shown as-is (B-517).
		if errors.Is(err, service.ErrLaunchRefused) {
			s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
		s.error(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	s.json(w, http.StatusAccepted, run)
}

// unknownRunListParam names the first query key the run list does not filter
// by, or "".
func unknownRunListParam(q url.Values) string {
	for k := range q {
		if k != "project" && k != "status" && k != "limit" && k != "offset" {
			return k
		}
	}
	return ""
}

func runListPagination(q url.Values) (limit, offset int, err error) {
	if raw := q.Get("limit"); raw != "" {
		limit, err = strconv.Atoi(raw)
		if err != nil || limit < 0 {
			return 0, 0, fmt.Errorf("limit must be a non-negative integer")
		}
	}
	if raw := q.Get("offset"); raw != "" {
		offset, err = strconv.Atoi(raw)
		if err != nil || offset < 0 {
			return 0, 0, fmt.Errorf("offset must be a non-negative integer")
		}
	}
	return limit, offset, nil
}

func (s *Server) handleRunList(w http.ResponseWriter, r *http.Request) {
	// A mistyped filter must refuse, not silently widen. ?project_id= (the
	// wrong name) used to be ignored and the answer was every project's runs
	// — which a reader then took for one project's history. An answer to a
	// different question than the one asked is worse than an error.
	if bad := unknownRunListParam(r.URL.Query()); bad != "" {
		s.error(w, http.StatusBadRequest, "bad_request",
			fmt.Sprintf("unknown query parameter %q; this endpoint accepts project=, status=, limit=, and offset=", bad))
		return
	}
	query := r.URL.Query()
	projectID := query.Get("project")
	status := query.Get("status")
	if who := requestIdentity(r); who != nil && projectID != "" {
		if !s.agentMay(w, who, projectID, agenttoken.LevelRead) {
			return
		}
	}
	runs, err := s.svc.RunList(r.Context(), service.RunFilter{
		ProjectID: projectID,
		Status:    status,
	})
	if err != nil {
		s.error(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	runs = visibleRuns(r, runs)
	total := len(runs)
	// Pagination is applied after filtering so total remains honest for the
	// question asked. Invalid values are rejected rather than silently changing
	// the requested page.
	limit, offset, parseErr := runListPagination(query)
	if parseErr != nil {
		s.error(w, http.StatusBadRequest, "bad_request", parseErr.Error())
		return
	}
	if offset > len(runs) {
		offset = len(runs)
	}
	end := len(runs)
	if limit > 0 && offset+limit < end {
		end = offset + limit
	}
	runs = runs[offset:end]
	s.json(w, http.StatusOK, map[string]interface{}{"items": runs, "total": total})
}

func (s *Server) handleRunGet(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	detail, err := s.svc.RunGet(r.Context(), id)
	if err != nil {
		s.error(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	s.json(w, http.StatusOK, detail)
}

func (s *Server) handleRunAccept(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var body struct {
		Message                  string   `json:"message"`
		ResolveAdditiveConflicts bool     `json:"resolve_additive_conflicts"`
		HumanVerified            []int    `json:"human_verified"`
		LaneWidening             []string `json:"lane_widening"`
		// Actor names the decider when it is not a person: an MCP operator
		// sends "mcp:<client>". Empty means human. The record must never say
		// a human decided what a model decided.
		Actor string `json:"actor"`
	}
	raw, err := readDecisionBody(r, "accept")
	if err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	_ = json.Unmarshal(raw, &body)
	// B-529: the accept itself runs on the run's context; this only bounds
	// how long the request waits for it. Past acceptWait — or when the client
	// leaves first — the answer is in_progress and the outcome arrives as the
	// run's accept_settled event. The bound sits under every client's own
	// timeout (engineclt: 30 s), so a long gate replay answers in words
	// instead of a dropped connection that reads as a failure to retry.
	wait, cancel := context.WithTimeout(r.Context(), s.acceptWait)
	defer cancel()
	// The actor comes from the credential (B-530), never from the body alone.
	result, err := s.svc.RunAcceptAsWithOptions(wait, id, body.Message, s.actor(r, body.Actor), service.AcceptOptions{
		ResolveAdditiveConflicts: body.ResolveAdditiveConflicts,
		HumanVerified:            body.HumanVerified,
		LaneWidening:             body.LaneWidening,
	})
	if err != nil {
		s.error(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	s.json(w, http.StatusOK, result)
}

func (s *Server) handleRunReject(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var body rejectRequest
	raw, err := readDecisionBody(r, "reject")
	if err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	_ = json.Unmarshal(raw, &body)
	// Keep reject a discard. A detailed note on a document gate is commonly an
	// accidental use of that verb, though, so capture the stage before the
	// discard closes the run and return a receipt that names the revision door.
	var rejected *runlog.Run
	if strings.TrimSpace(body.Reason) != "" && body.Resolution == "" {
		if detail, err := s.svc.RunGet(r.Context(), id); err == nil {
			rejected = detail.Run
		}
	}
	if body.Resolution == "landed" {
		if err := s.svc.RunLand(r.Context(), id, body.CommitSHA, s.actor(r, body.Actor), body.Reason); err != nil {
			s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if body.Resolution != "" {
		s.error(w, http.StatusBadRequest, "invalid_request", fmt.Sprintf("unknown resolution %q", body.Resolution))
		return
	}
	if err := s.svc.RunRejectAs(r.Context(), id, body.Reason, s.actor(r, body.Actor)); err != nil {
		s.error(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	if receipt := documentRejectReceipt(rejected, body.Reason); receipt != nil {
		// A 204 is defined to have no body. This is deliberately 200: the
		// discard happened, and the receipt is the additional information.
		s.json(w, http.StatusOK, receipt)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// documentRejectReceipt warns only after an explicit document discard. It is
// intentionally a receipt, not a redirect or a changed rejection semantic.
func documentRejectReceipt(run *runlog.Run, reason string) map[string]string {
	if run == nil || strings.TrimSpace(reason) == "" {
		return nil
	}
	switch run.Stage {
	case "intake", "spec", "plan", "release":
		return map[string]string{
			"message": "draft discarded; a reason this detailed usually means request-changes — that door is request_changes",
			"action":  "request_changes",
		}
	default:
		return nil
	}
}

func (s *Server) handleRunLand(w http.ResponseWriter, r *http.Request) {
	var body landRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if err := s.svc.RunLand(r.Context(), r.PathValue("id"), body.CommitSHA, s.actor(r, ""), body.Note); err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleRunAbort(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	raw, err := readDecisionBody(r, "abort")
	if err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	var body abortRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			s.error(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
	}
	if err := s.svc.RunAbortAs(r.Context(), id, body.Reason, s.actor(r, body.Actor)); err != nil {
		s.error(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// replayBacklog sends the persisted events for a run before live events and
// returns the highest seq it delivered, so the live loop can skip duplicates.
//
// Replayed events are emitted in the same JSON shape as live bus events; a
// client must not have to parse two shapes for one logical event.
func (s *Server) replayBacklog(w http.ResponseWriter, flusher http.Flusher, runID string, fromSeq int) int {
	runDir := s.runDirFn(runID)
	if runDir == "" {
		return fromSeq
	}
	events, err := runlog.ReadEvents(runDir)
	if err != nil {
		return fromSeq
	}
	projectID := s.projectIDFn(runID)
	if s.hookDuringReplay != nil {
		s.hookDuringReplay()
	}
	last := fromSeq
	for _, e := range events {
		if e.Seq <= fromSeq {
			continue
		}
		ts, err := time.Parse(time.RFC3339Nano, e.TS)
		if err != nil {
			ts = time.Now()
		}
		data, err := json.Marshal(bus.Event{
			Type:      e.Type,
			RunID:     e.RunID,
			ProjectID: projectID,
			Seq:       e.Seq,
			TS:        ts,
			Data:      e.Data,
		})
		if err != nil {
			continue
		}
		fmt.Fprintf(w, "event: %s\n", e.Type)
		fmt.Fprintf(w, "id: %s:%d\n", e.RunID, e.Seq)
		fmt.Fprintf(w, "data: %s\n\n", data)
		last = e.Seq
	}
	flusher.Flush()
	return last
}

// handleEvents handles SSE.
// eventStreamParams are the query parameters /v1/events understands. Any
// other is refused: an unknown one was ignored, so a misspelt filter
// (?project_id=) silently streamed every project's events (B-537).
var eventStreamParams = map[string]bool{"project": true, "run": true, "from_seq": true, "token": true}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	for name := range r.URL.Query() {
		if !eventStreamParams[name] {
			s.error(w, http.StatusBadRequest, "bad_request",
				fmt.Sprintf("unknown event stream parameter %q; the stream takes project, run and from_seq", name))
			return
		}
	}
	projectID := r.URL.Query().Get("project")
	runID := r.URL.Query().Get("run")
	// A per-agent token hears only its projects (B-550). The all-projects
	// stream would need filtering per event; naming the project or run is
	// what every agent client already does.
	if who := requestIdentity(r); who != nil {
		if projectID == "" && runID == "" {
			s.error(w, http.StatusForbidden, "agent_scope", fmt.Sprintf(
				"agent token %q must name the project (?project=) or run (?run=) it listens to", who.Name))
			return
		}
		if projectID != "" && !s.agentMay(w, who, projectID, agenttoken.LevelRead) {
			return
		}
		if runID != "" {
			owner := s.projectIDFn(runID)
			if owner == "" {
				s.error(w, http.StatusNotFound, "not_found", fmt.Sprintf("run %s not found", runID))
				return
			}
			if !s.agentMay(w, who, owner, agenttoken.LevelRead) {
				return
			}
		}
	}
	fromSeq := 0
	if seq := r.URL.Query().Get("from_seq"); seq != "" {
		fmt.Sscanf(seq, "%d", &fromSeq)
	}

	// Last-Event-ID ("<runID>:<seq>") takes precedence over from_seq so a
	// reconnecting client resumes exactly where it was cut off — on the one
	// run the stream follows. It never chooses which runs the stream covers:
	// it used to set the run filter on a stream that had none, so a client
	// resuming the all-runs stream (every SSE client sends the header on
	// reconnect) was narrowed to the run its last event came from — usually
	// one long finished — and heard nothing but heartbeats from then on
	// (B-537). A seq is per run, so it means nothing to another run's stream
	// or to the all-runs stream; there the client resyncs from a snapshot.
	if lastID := r.Header.Get("Last-Event-ID"); lastID != "" && runID != "" {
		if i := strings.LastIndex(lastID, ":"); i >= 0 && lastID[:i] == runID {
			if n, err := strconv.Atoi(lastID[i+1:]); err == nil {
				fromSeq = n
			}
		}
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	s.setCORS(w, r)

	flusher, ok := w.(http.Flusher)
	if !ok {
		s.error(w, http.StatusInternalServerError, "internal", "streaming not supported")
		return
	}

	// Order matters and is the whole correctness argument here.
	//
	// Subscribing BEFORE replaying the backlog means an event emitted during
	// the replay lands in the subscriber buffer instead of being lost. The
	// reverse order leaves a window in which events vanish (07 §6: "backlog
	// then live, no gap and no duplicate"). Duplicates from that overlap are
	// then removed by seq, below.
	filter := func(e bus.Event) bool {
		if projectID != "" && e.ProjectID != projectID {
			return false
		}
		if runID != "" && e.RunID != runID {
			return false
		}
		return true
	}
	sub, unsub := s.bus.Subscribe(fmt.Sprintf("sse-%d", time.Now().UnixNano()), filter)
	defer unsub()

	replayedTo := fromSeq
	if runID != "" {
		replayedTo = s.replayBacklog(w, flusher, runID, fromSeq)
	}

	// Heartbeat ticker
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	// A stream outlives the request that opened it. A per-agent token's
	// access is asked again before every write, so a revoke or a narrowed
	// grant ends the stream instead of leaving it open for hours (B-550).
	runOwner := ""
	if runID != "" && requestIdentity(r) != nil {
		runOwner = s.projectIDFn(runID)
	}
	stillAllowed := func() bool {
		who := requestIdentity(r)
		if s.agentTokens == nil {
			return true
		}
		if who == nil {
			// The shared token's streams end when the person turns it off.
			return requestCredential(r) == credHuman || s.agentTokens.LegacyEnabled()
		}
		now, ok := s.agentTokens.Current(who)
		if !ok {
			return false
		}
		for _, p := range []string{projectID, runOwner} {
			if p == "" {
				continue
			}
			if _, ok := now.Level(p); !ok {
				return false
			}
		}
		return true
	}
	for {
		select {
		case <-ctx.Done():
			return
		case e, open := <-sub.Ch:
			if !open {
				// The bus dropped us for overflow. Ending the response is what
				// makes the client reconnect with Last-Event-ID; ranging over a
				// closed channel would spin instead.
				return
			}
			if !stillAllowed() {
				return
			}
			// Drop anything the backlog replay already delivered. Persisted
			// events carry a seq; token_delta and heartbeat do not and always
			// pass through.
			if e.Seq > 0 && e.RunID == runID && e.Seq <= replayedTo {
				continue
			}
			data, err := json.Marshal(e)
			if err != nil {
				continue
			}
			fmt.Fprintf(w, "event: %s\n", e.Type)
			if e.Seq > 0 {
				fmt.Fprintf(w, "id: %s:%d\n", e.RunID, e.Seq)
			}
			fmt.Fprintf(w, "data: %s\n\n", data)
			flusher.Flush()
		case <-heartbeat.C:
			if !stillAllowed() {
				return
			}
			fmt.Fprintf(w, "event: heartbeat\n")
			fmt.Fprintf(w, "data: {\"ts\":%q}\n\n", time.Now().UTC().Format(time.RFC3339))
			flusher.Flush()
		}
	}
}

type renderedResponse struct {
	Rendered string `json:"rendered"`
}

func (s *Server) handleTraceReport(w http.ResponseWriter, r *http.Request) {
	rendered, err := s.svc.TraceReport(r.Context(), r.PathValue("id"))
	if err != nil {
		s.error(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	s.json(w, http.StatusOK, renderedResponse{Rendered: rendered})
}

func (s *Server) handleTraceCheck(w http.ResponseWriter, r *http.Request) {
	res, err := s.svc.TraceCheck(r.Context(), r.PathValue("id"))
	if err != nil {
		s.error(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	s.json(w, http.StatusOK, res)
}

// handleOpenAPI serves the document the clients are generated from.
func (s *Server) handleOpenAPI(w http.ResponseWriter, r *http.Request) {
	s.json(w, http.StatusOK, BuildOpenAPI(s.version))
}

func (s *Server) handleStageStart(w http.ResponseWriter, r *http.Request) {
	var req service.StageRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && err.Error() != "EOF" {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	req.Stage = r.PathValue("stage")
	if s.refuseAgentCaps(w, r, nil, req.AgentTurns) {
		return
	}
	req.PathGuard = s.agentPathGuard(r, r.PathValue("id"))
	run, err := s.svc.StageStart(r.Context(), r.PathValue("id"), req)
	var scope *agentPathError
	if errors.As(err, &scope) {
		s.agentPathRefusal(w, err)
		return
	}
	if err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	s.json(w, http.StatusAccepted, run)
}

func (s *Server) handleArtifactGet(w http.ResponseWriter, r *http.Request) {
	got, err := s.svc.ArtifactGet(r.Context(), r.PathValue("id"), r.PathValue("kind"))
	if err != nil {
		s.error(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	s.json(w, http.StatusOK, got)
}

func (s *Server) handleArtifactLint(w http.ResponseWriter, r *http.Request) {
	var body service.ArtifactLintRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	got, err := s.svc.ArtifactLint(r.Context(), r.PathValue("id"), r.PathValue("kind"), body)
	if err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, got)
}

func (s *Server) handleArtifactPromote(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ApprovedBy string `json:"approved_by"`
	}
	json.NewDecoder(r.Body).Decode(&body)
	// approved_by is an actor like any other: the credential decides it (B-530).
	got, err := s.svc.ArtifactPromote(r.Context(), r.PathValue("id"), r.PathValue("kind"), s.actor(r, body.ApprovedBy))
	if err != nil {
		s.error(w, http.StatusConflict, "conflict", err.Error())
		return
	}
	s.json(w, http.StatusOK, got)
}

func (s *Server) handleTaskList(w http.ResponseWriter, r *http.Request) {
	tasks, err := s.svc.TaskList(r.Context(), r.PathValue("id"))
	if err != nil {
		s.error(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	if r.URL.Query().Get("summary") == "true" {
		for i := range tasks {
			tasks[i].Body = ""
		}
	}
	s.json(w, http.StatusOK, map[string]interface{}{"items": tasks, "total": len(tasks)})
}

func (s *Server) handleProjectNext(w http.ResponseWriter, r *http.Request) {
	steps, err := s.svc.ProjectNext(r.Context(), r.PathValue("id"))
	if err != nil {
		s.error(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	s.json(w, http.StatusOK, map[string]interface{}{"items": steps, "total": len(steps)})
}

// handleNextFor is the guide, localized: where one bug or task stands on its
// ladder and which door is next — the answer the record's own card should
// carry, instead of pointing the person at another view to find it.
func (s *Server) handleNextFor(w http.ResponseWriter, r *http.Request) {
	j, err := s.svc.NextFor(r.Context(), r.PathValue("id"), r.PathValue("ref"))
	if err != nil {
		s.error(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	s.json(w, http.StatusOK, j)
}

func (s *Server) handleTaskNext(w http.ResponseWriter, r *http.Request) {
	task, err := s.svc.TaskNext(r.Context(), r.PathValue("id"))
	if err != nil {
		s.error(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	if task == nil {
		s.json(w, http.StatusOK, map[string]interface{}{})
		return
	}
	s.json(w, http.StatusOK, task)
}

func (s *Server) handleTraceShow(w http.ResponseWriter, r *http.Request) {
	node, err := s.svc.TraceShow(r.Context(), r.PathValue("id"), r.PathValue("anyID"))
	if err != nil {
		s.error(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	s.json(w, http.StatusOK, node)
}

func (s *Server) handleRunReseat(w http.ResponseWriter, r *http.Request) {
	var req struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	run, err := s.svc.RunReseat(r.Context(), r.PathValue("id"), req.From, req.To)
	if err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, run)
}

// requestMode reads a roster write's mode from the query (?mode=, the CLI's
// habit) or the body ({"mode": …}, the desktop's). Reading only the query
// turned every pin made on a mode's board column into a mode-independent
// role pin — assign an implementer for Solo, and Pair, Split and Tournament
// changed with it.
func requestMode(r *http.Request, bodyMode string) string {
	if q := r.URL.Query().Get("mode"); q != "" {
		return q
	}
	return bodyMode
}

func (s *Server) handleVisualCheck(w http.ResponseWriter, r *http.Request) {
	view, err := s.svc.VisualCheck(r.Context(), r.PathValue("id"))
	if err != nil {
		s.error(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	s.json(w, http.StatusOK, view)
}

func (s *Server) handleVisualCheckSet(w http.ResponseWriter, r *http.Request) {
	var req service.VisualCheckSetRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	req.Actor = s.actor(r, req.Actor)
	view, err := s.svc.VisualCheckSet(r.Context(), r.PathValue("id"), req)
	if err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, view)
}

func (s *Server) handleReferenceImages(w http.ResponseWriter, r *http.Request) {
	items, err := s.svc.ReferenceImages(r.Context(), r.PathValue("id"))
	if err != nil {
		s.error(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	s.json(w, http.StatusOK, map[string]interface{}{"items": items, "total": len(items)})
}

func (s *Server) handleReferenceImport(w http.ResponseWriter, r *http.Request) {
	var req service.ReferenceImportRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	// Read relative to the engine's directory, like --from.
	importPath := strings.TrimSpace(req.Path)
	if importPath != "" && importPath != "~" && !strings.HasPrefix(importPath, "~/") {
		importPath, _ = filepath.Abs(importPath)
	}
	if !s.agentPathsInside(w, r, r.PathValue("id"), []string{importPath}) {
		return
	}
	info, err := s.svc.ReferenceImport(r.Context(), r.PathValue("id"), req)
	if err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, info)
}

func (s *Server) handleReferenceImage(w http.ResponseWriter, r *http.Request) {
	data, mediaType, err := s.svc.ReferenceImage(r.Context(), r.PathValue("id"), r.PathValue("ref"))
	if err != nil {
		s.error(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	w.Header().Set("Content-Type", mediaType)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// Signing a subscription in or out decides whose plan the ducklings spend, so
// it is the person's call, like the budget defaults.
func (s *Server) handleProviderLoginStart(w http.ResponseWriter, r *http.Request) {
	if !s.requireHuman(w, r, "signing a provider in") {
		return
	}
	view, err := s.svc.ProviderLoginStart(r.Context(), r.PathValue("id"))
	if err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, view)
}

func (s *Server) handleProviderLoginStatus(w http.ResponseWriter, r *http.Request) {
	view, err := s.svc.ProviderLoginStatus(r.PathValue("id"))
	if err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, view)
}

func (s *Server) handleProviderLogout(w http.ResponseWriter, r *http.Request) {
	if !s.requireHuman(w, r, "signing a provider out") {
		return
	}
	if err := s.svc.ProviderLogout(r.PathValue("id")); err != nil {
		s.error(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	s.json(w, http.StatusOK, map[string]interface{}{"ok": true})
}
