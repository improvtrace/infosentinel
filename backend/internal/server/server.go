// Package server is the HTTP transport layer of the web console, built on kratos transport/http:
//   - routes use the kratos Route DSL (the /api group plus an access-log Filter for instrumentation)
//   - business handling is delegated to the service and repository interfaces, with no storage details
//   - static assets (the frontend SPA build output) are served from frontend.DistFS, and paths that
//     match nothing fall back to index.html
//
// See .docs/development.md for the REST endpoints and their semantics.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	klog "github.com/go-kratos/kratos/v2/log"
	khttp "github.com/go-kratos/kratos/v2/transport/http"

	"github.com/tomasgdl/infosentinel/backend/internal/artifact"
	"github.com/tomasgdl/infosentinel/backend/internal/config"
	"github.com/tomasgdl/infosentinel/backend/internal/repository"
	"github.com/tomasgdl/infosentinel/backend/internal/runner"
	"github.com/tomasgdl/infosentinel/backend/internal/scheduler"
	"github.com/tomasgdl/infosentinel/backend/pkg/logger"
	"github.com/tomasgdl/infosentinel/backend/pkg/mailbox"
	"github.com/tomasgdl/infosentinel/backend/pkg/storage"
	"github.com/tomasgdl/infosentinel/frontend"
)

// Deps holds the dependencies of the web console backend (all injected as functions or
// interfaces, so the latest state is read automatically after a config hot reload).
type Deps struct {
	Version   string
	StartedAt time.Time
	Config    func() *repository.Config  // the config currently in effect
	NextRuns  func() []scheduler.NextRun // next trigger time of each subscription
	Artifacts func() *artifact.Spaces    // artifact space set (follows config hot reload)
	IsRunning func(name string) bool     // whether a subscription is running
	Trigger   func(name string) error    // trigger a subscription manually (runs in the background)
	// CheckIdle returns nil when no subscription is running; config write endpoints call it
	// before persisting.
	CheckIdle func() error
	// Preflight returns the startup preflight report; nil until the preflight has completed.
	Preflight func() *runner.PreflightReport
	// TestSearch tests the search service config with the form values (not persisted): sends
	// one minimal query. keys maps the index of a provider to the key typed in the form.
	TestSearch func(ctx context.Context, cfg repository.SearchConfig, keys map[int]string) (string, error)
	// TestTarget sends a test email to a push target.
	TestTarget func(name string) error
	// TestLLM tests the LLM config with the form values (not persisted): sends one minimal chat
	// request.
	TestLLM func(ctx context.Context, cfg repository.LLMConfig, apiKey string) (string, error)
	// TestEmail tests the email channel settings with the form values (not persisted): sends
	// a test email.
	TestEmail func(ctx context.Context, cfg repository.EmailConfig, password, to string) (string, error)
	// TestEmailIMAP tests the receiving side with the form values (not persisted): logs into
	// the mailbox that receives replies. The two codes are the ones typed in the form: the
	// shared code of the account and, when the receiving mailbox is another one, its own.
	TestEmailIMAP func(ctx context.Context, cfg repository.EmailConfig, sharedCode, imapCode string) (string, error)
	// Apply reloads the config from the database and rebuilds the scheduler.
	Apply func() error
	// Repo is the config store (including run records).
	Repo repository.Repository
	Log  *klog.Helper // logger (access logging)
}

// Server is the web console backend.
type Server struct {
	d Deps
}

// New creates the kratos HTTP server and registers all routes and SPA hosting.
func New(d Deps, addr string) *khttp.Server {
	if d.Log == nil {
		d.Log = logger.NewDiscard()
	}
	s := &Server{d: d}

	srv := khttp.NewServer(khttp.Address(addr), khttp.Filter(s.accessLog))
	api := srv.Route("/api")
	api.GET("/overview", s.overview)
	api.GET("/config", s.getConfig)

	api.GET("/topics", s.listTopics)
	api.POST("/topics", s.createTopic)
	api.PUT("/topics/{name}", s.updateTopic)
	api.DELETE("/topics/{name}", s.deleteTopic)

	api.GET("/targets", s.listTargets)
	api.POST("/targets", s.createTarget)
	api.PUT("/targets/{name}", s.updateTarget)
	api.DELETE("/targets/{name}", s.deleteTarget)
	api.POST("/targets/{name}/test", s.targetTestPost)

	api.GET("/subscriptions", s.listSubscriptions)
	api.POST("/subscriptions", s.createSubscription)
	api.PUT("/subscriptions/{name}", s.updateSubscription)
	api.DELETE("/subscriptions/{name}", s.deleteSubscription)
	api.POST("/subscriptions/{name}/run", s.runSubscriptionPost)

	api.GET("/settings", s.getSettings)
	api.PUT("/settings/{section}", s.putSettings)
	api.POST("/settings/llm/test", s.llmTestPost)
	api.POST("/settings/email/test", s.emailTestPost)
	api.POST("/settings/email/imap/test", s.emailIMAPTestPost)
	api.GET("/settings/email/presets", s.emailPresetsGet)
	api.POST("/settings/search/test", s.searchTestPost)
	api.GET("/secrets", s.listSecrets)
	api.DELETE("/secrets/{name}", s.deleteSecret)
	api.POST("/apply", s.applyPost)

	api.GET("/runs", s.listRuns)
	api.GET("/runs/{id}", s.runDetail)
	api.GET("/artifacts", s.listArtifacts)
	api.GET("/artifacts/{space}/{bucket}/{name}", s.artifactContent)
	api.GET("/healthz", s.health)

	srv.HandlePrefix("/", s.spaHandler())
	return srv
}

