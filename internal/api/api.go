// Package api exposes PetFolio's HTTP surface (spec §22).
//
// The public API deliberately serves validated projections and named
// operations rather than arbitrary Cypher (spec §22.3, §24.1).
package api

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"fmt"
	"github.com/john-jpet/petfolio/internal/config"

	"github.com/john-jpet/petfolio/internal/github"
	"github.com/john-jpet/petfolio/internal/gitmirror"
	graphpkg "github.com/john-jpet/petfolio/internal/graph"
	"github.com/john-jpet/petfolio/internal/indexer"
	"github.com/john-jpet/petfolio/internal/llm"
	"github.com/john-jpet/petfolio/internal/registry"
	"github.com/john-jpet/petfolio/internal/retrieval"
	"github.com/john-jpet/petfolio/internal/search"
	"github.com/john-jpet/petfolio/internal/store"
	syncpkg "github.com/john-jpet/petfolio/internal/sync"
)

// Server holds handler dependencies.
type Server struct {
	cfg       *config.Config
	reg       *registry.Registry
	gh        *github.Client
	pg        *store.Postgres
	graph     *store.Neo4j
	indexer   *indexer.Indexer
	reader    *graphpkg.Reader
	searcher  *search.Searcher
	retriever *retrieval.Engine
	gateway   *llm.Gateway
	webhooks  *syncpkg.WebhookReceiver
	locker    *syncpkg.Locker
}

// New constructs the API server.
func New(
	cfg *config.Config,
	reg *registry.Registry,
	ghClient *github.Client,
	pg *store.Postgres,
	graph *store.Neo4j,
	ix *indexer.Indexer,
	reader *graphpkg.Reader,
	searcher *search.Searcher,
	retriever *retrieval.Engine,
	gateway *llm.Gateway,
	webhooks *syncpkg.WebhookReceiver,
	locker *syncpkg.Locker,
) *Server {
	return &Server{cfg: cfg, reg: reg, gh: ghClient, pg: pg, graph: graph,
		indexer: ix, reader: reader, searcher: searcher,
		retriever: retriever, gateway: gateway,
		webhooks: webhooks, locker: locker}
}

// Routes builds the HTTP handler.
func (s *Server) Routes() http.Handler {
	if s.cfg.LogLevel > slog.LevelDebug {
		gin.SetMode(gin.ReleaseMode)
	}
	r := gin.New()
	r.Use(gin.Recovery())

	// Do not believe X-Forwarded-For. Gin trusts every proxy by default, which
	// would let a caller pick their own client IP with one header — and the
	// client IP is what the chat rate limit is keyed on, so trusting it would
	// make the limit opt-in for anyone who reads this file. Deployments behind
	// a real proxy should set this to that proxy's address.
	if err := r.SetTrustedProxies(nil); err != nil {
		slog.Error("configuring trusted proxies", "err", err)
	}

	// Webhooks sit outside /api/v1: the path is registered with GitHub and
	// should not move when the API version does.
	r.POST("/webhooks/github", s.handleGitHubWebhook)

	r.GET("/healthz", s.handleHealthz)
	r.GET("/readyz", s.handleReadyz)

	v1 := r.Group("/api/v1")
	{
		v1.POST("/repositories", s.handleRegisterRepository)
		v1.GET("/repositories", s.handleListRepositories)
		v1.GET("/repositories/:id", s.handleGetRepository)
		v1.DELETE("/repositories/:id", s.handleDeleteRepository)
		v1.GET("/repositories/:id/sync-status", s.handleSyncStatus)
		v1.POST("/repositories/:id/sync", s.handleSync)
		v1.GET("/repositories/:id/graph-stats", s.handleGraphStats)
		v1.GET("/repositories/:id/search", s.handleSearch)
		v1.POST("/repositories/:id/retrieve", s.handleRetrieve)
		v1.POST("/chat", s.handleChat)

		// Graph projections. Validated views only — no arbitrary Cypher (§22.3).
		v1.GET("/entities/:id", s.handleEntity)
		v1.GET("/entities/:id/neighbors", s.handleNeighbors)
		v1.GET("/views/portfolio/:id", s.handlePortfolioView)
		v1.GET("/views/code/:id", s.handleCodeView)

		// Dashboard and full-topology surfaces.
		v1.GET("/schema", s.handleSchema)
		v1.GET("/schema/:id", s.handleSchema)
		v1.GET("/summary", s.handleRepositorySummaries)
		v1.GET("/topology", s.handleTopology)
		v1.GET("/topology/:id", s.handleTopology)
	}
	return r
}

