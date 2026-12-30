package handler

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"

	"github.com/roadko/roadko-backend/internal/auth"
	appmw "github.com/roadko/roadko-backend/internal/middleware"
	"github.com/roadko/roadko-backend/internal/repository"
	"github.com/roadko/roadko-backend/internal/service"
)

// RouterDeps contains dependencies wired into the root HTTP router.
type RouterDeps struct {
	Logger             *slog.Logger
	DB                 repository.HealthChecker
	CORSAllowedOrigins []string
	Tokens             *auth.TokenManager
	AuthService        *service.AuthService
	WorkspaceService   *service.WorkspaceService
	MagicLinkLimiter   *appmw.RateLimiter
	PublicLimiter      *appmw.RateLimiter
}

// NewRouter constructs the chi/v5 router with core middleware and /api/v1 routes.
func NewRouter(deps RouterDeps) chi.Router {
	r := chi.NewRouter()

	r.Use(chimw.RequestID)
	r.Use(chimw.ClientIPFromRemoteAddr)
	r.Use(chimw.CleanPath)
	r.Use(appmw.RequestLogger(deps.Logger))
	r.Use(chimw.Recoverer)
	r.Use(chimw.Timeout(30 * time.Second))
	r.Use(appmw.CORS(deps.CORSAllowedOrigins))

	r.NotFound(func(w http.ResponseWriter, _ *http.Request) {
		WriteError(w, http.StatusNotFound, "not_found", "The requested endpoint does not exist")
	})
	r.MethodNotAllowed(func(w http.ResponseWriter, _ *http.Request) {
		WriteError(w, http.StatusMethodNotAllowed, "method_not_allowed", "HTTP method is not allowed for this endpoint")
	})

	magicLimiter := deps.MagicLinkLimiter
	if magicLimiter == nil {
		magicLimiter = appmw.NewRateLimiter(5, time.Minute)
	}
	publicLimiter := deps.PublicLimiter
	if publicLimiter == nil {
		publicLimiter = appmw.NewRateLimiter(60, time.Minute)
	}

	healthHandler := NewHealthHandler(deps.DB)

	r.Route("/api/v1", func(r chi.Router) {
		r.Get("/health", healthHandler.Health)

		if deps.AuthService != nil {
			authHandler := NewAuthHandler(deps.AuthService, deps.Logger)
			r.Route("/auth", func(r chi.Router) {
				r.With(magicLimiter.Middleware()).Post("/magic-link", authHandler.RequestMagicLink)
				r.Post("/verify", authHandler.VerifyMagicLink)
				r.Post("/google", authHandler.GoogleAuth)
			})

			r.With(appmw.RequireAuth(deps.Tokens)).Get("/me", authHandler.Me)
		}

		if deps.WorkspaceService != nil {
			wsHandler := NewWorkspaceHandler(deps.WorkspaceService, deps.Logger)
			boardHandler := NewBoardHandler(deps.WorkspaceService, deps.Logger)

			r.Route("/public", func(r chi.Router) {
				r.Use(publicLimiter.Middleware())
				r.Get("/workspaces/{slug}/boards", boardHandler.ListPublic)
			})

			r.Group(func(r chi.Router) {
				r.Use(appmw.RequireAuth(deps.Tokens))
				r.Post("/workspaces", wsHandler.Create)
				r.Route("/workspaces/{wid}", func(r chi.Router) {
					r.Get("/", wsHandler.Get)
					r.Patch("/", wsHandler.Update)
					r.Get("/boards", boardHandler.List)
					r.Post("/boards", boardHandler.Create)
					r.Patch("/boards/{bid}", boardHandler.Update)
					r.Delete("/boards/{bid}", boardHandler.Delete)
				})
			})
		}
	})

	return r
}