// accessLog is the access-log filter: it records method/path/code/duration for every request.
func (s *Server) accessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		start := time.Now()
		rw := &statusWriter{ResponseWriter: w, code: http.StatusOK}
		next.ServeHTTP(rw, req)
		s.d.Log.Infow(
			"HTTP request",
			"method", req.Method,
			"path", req.URL.Path,
			"code", rw.code,
			"duration", time.Since(start).Round(time.Microsecond).String(),
		)
	})
}

// statusWriter captures the response status code.
type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) WriteHeader(code int) { w.code = code; w.ResponseWriter.WriteHeader(code) }

// ---- shared helpers ----

func writeJSON(ctx khttp.Context, status int, v any) error {
	return ctx.JSON(status, v)
}

func apiError(ctx khttp.Context, status int, err error) error {
	return ctx.JSON(status, map[string]string{"error": err.Error()})
}

// respondOK writes a success result and applies the config automatically; if applying fails, the
// persisted data is not rolled back and a warning is returned instead.
func (s *Server) respondOK(ctx khttp.Context) error {
	resp := map[string]any{"ok": true}
	if err := s.d.Apply(); err != nil {
		resp["applied"] = false
		resp["warning"] = "saved, but applying the configuration failed: " + err.Error()
	} else {
		resp["applied"] = true
	}
	return ctx.JSON(http.StatusOK, resp)
}

// requireIdle rejects config writes while a subscription is running. The write endpoints all
// persist first and hot reload afterwards: once the hot reload has been refused, the database
// already holds the new values while the process keeps using the old ones, so the guard must
// sit before persisting.
func (s *Server) requireIdle(ctx khttp.Context) error {
	if s.d.CheckIdle == nil {
		return nil
	}
	if err := s.d.CheckIdle(); err != nil {
		return apiError(ctx, http.StatusConflict, err)
	}
	return nil
}

func decode(r *http.Request, dst any) error {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return fmt.Errorf("read request body: %w", err)
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return fmt.Errorf("request body is empty")
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return fmt.Errorf("request body is not valid JSON: %v", err)
	}
	return nil
}

// validName validates an entity name: non-empty, not a reserved word, and only Chinese/English
// letters, digits, underscores and hyphens.
var (
	nameRe   = regexp.MustCompile(`^[\p{Han}\p{L}\p{N}_-]{1,64}$`)
	reserved = map[string]bool{"new": true, "edit": true}
)

func validName(name string) error {
	if name == "" {
		return fmt.Errorf("name must not be empty")
	}
	if reserved[name] {
		return fmt.Errorf("name %q is reserved, choose another one", name)
	}
	if !nameRe.MatchString(name) {
		return fmt.Errorf("name may only contain Chinese and English letters, digits, underscores and hyphens, length 1-64")
	}
	return nil
}

func ctxParam(ctx khttp.Context, key string) string {
	return ctx.Vars().Get(key)
}

// ---- overview / config ----

func (s *Server) overview(ctx khttp.Context) error {
	cfg := s.d.Config()
	runs, err := s.d.Repo.ListRuns(ctx, "", 200)
	if err != nil {
		return apiError(ctx, http.StatusInternalServerError, err)
	}

	running := 0
	for _, sub := range cfg.Subscriptions {
		if s.d.IsRunning(sub.Name) {
			running++
		}
	}
	ok, fail := 0, 0
	for _, rr := range runs {
		switch rr.Status {
		case repository.RunStatusSuccess:
			ok++
		case repository.RunStatusFailed:
			fail++
		}
	}
	recent := runs
	if len(recent) > 20 {
		recent = recent[:20]
	}

	return writeJSON(ctx, http.StatusOK, map[string]any{
		"version":       s.d.Version,
		"uptime_sec":    time.Since(s.d.StartedAt).Seconds(),
		"subscriptions": len(cfg.Subscriptions),
		"running":       running,
		"ok":            ok,
		"fail":          fail,
		"nexts":         s.d.NextRuns(),
		"recent_runs":   recent,
		"targets":       cfg.Targets,
		"channels":      map[string]bool{"inbox": cfg.Inbox.Enabled, "email": cfg.Email.Enabled},
	})
}

func (s *Server) getConfig(ctx khttp.Context) error {
	return writeJSON(ctx, http.StatusOK, s.d.Config())
}