func (s *Server) handleHealthz(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}

func (s *Server) handleReadyz(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()

	checks := gin.H{}
	ready := true
	if err := s.pg.Ping(ctx); err != nil {
		checks["postgres"] = err.Error()
		ready = false
	} else {
		checks["postgres"] = "ok"
	}
	if err := s.graph.Ping(ctx); err != nil {
		checks["neo4j"] = err.Error()
		ready = false
	} else {
		checks["neo4j"] = "ok"
	}

	status := http.StatusOK
	if !ready {
		status = http.StatusServiceUnavailable
	}
	c.JSON(status, gin.H{"ready": ready, "checks": checks})
}

type registerRequest struct {
	// Either Owner+Name, or FullName in "owner/name" form.
	Owner    string `json:"owner"`
	Name     string `json:"name"`
	FullName string `json:"full_name"`
	// Branch to index; defaults to the repository's default branch.
	Branch string `json:"branch"`
}

// handleRegisterRepository resolves a repository on GitHub, records it in the
// registry, and starts the mirror clone in the background (spec §8.2).
//
// The GitHub lookup is synchronous so a typo or an inaccessible repository
// fails the request outright rather than being discovered later by a worker.
// The clone is backgrounded because it is unbounded in time; callers poll
// sync-status to follow progress.
func (s *Server) handleRegisterRepository(c *gin.Context) {
	var req registerRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid JSON body: " + err.Error()})
		return
	}

	owner, name := req.Owner, req.Name
	if req.FullName != "" {
		parts := strings.SplitN(req.FullName, "/", 2)
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": `full_name must be "owner/name"`})
			return
		}
		owner, name = parts[0], parts[1]
	}
	if owner == "" || name == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "owner and name are required (or full_name)"})
		return
	}

	ctx := c.Request.Context()
	ghRepo, err := s.gh.GetRepository(ctx, owner, name)
	if err != nil {
		status := http.StatusBadGateway
		switch {
		case errors.Is(err, github.ErrNotFound):
			status = http.StatusNotFound
		case errors.Is(err, github.ErrUnauthorized), errors.Is(err, github.ErrForbidden):
			status = http.StatusForbidden
		}
		c.JSON(status, gin.H{"error": err.Error()})
		return
	}

	repo, err := s.reg.Register(ctx, registry.RegisterParams{
		GitHubRepositoryID:       ghRepo.GitHubID,
		Owner:                    ghRepo.Owner,
		Name:                     ghRepo.Name,
		Visibility:               ghRepo.Visibility,
		DefaultBranch:            ghRepo.DefaultBranch,
		IndexedBranch:            req.Branch,
		GraphSchemaVersion:       store.GraphSchemaVersion,
		SemanticExtractorVersion: "1.0.0",
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	go s.cloneMirror(repo, ghRepo.CloneURL)

	c.JSON(http.StatusAccepted, gin.H{
		"repository": repo,
		"message":    "registered; mirror clone started. Poll /sync-status for progress.",
	})
}

// cloneMirror clones or refreshes the bare mirror and records the branch head
// as the target commit. Runs detached from the request.
func (s *Server) cloneMirror(repo *registry.Repository, cloneURL string) {
	// Detached from the request context, which is already cancelled by now.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	log := slog.With("repository_id", repo.ID, "repository", repo.FullName())

	if err := s.reg.SetStatus(ctx, repo.ID, registry.StatusCloning, ""); err != nil {
		log.Error("marking repository as cloning", "err", err)
		return
	}

	mirror := gitmirror.Open(s.cfg.RepoMirrorPath(repo.ID), s.cfg.GitHubToken)
	if err := mirror.EnsureCloned(ctx, cloneURL); err != nil {
		log.Error("cloning mirror", "err", err)
		if serr := s.reg.SetStatus(ctx, repo.ID, registry.StatusFailed, err.Error()); serr != nil {
			log.Error("recording clone failure", "err", serr)
		}
		return
	}

	head, err := mirror.ResolveRef(ctx, repo.IndexedBranch)
	if err != nil {
		log.Error("resolving branch head", "branch", repo.IndexedBranch, "err", err)
		if serr := s.reg.SetStatus(ctx, repo.ID, registry.StatusFailed, err.Error()); serr != nil {
			log.Error("recording resolve failure", "err", serr)
		}
		return
	}

	if err := s.reg.SetTargetCommit(ctx, repo.ID, head, false); err != nil {
		log.Error("recording target commit", "err", err)
		return
	}
	// Target is known but nothing is indexed yet; the indexer picks it up from here.
	if err := s.reg.SetStatus(ctx, repo.ID, registry.StatusSyncQueued, ""); err != nil {
		log.Error("marking repository queued", "err", err)
		return
	}

	log.Info("mirror ready", "branch", repo.IndexedBranch, "head", head)
}

func (s *Server) handleListRepositories(c *gin.Context) {
	repos, err := s.reg.List(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if repos == nil {
		repos = []*registry.Repository{}
	}
	c.JSON(http.StatusOK, gin.H{"repositories": repos, "count": len(repos)})
}

func (s *Server) handleGetRepository(c *gin.Context) {
	repo, err := s.reg.Get(c.Request.Context(), c.Param("id"))
	if err != nil {
		s.respondRepoError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"repository": repo})
}

// handleSyncStatus reports the fields the repository status view needs
// (spec §23.7), including whether the graph is behind the latest commit.
func (s *Server) handleSyncStatus(c *gin.Context) {
	repo, err := s.reg.Get(c.Request.Context(), c.Param("id"))
	if err != nil {
		s.respondRepoError(c, err)
		return
	}

	mirror := gitmirror.Open(s.cfg.RepoMirrorPath(repo.ID), s.cfg.GitHubToken)

	c.JSON(http.StatusOK, gin.H{
		"repository_id":              repo.ID,
		"repository":                 repo.FullName(),
		"status":                     repo.Status,
		"indexed_branch":             repo.IndexedBranch,
		"indexed_commit":             repo.IndexedCommit,
		"target_commit":              repo.TargetCommit,
		"behind":                     repo.IsBehind(),
		"mirror_present":             mirror.Exists(),
		"parser_versions":            repo.ParserVersions,
		"graph_schema_version":       repo.GraphSchemaVersion,
		"semantic_extractor_version": repo.SemanticExtractorVersion,
		"last_webhook_at":            repo.LastWebhookAt,
		"last_sync_at":               repo.LastSyncAt,
		"last_reconciled_at":         repo.LastReconciledAt,
		"last_error":                 repo.LastError,
		"retry_count":                repo.RetryCount,
		"rebuild_required":           repo.RebuildRequired,
	})
}

type syncRequest struct {
	// Commit overrides the target; defaults to the recorded target commit.
	Commit string `json:"commit"`
	// Wait runs the index inline and returns its stats, rather than in the
	// background. Useful for scripted verification.
	Wait bool `json:"wait"`
}

// handleSync indexes a repository at its target commit (spec §22.1).
func (s *Server) handleSync(c *gin.Context) {
	var req syncRequest
	// An empty body is valid: sync to the recorded target.
	_ = c.ShouldBindJSON(&req)

	repo, err := s.reg.Get(c.Request.Context(), c.Param("id"))
	if err != nil {
		s.respondRepoError(c, err)
		return
	}

	commit := req.Commit
	if commit == "" {
		if repo.TargetCommit == nil || *repo.TargetCommit == "" {
			c.JSON(http.StatusConflict, gin.H{
				"error": "no target commit recorded; the mirror may still be cloning",
			})
			return
		}
		commit = *repo.TargetCommit
	}

	if req.Wait {
		stats, err := s.runIndex(c.Request.Context(), repo, commit)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"repository_id": repo.ID, "commit": commit, "stats": stats})
		return
	}

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Minute)
		defer cancel()
		if _, err := s.runIndex(ctx, repo, commit); err != nil {
			slog.Error("background index failed", "repository", repo.FullName(), "err", err)
		}
	}()

	c.JSON(http.StatusAccepted, gin.H{
		"repository_id": repo.ID,
		"commit":        commit,
		"message":       "indexing started; poll /sync-status",
	})
}

