package handler

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"

	appmw "github.com/roadko/roadko-backend/internal/middleware"
	"github.com/roadko/roadko-backend/internal/repository"
)

// RouterDeps contains dependencies wired into the root HTTP router.
type RouterDeps struct {
	Logger             *slog.Logger
	DB                 repository.HealthChecker
	CORSAllowedOrigins []string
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

	healthHandler := NewHealthHandler(deps.DB)

	r.Route("/api/v1", func(r chi.Router) {
		r.Get("/health", healthHandler.Health)
	})

	return r
}