func (s *Server) health(ctx khttp.Context) error {
	cfg := s.d.Config()
	running := 0
	for _, sub := range cfg.Subscriptions {
		if s.d.IsRunning(sub.Name) {
			running++
		}
	}
	runs, _ := s.d.Repo.CountRuns(ctx)
	// startup preflight report: the preflight runs in the background and is null until completed
	var preflight *runner.PreflightReport
	if s.d.Preflight != nil {
		preflight = s.d.Preflight()
	}
	return writeJSON(ctx, http.StatusOK, map[string]any{
		"version":       s.d.Version,
		"uptime":        time.Since(s.d.StartedAt).Round(time.Second).String(),
		"subscriptions": len(cfg.Subscriptions),
		"running":       running,
		"history":       runs,
		"preflight":     preflight,
	})
}

// ---- topics ----

type topicOut struct {
	repository.Topic
	UsedBy int `json:"used_by"`
}

func (s *Server) listTopics(ctx khttp.Context) error {
	items, err := s.d.Repo.ListTopics(ctx)
	if err != nil {
		return apiError(ctx, http.StatusInternalServerError, err)
	}
	out := make([]topicOut, 0, len(items))
	for _, t := range items {
		used, _ := s.d.Repo.UsedByTopic(ctx, t.Name)
		out = append(out, topicOut{Topic: t, UsedBy: used})
	}
	return writeJSON(ctx, http.StatusOK, map[string]any{"items": out})
}

func (s *Server) createTopic(ctx khttp.Context) error {
	if err := s.requireIdle(ctx); err != nil {
		return err
	}
	var t repository.Topic
	if err := decode(ctx.Request(), &t); err != nil {
		return apiError(ctx, http.StatusBadRequest, err)
	}
	if err := validName(t.Name); err != nil {
		return apiError(ctx, http.StatusBadRequest, err)
	}
	if strings.TrimSpace(t.Prompt) == "" {
		return apiError(ctx, http.StatusBadRequest, fmt.Errorf("prompt must not be empty: a topic must be a prompt"))
	}
	if err := s.d.Repo.UpsertTopic(ctx, t); err != nil {
		return apiError(ctx, http.StatusInternalServerError, err)
	}
	return s.respondOK(ctx)
}

func (s *Server) updateTopic(ctx khttp.Context) error {
	if err := s.requireIdle(ctx); err != nil {
		return err
	}
	name := ctxParam(ctx, "name")
	var in struct {
		Prompt string `json:"prompt"`
	}
	if err := decode(ctx.Request(), &in); err != nil {
		return apiError(ctx, http.StatusBadRequest, err)
	}
	if _, err := s.d.Repo.GetTopic(ctx, name); err != nil {
		return apiError(ctx, http.StatusNotFound, fmt.Errorf("topic %q does not exist", name))
	}
	if strings.TrimSpace(in.Prompt) == "" {
		return apiError(ctx, http.StatusBadRequest, fmt.Errorf("prompt must not be empty: a topic must be a prompt"))
	}
	if err := s.d.Repo.UpsertTopic(ctx, repository.Topic{Name: name, Prompt: in.Prompt}); err != nil {
		return apiError(ctx, http.StatusInternalServerError, err)
	}
	return s.respondOK(ctx)
}

func (s *Server) deleteTopic(ctx khttp.Context) error {
	if err := s.requireIdle(ctx); err != nil {
		return err
	}
	if err := s.d.Repo.DeleteTopic(ctx, ctxParam(ctx, "name")); err != nil {
		return apiError(ctx, http.StatusConflict, err)
	}
	return s.respondOK(ctx)
}

// ---- push targets ----

type targetOut struct {
	repository.Target
	UsedBy int `json:"used_by"`
}

func (s *Server) listTargets(ctx khttp.Context) error {
	items, err := s.d.Repo.ListTargets(ctx)
	if err != nil {
		return apiError(ctx, http.StatusInternalServerError, err)
	}
	out := make([]targetOut, 0, len(items))
	for _, t := range items {
		used, _ := s.d.Repo.UsedByTarget(ctx, t.Name)
		out = append(out, targetOut{Target: t, UsedBy: used})
	}
	return writeJSON(ctx, http.StatusOK, map[string]any{"items": out})
}

func (s *Server) createTarget(ctx khttp.Context) error {
	if err := s.requireIdle(ctx); err != nil {
		return err
	}
	var t repository.Target
	if err := decode(ctx.Request(), &t); err != nil {
		return apiError(ctx, http.StatusBadRequest, err)
	}
	if err := validName(t.Name); err != nil {
		return apiError(ctx, http.StatusBadRequest, err)
	}
	if t.Type == "" {
		t.Type = "email"
	}
	if strings.TrimSpace(t.To) == "" {
		return apiError(ctx, http.StatusBadRequest, fmt.Errorf("recipient email (to) must not be empty"))
	}
	if err := s.d.Repo.UpsertTarget(ctx, t); err != nil {
		return apiError(ctx, http.StatusInternalServerError, err)
	}
	return s.respondOK(ctx)
}