// runIndex performs the index and advances the checkpoint on success.
//
// The checkpoint moves only after the graph write succeeds — a failed index
// leaves indexed_commit untouched so the work is retried rather than assumed
// done (spec §9.4, §28.4).
func (s *Server) runIndex(ctx context.Context, repo *registry.Repository, commit string) (*indexer.Stats, error) {
	if err := s.reg.SetStatus(ctx, repo.ID, registry.StatusSyncing, ""); err != nil {
		return nil, err
	}

	stats, err := s.indexer.IndexCommit(ctx, repo, commit)
	if err != nil {
		if serr := s.reg.SetStatus(ctx, repo.ID, registry.StatusFailed, err.Error()); serr != nil {
			slog.Error("recording index failure", "err", serr)
		}
		return nil, err
	}

	if err := s.reg.AdvanceCheckpoint(ctx, repo.ID, commit); err != nil {
		return nil, err
	}
	return stats, nil
}

// handleGraphStats reports what actually landed in the graph.
func (s *Server) handleGraphStats(c *gin.Context) {
	repo, err := s.reg.Get(c.Request.Context(), c.Param("id"))
	if err != nil {
		s.respondRepoError(c, err)
		return
	}
	stats, err := s.reader.RepositoryStats(c.Request.Context(), indexer.RepositoryGraphID(repo))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"repository": repo.FullName(), "graph": stats})
}