func (s *Server) updateTarget(ctx khttp.Context) error {
	if err := s.requireIdle(ctx); err != nil {
		return err
	}
	name := ctxParam(ctx, "name")
	old, err := s.d.Repo.GetTarget(ctx, name)
	if err != nil {
		return apiError(ctx, http.StatusNotFound, fmt.Errorf("push target %q does not exist", name))
	}
	var in repository.Target
	if err := decode(ctx.Request(), &in); err != nil {
		return apiError(ctx, http.StatusBadRequest, err)
	}
	in.Name = old.Name // the name cannot be changed
	if in.Type == "" {
		in.Type = old.Type
	}
	if strings.TrimSpace(in.To) == "" {
		return apiError(ctx, http.StatusBadRequest, fmt.Errorf("recipient email (to) must not be empty"))
	}
	if err := s.d.Repo.UpsertTarget(ctx, in); err != nil {
		return apiError(ctx, http.StatusInternalServerError, err)
	}
	return s.respondOK(ctx)
}

func (s *Server) deleteTarget(ctx khttp.Context) error {
	if err := s.requireIdle(ctx); err != nil {
		return err
	}
	if err := s.d.Repo.DeleteTarget(ctx, ctxParam(ctx, "name")); err != nil {
		return apiError(ctx, http.StatusConflict, err)
	}
	return s.respondOK(ctx)
}

func (s *Server) targetTestPost(ctx khttp.Context) error {
	if err := s.d.TestTarget(ctxParam(ctx, "name")); err != nil {
		return apiError(ctx, http.StatusBadRequest, err)
	}
	return writeJSON(ctx, http.StatusOK, map[string]any{"ok": true, "sent": true})
}

// ---- subscriptions ----

func (s *Server) listSubscriptions(ctx khttp.Context) error {
	items, err := s.d.Repo.ListSubscriptions(ctx)
	if err != nil {
		return apiError(ctx, http.StatusInternalServerError, err)
	}
	return writeJSON(ctx, http.StatusOK, map[string]any{"items": items})
}

// saveSubscription is the shared path for creating and updating a subscription: validate the
// whole config (Finalize) → persist → apply.
func (s *Server) saveSubscription(ctx khttp.Context, sub repository.Subscription, isNew bool) error {
	if err := s.requireIdle(ctx); err != nil {
		return err
	}
	if isNew {
		if err := validName(sub.Name); err != nil {
			return apiError(ctx, http.StatusBadRequest, err)
		}
		if strings.TrimSpace(sub.Synthesis) == "" {
			sub.Synthesis = repository.DefaultSynthesis // backfill the default synthesis prompt
		}
	}
	cur := *s.d.Config()
	replaced := false
	subs := make([]repository.Subscription, 0, len(cur.Subscriptions)+1)
	for _, e := range cur.Subscriptions {
		if e.Name == sub.Name {
			subs = append(subs, sub)
			replaced = true
		} else {
			subs = append(subs, e)
		}
	}
	if !replaced {
		subs = append(subs, sub)
	}
	cur.Subscriptions = subs
	if err := cur.Finalize(); err != nil {
		return apiError(ctx, http.StatusBadRequest, err)
	}
	if err := s.d.Repo.UpsertSubscription(ctx, sub); err != nil {
		return apiError(ctx, http.StatusInternalServerError, err)
	}
	return s.respondOK(ctx)
}

func (s *Server) createSubscription(ctx khttp.Context) error {
	var sub repository.Subscription
	if err := decode(ctx.Request(), &sub); err != nil {
		return apiError(ctx, http.StatusBadRequest, err)
	}
	return s.saveSubscription(ctx, sub, true)
}

func (s *Server) updateSubscription(ctx khttp.Context) error {
	name := ctxParam(ctx, "name")
	if _, err := s.d.Repo.GetSubscription(ctx, name); err != nil {
		return apiError(ctx, http.StatusNotFound, fmt.Errorf("subscription %q does not exist", name))
	}
	var in repository.Subscription
	if err := decode(ctx.Request(), &in); err != nil {
		return apiError(ctx, http.StatusBadRequest, err)
	}
	in.Name = name // the name is the identity of the subscription and cannot be changed
	return s.saveSubscription(ctx, in, false)
}

func (s *Server) deleteSubscription(ctx khttp.Context) error {
	if err := s.requireIdle(ctx); err != nil {
		return err
	}
	if err := s.d.Repo.DeleteSubscription(ctx, ctxParam(ctx, "name")); err != nil {
		return apiError(ctx, http.StatusInternalServerError, err)
	}
	return s.respondOK(ctx)
}

func (s *Server) runSubscriptionPost(ctx khttp.Context) error {
	if err := s.d.Trigger(ctxParam(ctx, "name")); err != nil {
		return apiError(ctx, http.StatusConflict, err)
	}
	return writeJSON(ctx, http.StatusOK, map[string]any{"ok": true, "started": true})
}

// ---- settings / secrets ----

func (s *Server) getSettings(ctx khttp.Context) error {
	cfg := s.d.Config()
	secrets, _ := s.d.Repo.ListSecrets(ctx)
	return writeJSON(ctx, http.StatusOK, map[string]any{
		"llm": cfg.LLM, "inbox": cfg.Inbox, "email": cfg.Email, "server": cfg.Server, "storage": cfg.Storage,
		"search": cfg.Search, "runtime": cfg.Runtime,
		"secrets": secrets,
	})
}

// putSettings saves a settings section. The request body is the section's config with an
// optional secret (the plaintext of that section's key; when non-empty it is encrypted and
// persisted together with this save, and when left empty the stored key is left untouched).
func (s *Server) putSettings(ctx khttp.Context) error {
	if err := s.requireIdle(ctx); err != nil {
		return err
	}
	section := ctxParam(ctx, "section")
	cur := *s.d.Config()

	var secretName, secret string
	var persist func() error
	var persistSecrets func() error // sections with multiple keys (such as the per-space passwords of storage)
	switch section {
	case "llm":
		var in struct {
			repository.LLMConfig
			Secret string `json:"secret"`
		}
		if err := decode(ctx.Request(), &in); err != nil {
			return apiError(ctx, http.StatusBadRequest, err)
		}
		cur.LLM = in.LLMConfig
		secretName, secret = "llm.api_key", in.Secret
		persist = func() error { return s.d.Repo.PutSetting(ctx, "llm", in.LLMConfig) }
	case "inbox":
		var in repository.InboxConfig
		if err := decode(ctx.Request(), &in); err != nil {
			return apiError(ctx, http.StatusBadRequest, err)
		}
		cur.Inbox = in
		persist = func() error { return s.d.Repo.PutSetting(ctx, "inbox", in) }
	case "email":
		var in struct {
			repository.EmailConfig
			// Secret is the authorization code of the mailbox (when non-empty it is
			// encrypted and persisted as email.password); when left empty the stored
			// code is left untouched.
			Secret string `json:"secret"`
			// IMAPSecret is a separate code for the receiving mailbox (persisted as
			// email.imap.password), for when it is not the sending one; when left
			// empty the stored one is left untouched.
			IMAPSecret string `json:"imap_secret"`
		}
		if err := decode(ctx.Request(), &in); err != nil {
			return apiError(ctx, http.StatusBadRequest, err)
		}
		cur.Email = in.EmailConfig
		// The finalized settings are persisted, so the servers prefilled from the
		// address are stored with them.
		persist = func() error { return s.d.Repo.PutSetting(ctx, "email", cur.Email) }
		persistSecrets = func() error {
			for name, code := range map[string]string{
				config.NameEmailPassword:     in.Secret,
				config.NameEmailIMAPPassword: in.IMAPSecret,
			} {
				if strings.TrimSpace(code) == "" {
					continue
				}
				if err := s.d.Repo.SetSecret(ctx, name, code); err != nil {
					return err
				}
				s.d.Log.Infow("secret saved", "name", name)
			}
			return nil
		}
	case "server":
		var in repository.ServerConfig
		if err := decode(ctx.Request(), &in); err != nil {
			return apiError(ctx, http.StatusBadRequest, err)
		}
		cur.Server = in
		persist = func() error { return s.d.Repo.PutSetting(ctx, "server", in) }
	case "storage":
		var in struct {
			repository.StorageConfig
			// Secrets is the per-space password table: keys are space names and values are
			// plaintext passwords (when non-empty they are encrypted and persisted as
			// storage.<space>.password); keys left empty leave the stored key untouched.
			Secrets map[string]string `json:"secrets"`
		}
		if err := decode(ctx.Request(), &in); err != nil {
			return apiError(ctx, http.StatusBadRequest, err)
		}
		cur.Storage = in.StorageConfig
		persist = func() error { return s.d.Repo.PutSetting(ctx, "storage", in.StorageConfig) }
		persistSecrets = func() error {
			for name, pass := range in.Secrets {
				if strings.TrimSpace(pass) == "" {
					continue
				}
				if err := s.d.Repo.SetSecret(ctx, config.SpacePasswordName(name), pass); err != nil {
					return err
				}
				s.d.Log.Infow("storage space password saved", "space", config.SpacePasswordName(name))
			}
			return nil
		}
	case "search":
		var in struct {
			repository.SearchConfig
			// Secrets maps the position of an endpoint (1-based, as numbered in the
			// form) to its plaintext key; when non-empty it is encrypted and
			// persisted as search.<name>.api_key. Secret is the old single-key form
			// and means the first endpoint. Positions left out keep their stored key.
			Secrets map[string]string `json:"secrets"`
			Secret  string            `json:"secret"`
		}
		if err := decode(ctx.Request(), &in); err != nil {
			return apiError(ctx, http.StatusBadRequest, err)
		}
		// The endpoints before this save decide which keys follow and which go.
		old := cur.Search
		cur.Search = in.SearchConfig
		// The finalized list is persisted, so the generated identifiers of new
		// endpoints are stored with them.
		persist = func() error { return s.d.Repo.PutSetting(ctx, "search", cur.Search) }
		persistSecrets = func() error { return s.saveSearchKeys(ctx, old, cur.Search, in.Secrets, in.Secret) }
	case "runtime":
		var in repository.RuntimeConfig
		if err := decode(ctx.Request(), &in); err != nil {
			return apiError(ctx, http.StatusBadRequest, err)
		}
		cur.Runtime = in
		persist = func() error { return s.d.Repo.PutSetting(ctx, "runtime", in) }
	default:
		return apiError(ctx, http.StatusNotFound, fmt.Errorf("unknown settings section %q", section))
	}

	if err := cur.Finalize(); err != nil {
		return apiError(ctx, http.StatusBadRequest, err)
	}
	// secrets are persisted before the config: if encryption fails (e.g. no master key configured),
	// the whole save has no effect
	if secretName != "" && strings.TrimSpace(secret) != "" {
		if err := s.d.Repo.SetSecret(ctx, secretName, secret); err != nil {
			return apiError(ctx, http.StatusBadRequest, err)
		}
		s.d.Log.Infow("secret saved", "name", secretName)
	}
	if persistSecrets != nil {
		if err := persistSecrets(); err != nil {
			return apiError(ctx, http.StatusBadRequest, err)
		}
	}
	if err := persist(); err != nil {
		return apiError(ctx, http.StatusInternalServerError, err)
	}
	return s.respondOK(ctx)
}