// handleSearch runs hybrid retrieval over a repository (spec §22.4).
func (s *Server) handleSearch(c *gin.Context) {
	query := strings.TrimSpace(c.Query("q"))
	if query == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "q is required"})
		return
	}

	repo, err := s.reg.Get(c.Request.Context(), c.Param("id"))
	if err != nil {
		s.respondRepoError(c, err)
		return
	}

	limit := 10
	if v := c.Query("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 100 {
			limit = n
		}
	}
	var entityTypes []string
	if t := c.Query("type"); t != "" {
		entityTypes = strings.Split(t, ",")
	}

	hits, err := s.searcher.Hybrid(c.Request.Context(), query, search.HybridOptions{
		RepositoryUUID: repo.ID,
		Limit:          limit,
		EntityTypes:    entityTypes,
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if hits == nil {
		hits = []search.Hit{}
	}
	c.JSON(http.StatusOK, gin.H{"query": query, "count": len(hits), "hits": hits})
}

type retrieveRequest struct {
	Question    string `json:"question"`
	MaxEvidence int    `json:"max_evidence"`
}

// handleRetrieve exposes the evidence bundle without LLM synthesis.
//
// Useful on its own: spec §28.6 requires retrieved evidence to remain available
// even when answer generation fails, and this is the surface that guarantees it.
func (s *Server) handleRetrieve(c *gin.Context) {
	var req retrieveRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid JSON body: " + err.Error()})
		return
	}
	if strings.TrimSpace(req.Question) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "question is required"})
		return
	}

	repo, err := s.reg.Get(c.Request.Context(), c.Param("id"))
	if err != nil {
		s.respondRepoError(c, err)
		return
	}

	opts := retrieval.DefaultOptions()
	if req.MaxEvidence > 0 && req.MaxEvidence <= 50 {
		opts.MaxEvidence = req.MaxEvidence
	}

	bundle, err := s.retriever.Retrieve(c.Request.Context(), repo,
		indexer.RepositoryGraphID(repo), req.Question, opts)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, bundle)
}

type chatRequest struct {
	Question       string `json:"question"`
	RepositoryID   string `json:"repository_id"`
	ConversationID string `json:"conversation_id"`
}

// handleChat answers a question with graph-grounded evidence (spec §22.5).
//
// If answer generation fails, the retrieved evidence is still returned with a
// 200: the graph remains useful without the LLM (spec §28.6).
// allowChatRequest applies the per-client question allowance, writing the 429
// itself when the request is refused. It reports whether the caller may go on.
//
// Asking a question is the only operation that spends model credit, and the
// endpoint is unauthenticated, so the limit is what stands between a loop and
// the bill. Clients are identified by IP — the best available identity until
// the API grows accounts, and the reason Routes refuses to trust
// X-Forwarded-For.
func (s *Server) allowChatRequest(c *gin.Context) bool {
	policy := store.RateLimitPolicy{
		PerDay:   s.cfg.ChatRequestsPerDay,
		Cooldown: s.cfg.ChatCooldown,
	}

	decision, err := s.pg.AllowChatRequest(c.Request.Context(), c.ClientIP(), policy)
	if err != nil {
		// Fail closed. A limiter that opens when its own storage misbehaves is
		// not a limit, and chat cannot serve a useful answer without Postgres
		// anyway — its evidence lives there.
		slog.Error("chat rate limit check failed", "err", err)
		c.JSON(http.StatusServiceUnavailable, gin.H{
			"error": "rate limiting is unavailable; please try again shortly",
		})
		return false
	}

	if policy.PerDay > 0 {
		c.Header("X-RateLimit-Limit", strconv.Itoa(policy.PerDay))
		if decision.Remaining >= 0 {
			c.Header("X-RateLimit-Remaining", strconv.Itoa(decision.Remaining))
		}
	}
	if decision.Allowed {
		return true
	}

	// Round up: a Retry-After of 0 invites an immediate retry that cannot work.
	retry := int((decision.RetryAfter + time.Second - 1) / time.Second)
	if retry < 1 {
		retry = 1
	}
	c.Header("Retry-After", strconv.Itoa(retry))

	message := fmt.Sprintf("Questions are limited to one every %s. Try again in %ds.",
		policy.Cooldown, retry)
	if decision.Reason == store.RateLimitReasonQuota {
		message = fmt.Sprintf(
			"Daily question limit reached (%d per day). The allowance resets in %s.",
			policy.PerDay, roundedWait(decision.RetryAfter))
	}

	c.JSON(http.StatusTooManyRequests, gin.H{
		"error":               message,
		"reason":              decision.Reason,
		"retry_after_seconds": retry,
		"limit_per_day":       policy.PerDay,
		"remaining":           decision.Remaining,
	})
	return false
}

// roundedWait renders a wait for a human, without spurious precision.
func roundedWait(d time.Duration) string {
	if d >= time.Hour {
		return d.Round(time.Minute).String()
	}
	return d.Round(time.Second).String()
}

func (s *Server) handleChat(c *gin.Context) {
	var req chatRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid JSON body: " + err.Error()})
		return
	}
	if strings.TrimSpace(req.Question) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "question is required"})
		return
	}

	ctx := c.Request.Context()

	// Applied before retrieval or any model call, and after input validation so
	// a malformed request cannot burn a client's allowance.
	if !s.allowChatRequest(c) {
		return
	}

	// With one repository registered, default to it rather than demanding an ID.
	repoID := req.RepositoryID
	if repoID == "" {
		repos, err := s.reg.List(ctx)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		if len(repos) != 1 {
			c.JSON(http.StatusBadRequest, gin.H{
				"error": "repository_id is required when more than one repository is registered",
			})
			return
		}
		repoID = repos[0].ID
	}

	repo, err := s.reg.Get(ctx, repoID)
	if err != nil {
		s.respondRepoError(c, err)
		return
	}

	bundle, err := s.retriever.Retrieve(ctx, repo, indexer.RepositoryGraphID(repo),
		req.Question, retrieval.DefaultOptions())
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	items := make([]llm.EvidenceItem, 0, len(bundle.Evidence))
	for _, e := range bundle.Evidence {
		items = append(items, llm.EvidenceItem{
			ID: e.ID, Type: e.Type, Title: e.Title, QualifiedName: e.QualifiedName,
			Repository: e.Repository, Path: e.Path,
			StartLine: e.StartLine, EndLine: e.EndLine,
			Commit: e.Commit, Excerpt: e.Excerpt,
		})
	}

	// Last line of defence before anything can leave the machine (spec §29.5).
	redactions := llm.RedactEvidence(items)
	if redactions > 0 {
		slog.Warn("redacted credential-shaped content from evidence",
			"repository", repo.FullName(), "redactions", redactions)
	}

	paths := make([]string, 0, len(bundle.GraphPaths))
	for _, p := range bundle.GraphPaths {
		paths = append(paths, p.From+" -"+p.Relation+"-> "+p.To)
	}

	answer, err := s.gateway.Answer(ctx, llm.Request{
		Question:      req.Question,
		Repository:    repo.FullName(),
		IndexedCommit: bundle.IndexedCommit,
		Intent:        string(bundle.Classification.Intent),
		Evidence:      items,
		GraphPaths:    paths,
		Sufficient:    bundle.Sufficient,
		Limitations:   bundle.Limitations,
	})
	if err != nil {
		// Degrade rather than fail: return the evidence the user can read.
		slog.Error("answer generation failed; returning evidence only", "err", err)
		c.JSON(http.StatusOK, gin.H{
			"answer":             "",
			"error":              err.Error(),
			"citations":          []any{},
			"retrieved_entities": bundle.ResolvedEntities,
			"graph_paths":        bundle.GraphPaths,
			"evidence":           bundle.Evidence,
			"confidence":         0,
			"limitations": append(bundle.Limitations,
				"Answer generation failed; the retrieved evidence is shown instead."),
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"answer":             answer.Answer,
		"citations":          answer.Citations,
		"retrieved_entities": bundle.ResolvedEntities,
		"graph_paths":        bundle.GraphPaths,
		"evidence":           bundle.Evidence,
		"confidence":         answer.Confidence,
		"limitations":        answer.Limitations,
		"intent":             bundle.Classification.Intent,
		"model":              answer.Model,
		"mode":               answer.Mode,
		"usage": gin.H{
			"input_tokens":      answer.InputTokens,
			"output_tokens":     answer.OutputTokens,
			"dropped_citations": answer.DroppedCitations,
			"budget_remaining":  s.gateway.BudgetRemaining(),
		},
		"conversation_id": req.ConversationID,
	})
}