// ---- settings connectivity tests (form values, not persisted) ----

// llmTestPost sends one minimal chat request with the LLM config from the form, verifying that
// the config and the key are usable.
// secret is the API key entered in the form (when empty it falls back to environment variables /
// the stored ciphertext).
func (s *Server) llmTestPost(ctx khttp.Context) error {
	var in struct {
		Config repository.LLMConfig `json:"config"`
		Secret string               `json:"secret"`
	}
	if err := decode(ctx.Request(), &in); err != nil {
		return apiError(ctx, http.StatusBadRequest, err)
	}
	if s.d.TestLLM == nil {
		return apiError(ctx, http.StatusServiceUnavailable, fmt.Errorf("LLM test unavailable"))
	}
	msg, err := s.d.TestLLM(ctx, in.Config, in.Secret)
	if err != nil {
		return writeJSON(ctx, http.StatusOK, map[string]any{"ok": false, "message": err.Error()})
	}
	return writeJSON(ctx, http.StatusOK, map[string]any{"ok": true, "message": msg})
}

// emailTestPost sends a test email with the email settings from the form.
// secret is the authorization code entered in the form (when empty the stored
// ciphertext is used); to is an optional test recipient, defaulting to the
// recipient address of the first email push target.
func (s *Server) emailTestPost(ctx khttp.Context) error {
	var in struct {
		Config repository.EmailConfig `json:"config"`
		Secret string                 `json:"secret"`
		To     string                 `json:"to"`
	}
	if err := decode(ctx.Request(), &in); err != nil {
		return apiError(ctx, http.StatusBadRequest, err)
	}
	if s.d.TestEmail == nil {
		return apiError(ctx, http.StatusServiceUnavailable, fmt.Errorf("email test unavailable"))
	}
	msg, err := s.d.TestEmail(ctx, in.Config, in.Secret, in.To)
	if err != nil {
		return writeJSON(ctx, http.StatusOK, map[string]any{"ok": false, "message": err.Error()})
	}
	return writeJSON(ctx, http.StatusOK, map[string]any{"ok": true, "message": msg})
}

// emailIMAPTestPost logs into the mailbox that receives replies, with the email
// settings from the form. secret is the shared code of the account entered in
// the form and imapSecret a separate code of the receiving mailbox; when both
// are empty the stored ciphertext is used.
func (s *Server) emailIMAPTestPost(ctx khttp.Context) error {
	var in struct {
		Config     repository.EmailConfig `json:"config"`
		Secret     string                 `json:"secret"`
		IMAPSecret string                 `json:"imap_secret"`
	}
	if err := decode(ctx.Request(), &in); err != nil {
		return apiError(ctx, http.StatusBadRequest, err)
	}
	if s.d.TestEmailIMAP == nil {
		return apiError(ctx, http.StatusServiceUnavailable, fmt.Errorf("email test unavailable"))
	}
	msg, err := s.d.TestEmailIMAP(ctx, in.Config, in.Secret, in.IMAPSecret)
	if err != nil {
		return writeJSON(ctx, http.StatusOK, map[string]any{"ok": false, "message": err.Error()})
	}
	return writeJSON(ctx, http.StatusOK, map[string]any{"ok": true, "message": msg})
}

// emailPresetsGet returns the server settings of the common mailbox providers,
// keyed by domain, for the settings page to prefill them from the address.
func (s *Server) emailPresetsGet(ctx khttp.Context) error {
	return writeJSON(ctx, http.StatusOK, mailbox.Presets())
}

// searchTestPost sends one minimal query with the search config from the form, verifying that
// the search service and the keys are usable. secrets maps the position of an endpoint
// (1-based) to the key typed in the form; secret is the old single-key form for the first
// endpoint. Endpoints without a form key use their stored key.
func (s *Server) searchTestPost(ctx khttp.Context) error {
	var in struct {
		Config  repository.SearchConfig `json:"config"`
		Secrets map[string]string       `json:"secrets"`
		Secret  string                  `json:"secret"`
	}
	if err := decode(ctx.Request(), &in); err != nil {
		return apiError(ctx, http.StatusBadRequest, err)
	}
	if s.d.TestSearch == nil {
		return apiError(ctx, http.StatusServiceUnavailable, fmt.Errorf("search test unavailable"))
	}
	keys, err := searchKeyPositions(in.Secrets, in.Secret, len(in.Config.Providers))
	if err != nil {
		return apiError(ctx, http.StatusBadRequest, err)
	}
	msg, err := s.d.TestSearch(ctx, in.Config, keys)
	if err != nil {
		return writeJSON(ctx, http.StatusOK, map[string]any{"ok": false, "message": err.Error()})
	}
	return writeJSON(ctx, http.StatusOK, map[string]any{"ok": true, "message": msg})
}

// searchKeyPositions maps the submitted keys to the index of the endpoint they
// belong to. submitted is keyed by position (1-based); legacy is the old
// single-key form for the first endpoint. count is the number of endpoints in
// the config the keys go with.
func searchKeyPositions(submitted map[string]string, legacy string, count int) (map[int]string, error) {
	keys := make(map[int]string, len(submitted))
	for pos, key := range submitted {
		n, err := strconv.Atoi(pos)
		if err != nil || n < 1 {
			return nil, fmt.Errorf("search.secrets: %q is not a provider position", pos)
		}
		if n > count {
			return nil, fmt.Errorf("search.secrets: provider position %d does not exist (the list has %d endpoints)", n, count)
		}
		keys[n-1] = key
	}
	if _, ok := keys[0]; !ok && strings.TrimSpace(legacy) != "" {
		keys[0] = legacy
	}
	return keys, nil
}

// saveSearchKeys stores the keys submitted for the search endpoints and drops
// the dedicated keys of endpoints that were removed. The config must already be
// finalized, so every endpoint has its identifier.
func (s *Server) saveSearchKeys(ctx context.Context, old, cur repository.SearchConfig, submitted map[string]string, legacy string) error {
	keys, err := searchKeyPositions(submitted, legacy, len(cur.Providers))
	if err != nil {
		return err
	}
	for i, key := range keys {
		if strings.TrimSpace(key) == "" {
			continue
		}
		name := config.SearchAPIKeyName(cur.Providers[i].Name)
		if err := s.d.Repo.SetSecret(ctx, name, key); err != nil {
			return err
		}
		s.d.Log.Infow("secret saved", "name", name)
	}

	// The key of a removed endpoint goes with it, unless the endpoint is named
	// after its type: that key is the type-level default other endpoints of the
	// type fall back to.
	remaining := make(map[string]bool, len(cur.Providers))
	for _, p := range cur.Providers {
		remaining[p.Name] = true
	}
	stored, err := s.d.Repo.ListSecrets(ctx)
	if err != nil {
		return err
	}
	for _, p := range old.Providers {
		if p.Name == "" || p.Name == p.Type || remaining[p.Name] {
			continue
		}
		name := config.SearchAPIKeyName(p.Name)
		if !slices.Contains(stored, name) {
			continue
		}
		if err := s.d.Repo.DeleteSecret(ctx, name); err != nil {
			return err
		}
		s.d.Log.Infow("secret removed with its provider", "name", name)
	}
	return nil
}

// listSecrets only returns the names of configured secrets (no plaintext is returned).
func (s *Server) listSecrets(ctx khttp.Context) error {
	names, err := s.d.Repo.ListSecrets(ctx)
	if err != nil {
		return apiError(ctx, http.StatusInternalServerError, err)
	}
	return writeJSON(ctx, http.StatusOK, map[string]any{"items": names})
}

// deleteSecret deletes a saved secret.
func (s *Server) deleteSecret(ctx khttp.Context) error {
	if err := s.requireIdle(ctx); err != nil {
		return err
	}
	name := ctxParam(ctx, "name")
	if err := s.d.Repo.DeleteSecret(ctx, name); err != nil {
		return apiError(ctx, http.StatusNotFound, err)
	}
	return s.respondOK(ctx)
}

func (s *Server) applyPost(ctx khttp.Context) error {
	if err := s.requireIdle(ctx); err != nil {
		return err
	}
	if err := s.d.Apply(); err != nil {
		return apiError(ctx, http.StatusInternalServerError, err)
	}
	return writeJSON(ctx, http.StatusOK, map[string]any{"ok": true, "applied": true})
}

// ---- runs / artifacts ----

func (s *Server) listRuns(ctx khttp.Context) error {
	subscription := ctx.Query().Get("subscription")
	limit := 200 // default limit (matches the frontend list)
	if v, err := strconv.Atoi(ctx.Query().Get("limit")); err == nil && v > 0 {
		limit = v
	}
	runs, err := s.d.Repo.ListRuns(ctx, subscription, limit)
	if err != nil {
		return apiError(ctx, http.StatusInternalServerError, err)
	}
	return writeJSON(ctx, http.StatusOK, map[string]any{"items": runs})
}