func (s *Server) handleEntity(c *gin.Context) {
	detail, err := s.reader.Entity(c.Request.Context(), c.Param("id"))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if detail == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "entity not found"})
		return
	}
	c.JSON(http.StatusOK, detail)
}

func (s *Server) handleNeighbors(c *gin.Context) {
	depth := 1
	if v := c.Query("depth"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			depth = n
		}
	}
	limit := 0
	if v := c.Query("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			limit = n
		}
	}

	proj, err := s.reader.Neighbors(c.Request.Context(), c.Param("id"), depth, limit)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, proj)
}

func (s *Server) handlePortfolioView(c *gin.Context) {
	repo, err := s.reg.Get(c.Request.Context(), c.Param("id"))
	if err != nil {
		s.respondRepoError(c, err)
		return
	}
	limit := 0
	if v := c.Query("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			limit = n
		}
	}
	proj, err := s.reader.PortfolioProjection(c.Request.Context(),
		indexer.RepositoryGraphID(repo), limit)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, proj)
}

func (s *Server) handleCodeView(c *gin.Context) {
	proj, err := s.reader.CodeProjection(c.Request.Context(), c.Param("id"), 0)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, proj)
}

// handleGitHubWebhook accepts a push delivery (spec section 28.1).
//
// Validate, dedupe, record the new target, acknowledge quickly, and process
// asynchronously. A slow handler causes GitHub to time out and redeliver,
// which is exactly the duplicate storm the delivery-ID key exists to absorb.
func (s *Server) handleGitHubWebhook(c *gin.Context) {
	payload, err := io.ReadAll(io.LimitReader(c.Request.Body, syncpkg.MaxPayloadBytes+1))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "cannot read body"})
		return
	}
	if len(payload) > syncpkg.MaxPayloadBytes {
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "payload too large"})
		return
	}

	if err := s.webhooks.VerifySignature(payload, c.GetHeader("X-Hub-Signature-256")); err != nil {
		slog.Warn("rejected webhook", "err", err, "delivery", c.GetHeader("X-GitHub-Delivery"))
		c.JSON(http.StatusUnauthorized, gin.H{"error": "signature verification failed"})
		return
	}

	eventType := c.GetHeader("X-GitHub-Event")
	deliveryID := c.GetHeader("X-GitHub-Delivery")
	ctx := c.Request.Context()

	if eventType == "ping" {
		c.JSON(http.StatusOK, gin.H{"message": "pong"})
		return
	}
	if eventType != "push" {
		c.JSON(http.StatusOK, gin.H{"message": "ignored", "reason": "unsupported event " + eventType})
		return
	}

	ev, err := syncpkg.ParsePush(payload)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	repo, err := s.reg.GetByGitHubID(ctx, ev.Repository.ID)
	if err != nil {
		if errors.Is(err, registry.ErrNotFound) {
			// Acknowledge: an unregistered repository is not a GitHub-side
			// error, and a non-2xx would trigger pointless retries.
			c.JSON(http.StatusOK, gin.H{"message": "ignored", "reason": "repository not registered"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	// Dedup before doing any work (spec section 28.1).
	if err := s.webhooks.RecordDelivery(ctx, deliveryID, eventType, payload, repo.ID); err != nil {
		if errors.Is(err, syncpkg.ErrDuplicate) {
			c.JSON(http.StatusOK, gin.H{"message": "ignored", "reason": "duplicate delivery"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	if ok, reason := ev.Actionable(repo.IndexedBranch); !ok {
		if err := s.webhooks.MarkProcessed(ctx, deliveryID); err != nil {
			slog.Warn("marking delivery processed", "err", err)
		}
		c.JSON(http.StatusOK, gin.H{"message": "ignored", "reason": reason})
		return
	}

	// Debounce: record the newest target and let one worker sync straight to
	// it. Three rapid pushes collapse into one A-to-D sync (spec section 9.3).
	if err := s.reg.SetTargetCommit(ctx, repo.ID, ev.After, true); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	go s.processSync(repo.ID, deliveryID)

	c.JSON(http.StatusAccepted, gin.H{
		"message":       "accepted",
		"repository":    repo.FullName(),
		"target_commit": ev.After,
	})
}

// processSync runs one synchronization attempt under the repository lock.
func (s *Server) processSync(repositoryID, deliveryID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	log := slog.With("repository_id", repositoryID, "delivery", deliveryID)

	lock, err := s.locker.Acquire(ctx, repositoryID, "webhook-worker")
	if err != nil {
		if errors.Is(err, syncpkg.ErrLockHeld) {
			// Correct outcome, not a failure: the running worker will pick up
			// the new target commit, which is what debouncing means (9.3).
			log.Info("sync already in progress; the active worker will pick up the new target")
			return
		}
		log.Error("acquiring repository lock", "err", err)
		return
	}
	defer func() {
		if err := lock.Release(context.WithoutCancel(ctx)); err != nil {
			log.Warn("releasing lock", "err", err)
		}
	}()

	fenced := lock.KeepAlive(ctx, 30*time.Second, 5*time.Minute)
	go func() {
		if err, ok := <-fenced; ok && err != nil {
			log.Error("lost repository lock mid-sync; abandoning", "err", err)
			cancel()
		}
	}()

	if err := s.syncToTarget(ctx, repositoryID, lock); err != nil {
		log.Error("sync failed", "err", err)
		if serr := s.reg.SetStatus(ctx, repositoryID, registry.StatusFailed, err.Error()); serr != nil {
			log.Warn("recording sync failure", "err", serr)
		}
		return
	}
	if err := s.webhooks.MarkProcessed(ctx, deliveryID); err != nil {
		log.Warn("marking delivery processed", "err", err)
	}
}

// syncToTarget advances a repository to its current target commit.
//
// Re-reads the target inside the lock so it always syncs to the newest known
// commit, absorbing pushes that arrived while waiting (spec section 9.3).
func (s *Server) syncToTarget(ctx context.Context, repositoryID string, lock *syncpkg.Lock) error {
	repo, err := s.reg.Get(ctx, repositoryID)
	if err != nil {
		return err
	}
	if repo.TargetCommit == nil || *repo.TargetCommit == "" {
		return nil
	}
	target := *repo.TargetCommit

	if repo.IndexedCommit != nil && *repo.IndexedCommit == target {
		return nil // already current
	}

	if err := s.reg.SetStatus(ctx, repositoryID, registry.StatusSyncing, ""); err != nil {
		return err
	}

	mirror := gitmirror.Open(s.cfg.RepoMirrorPath(repo.ID), s.cfg.GitHubToken)
	if err := mirror.Fetch(ctx); err != nil {
		return fmt.Errorf("fetching mirror: %w", err)
	}

	// Only after the fetch can the target be resolved; a webhook can arrive
	// before the objects are reachable locally.
	if !mirror.HasCommit(ctx, target) {
		return fmt.Errorf("target commit %s not present after fetch", target)
	}

	var stats *indexer.Stats
	if repo.IndexedCommit == nil || *repo.IndexedCommit == "" {
		stats, err = s.indexer.IndexCommit(ctx, repo, target)
	} else {
		stats, err = s.indexer.IncrementalSync(ctx, repo, *repo.IndexedCommit, target)
	}
	if err != nil {
		return err
	}

	// The fencing check immediately before the checkpoint is what prevents a
	// superseded worker from claiming work it may not have completed (9.2).
	if err := lock.Valid(ctx); err != nil {
		return fmt.Errorf("refusing to advance checkpoint: %w", err)
	}
	if err := s.reg.AdvanceCheckpoint(ctx, repositoryID, target); err != nil {
		return err
	}

	slog.Info("checkpoint advanced", "repository", repo.FullName(),
		"commit", target, "files_indexed", stats.FilesIndexed)
	return nil
}

// handleSchema summarizes node labels and relationship types, globally or for
// one repository.
func (s *Server) handleSchema(c *gin.Context) {
	graphID, scopeName := "", ""
	if id := c.Param("id"); id != "" {
		repo, err := s.reg.Get(c.Request.Context(), id)
		if err != nil {
			s.respondRepoError(c, err)
			return
		}
		graphID = indexer.RepositoryGraphID(repo)
		scopeName = repo.FullName()
	}

	summary, err := s.reader.SchemaSummary(c.Request.Context(), graphID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	// Report the scope as the caller named it. The reader only knows the
	// internal graph ID, which means nothing to a reader of the dashboard.
	if scopeName != "" {
		summary.Scope = scopeName
	}
	c.JSON(http.StatusOK, summary)
}

// handleRepositorySummaries returns per-repository totals for the dashboard.
func (s *Server) handleRepositorySummaries(c *gin.Context) {
	summaries, err := s.reader.RepositorySummaries(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if summaries == nil {
		summaries = []graphpkg.RepositorySummary{}
	}

	// Attach the registry UUID, which the graph has no knowledge of. Without it
	// a caller holding a repository from /repositories cannot join these rows to
	// it, since the two identifiers look nothing alike.
	repos, err := s.reg.List(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	byGraphID := map[string]string{}
	for _, repo := range repos {
		byGraphID[indexer.RepositoryGraphID(repo)] = repo.ID
	}
	for i := range summaries {
		summaries[i].RepositoryID = byGraphID[summaries[i].GraphID]
	}
	c.JSON(http.StatusOK, gin.H{"repositories": summaries, "count": len(summaries)})
}

// handleTopology returns the full scoped subgraph for rendering.
//
// Symbols are included by default: at portfolio scale the whole graph is small
// enough to draw, and hiding it behind expansion made the view feel empty.
func (s *Server) handleTopology(c *gin.Context) {
	opts := graphpkg.TopologyOptions{
		IncludeSymbols:  true,
		IncludeDocs:     true,
		IncludeExternal: true,
	}

	if id := c.Param("id"); id != "" {
		repo, err := s.reg.Get(c.Request.Context(), id)
		if err != nil {
			s.respondRepoError(c, err)
			return
		}
		opts.RepositoryID = indexer.RepositoryGraphID(repo)
	}
	if c.Query("symbols") == "false" {
		opts.IncludeSymbols = false
	}
	if c.Query("docs") == "false" {
		opts.IncludeDocs = false
	}
	if c.Query("external") == "false" {
		opts.IncludeExternal = false
	}
	if v := c.Query("max"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			opts.MaxNodes = n
		}
	}

	proj, err := s.reader.Topology(c.Request.Context(), opts)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, proj)
}

// handleDeleteRepository deregisters a repository and removes everything
// derived from it: its subgraph, its rows, and its mirror.
//
// The order matters. The graph goes first because it is the only store whose
// cleanup can fail in a way worth reporting — once the registry row is gone the
// repository is unreachable through the API, and an orphaned subgraph would
// keep answering queries with no way to remove it.
func (s *Server) handleDeleteRepository(c *gin.Context) {
	ctx := c.Request.Context()

	repo, err := s.reg.Get(ctx, c.Param("id"))
	if err != nil {
		s.respondRepoError(c, err)
		return
	}

	if err := s.reader.DeleteRepositoryGraph(ctx, indexer.RepositoryGraphID(repo)); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"error": "removing graph: " + err.Error(),
		})
		return
	}

	// Cascades to sync jobs, locks and search documents.
	if err := s.reg.Delete(ctx, repo.ID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	// The mirror is a cache, so a failure here is logged rather than returned:
	// the repository is already deregistered and retrying the call would now
	// 404. A stale directory costs disk, not correctness.
	if path := s.cfg.RepoMirrorPath(repo.ID); path != "" {
		if err := os.RemoveAll(path); err != nil {
			slog.Error("removing mirror after deregistration",
				"repository", repo.FullName(), "path", path, "err", err)
		}
	}

	slog.Info("repository deregistered", "repository", repo.FullName(), "id", repo.ID)
	c.JSON(http.StatusOK, gin.H{
		"deleted":    repo.ID,
		"repository": repo.FullName(),
	})
}

func (s *Server) respondRepoError(c *gin.Context, err error) {
	if errors.Is(err, registry.ErrNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"error": "repository not registered"})
		return
	}
	// A malformed UUID surfaces as a pg cast error; report it as a bad request
	// rather than a server fault.
	if strings.Contains(err.Error(), "invalid input syntax for type uuid") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid repository id"})
		return
	}
	c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
}