func (s *Server) runDetail(ctx khttp.Context) error {
	id, err := strconv.ParseInt(ctxParam(ctx, "id"), 10, 64)
	if err != nil {
		return apiError(ctx, http.StatusBadRequest, fmt.Errorf("非法运行 ID"))
	}
	rec, err := s.d.Repo.GetRun(ctx, id)
	if errors.Is(err, repository.ErrNotFound) {
		return apiError(ctx, http.StatusNotFound, fmt.Errorf("运行记录不存在"))
	}
	if err != nil {
		return apiError(ctx, http.StatusInternalServerError, err)
	}
	return writeJSON(ctx, http.StatusOK, rec)
}

// artifactNameRe 匹配产物文件名 <订阅名>-<日期>-<时间>.html,同时用于提取订阅名。
var artifactNameRe = regexp.MustCompile(`^(.+)-(\d{8}-\d{6})\.html$`)

// artifactOut 是列表中的产物条目(附带所属空间、解析出的订阅名与产物 DSN)。
type artifactOut struct {
	artifact.File
	Space        string `json:"space"`        // 所属产物空间名
	Subscription string `json:"subscription"` // 从文件名解析的订阅名(解析不出为空)
	DSN          string `json:"dsn"`          // 产物路径:类型://空间名/分桶/文件名
}

// listArtifacts 列出全部产物空间的文件(跨分桶,最新在前);?subscription= 按订阅
// (文件名前缀)过滤,?space= 按空间过滤。
func (s *Server) listArtifacts(ctx khttp.Context) error {
	spaces := s.d.Artifacts()
	if spaces == nil {
		return apiError(ctx, http.StatusServiceUnavailable, fmt.Errorf("artifact spaces not ready"))
	}
	files, err := spaces.List(ctx)
	if err != nil {
		return apiError(ctx, http.StatusInternalServerError, err)
	}
	subFilter := ctx.Query().Get("subscription")
	spaceFilter := ctx.Query().Get("space")
	items := make([]artifactOut, 0, len(files))
	for _, f := range files {
		if spaceFilter != "" && f.Space != spaceFilter {
			continue
		}
		item := artifactOut{File: f.File, Space: f.Space, DSN: artifact.DSN(spaces.Type(f.Space), f.Space, f.Bucket, f.Name)}
		if match := artifactNameRe.FindStringSubmatch(f.Name); match != nil {
			item.Subscription = match[1]
		}
		if subFilter != "" && item.Subscription != subFilter {
			continue
		}
		items = append(items, item)
	}
	return writeJSON(ctx, http.StatusOK, map[string]any{"items": items})
}

// artifactContent reads one artifact file (an HTML document).
func (s *Server) artifactContent(ctx khttp.Context) error {
	spaces := s.d.Artifacts()
	if spaces == nil {
		return apiError(ctx, http.StatusServiceUnavailable, fmt.Errorf("artifact spaces not ready"))
	}
	space, bucket, name := ctxParam(ctx, "space"), ctxParam(ctx, "bucket"), ctxParam(ctx, "name")
	raw, err := spaces.Read(ctx, space, bucket, name)
	if errors.Is(err, storage.ErrNotFound) {
		return apiError(ctx, http.StatusNotFound, fmt.Errorf("artifact does not exist"))
	}
	if err != nil {
		return apiError(ctx, http.StatusBadRequest, err)
	}
	out := map[string]any{
		"space":   space,
		"bucket":  bucket,
		"name":    name,
		"dsn":     artifact.DSN(spaces.Type(space), space, bucket, name),
		"content": string(raw),
		"size":    len(raw),
	}
	if files, err := spaces.List(ctx); err == nil {
		for _, f := range files {
			if f.Space == space && f.Bucket == bucket && f.Name == name {
				out["size"] = f.Size
				out["mod_time"] = f.ModTime
				if match := artifactNameRe.FindStringSubmatch(name); match != nil {
					out["subscription"] = match[1]
				}
				break
			}
		}
	}
	return writeJSON(ctx, http.StatusOK, out)
}

// ---- SPA static assets ----

// spaHandler serves the frontend build output: a matched file is served directly, and anything
// else falls back to index.html.
func (s *Server) spaHandler() http.Handler {
	dist, err := fs.Sub(frontend.DistFS, "dist")
	if err != nil {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "frontend assets unavailable", http.StatusServiceUnavailable)
		})
	}
	fileServer := http.FileServer(http.FS(dist))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "unsupported request method", http.StatusMethodNotAllowed)
			return
		}
		path := strings.TrimPrefix(r.URL.Path, "/")
		if path == "" {
			path = "index.html"
		}
		if f, err := dist.Open(path); err == nil {
			_ = f.Close()
			fileServer.ServeHTTP(w, r)
			return
		}
		index, err := dist.Open("index.html")
		if err != nil {
			http.Error(w, "frontend assets not built: run make frontend", http.StatusServiceUnavailable)
			return
		}
		defer index.Close()
		data, err := io.ReadAll(index)
		if err != nil {
			http.Error(w, "failed to read frontend assets", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(data)
	})
}
