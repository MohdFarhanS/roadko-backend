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
	DomainService      *service.DomainService
	PostService        *service.PostService
	ChangelogService   *service.ChangelogService
	UploadService      *service.UploadService
	UnsubscribeService *service.UnsubscribeService
	BillingService     *service.BillingService
	LocalUploadsDir    string
	MagicLinkLimiter   *appmw.RateLimiter
	PublicLimiter      *appmw.RateLimiter
	AuthLimiter        *appmw.RateLimiter
	WebhookLimiter     *appmw.RateLimiter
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
	authLimiter := deps.AuthLimiter
	if authLimiter == nil {
		authLimiter = appmw.NewRateLimiter(120, time.Minute)
	}
	webhookLimiter := deps.WebhookLimiter
	if webhookLimiter == nil {
		webhookLimiter = appmw.NewRateLimiter(120, time.Minute)
	}

	healthHandler := NewHealthHandler(deps.DB)

	if deps.LocalUploadsDir != "" {
		fileServer := http.StripPrefix("/uploads/", http.FileServer(http.Dir(deps.LocalUploadsDir)))
		r.Get("/uploads/*", func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Content-Security-Policy", "default-src 'none'")
			fileServer.ServeHTTP(w, req)
		})
	}

	r.Route("/api/v1", func(r chi.Router) {
		r.Get("/health", healthHandler.Health)

		if deps.AuthService != nil {
			authHandler := NewAuthHandler(deps.AuthService, deps.Logger)
			r.Route("/auth", func(r chi.Router) {
				r.With(magicLimiter.Middleware()).Post("/magic-link", authHandler.RequestMagicLink)
				r.Post("/verify", authHandler.VerifyMagicLink)
				r.Post("/google", authHandler.GoogleAuth)
			})

			r.With(appmw.RequireAuth(deps.Tokens), authLimiter.UserOrIPMiddleware()).Get("/me", authHandler.Me)
		}

		if deps.WorkspaceService != nil || deps.DomainService != nil || deps.PostService != nil || deps.ChangelogService != nil || deps.UnsubscribeService != nil {
			r.Route("/public", func(r chi.Router) {
				r.Use(publicLimiter.Middleware())
				r.Use(appmw.OptionalAuth(deps.Tokens))

				if deps.DomainService != nil {
					domainHandler := NewDomainHandler(deps.DomainService, deps.Logger)
					r.Get("/resolve-host", domainHandler.ResolveHost)
				}
				if deps.WorkspaceService != nil {
					boardHandler := NewBoardHandler(deps.WorkspaceService, deps.Logger)
					r.Get("/workspaces/{slug}/boards", boardHandler.ListPublic)
				}
				if deps.PostService != nil {
					postHandler := NewPostHandler(deps.PostService, deps.Logger)
					r.Get("/workspaces/{slug}/posts", postHandler.ListPublic)
					r.Get("/workspaces/{slug}/posts/similar", postHandler.FindSimilar)
					r.Get("/workspaces/{slug}/posts/{postSlug}", postHandler.GetPublicDetail)
					r.Get("/workspaces/{slug}/roadmap", postHandler.GetPublicRoadmap)
				}
				if deps.ChangelogService != nil {
					clHandler := NewChangelogHandler(deps.ChangelogService, deps.Logger)
					r.Get("/workspaces/{slug}/widget", clHandler.GetPublicWidget)
					r.Get("/workspaces/{slug}/changelogs", clHandler.ListPublic)
					r.Get("/workspaces/{slug}/changelogs/{changelogSlug}", clHandler.GetPublicDetail)
				}
				if deps.UnsubscribeService != nil {
					unsubHandler := NewUnsubscribeHandler(deps.UnsubscribeService, deps.Logger)
					r.Get("/unsubscribe", unsubHandler.Unsubscribe)
				}
			})
		}

		if deps.BillingService != nil {
			billingHandler := NewBillingHandler(deps.BillingService, deps.Logger)
			r.Route("/webhooks", func(r chi.Router) {
				r.Use(webhookLimiter.Middleware())
				r.Post("/paddle", billingHandler.HandlePaddleWebhook)
			})
		}

		if deps.WorkspaceService != nil || deps.DomainService != nil || deps.PostService != nil || deps.ChangelogService != nil || deps.UploadService != nil || deps.BillingService != nil {
			r.Group(func(r chi.Router) {
				r.Use(appmw.RequireAuth(deps.Tokens))
				r.Use(authLimiter.UserOrIPMiddleware())

				if deps.WorkspaceService != nil {
					wsHandler := NewWorkspaceHandler(deps.WorkspaceService, deps.Logger)
					r.Post("/workspaces", wsHandler.Create)
				}

				r.Route("/workspaces/{wid}", func(r chi.Router) {
					if deps.WorkspaceService != nil {
						wsHandler := NewWorkspaceHandler(deps.WorkspaceService, deps.Logger)
						boardHandler := NewBoardHandler(deps.WorkspaceService, deps.Logger)
						r.Get("/", wsHandler.Get)
						r.Patch("/", wsHandler.Update)
						r.Get("/boards", boardHandler.List)
						r.Post("/boards", boardHandler.Create)
						r.Patch("/boards/{bid}", boardHandler.Update)
						r.Delete("/boards/{bid}", boardHandler.Delete)
					}
					if deps.DomainService != nil {
						domainHandler := NewDomainHandler(deps.DomainService, deps.Logger)
						r.Patch("/domain", domainHandler.ConfigureCustomDomain)
					}
					if deps.UploadService != nil {
						uploadHandler := NewUploadHandler(deps.UploadService, deps.Logger)
						r.Post("/uploads", uploadHandler.Upload)
					}
					if deps.PostService != nil {
						postHandler := NewPostHandler(deps.PostService, deps.Logger)
						r.Get("/posts", postHandler.ListAdmin)
						r.Post("/posts", postHandler.Create)
						r.Get("/posts/{pid}", postHandler.GetAdminDetail)
						r.Patch("/posts/{pid}", postHandler.UpdateAdmin)
						r.Delete("/posts/{pid}", postHandler.Delete)
						r.Put("/posts/{pid}/vote", postHandler.Upvote)
						r.Delete("/posts/{pid}/vote", postHandler.Unvote)
						r.Post("/posts/{pid}/comments", postHandler.CreateComment)
						r.Post("/posts/{pid}/merge", postHandler.Merge)
					}
					if deps.ChangelogService != nil {
						clHandler := NewChangelogHandler(deps.ChangelogService, deps.Logger)
						r.Get("/changelogs", clHandler.ListAdmin)
						r.Post("/changelogs", clHandler.Create)
						r.Get("/changelogs/{cid}", clHandler.GetAdminDetail)
						r.Patch("/changelogs/{cid}", clHandler.Update)
						r.Delete("/changelogs/{cid}", clHandler.Delete)
					}
					if deps.BillingService != nil {
						billingHandler := NewBillingHandler(deps.BillingService, deps.Logger)
						r.Get("/billing", billingHandler.GetBilling)
						r.Post("/billing/checkout", billingHandler.CreateCheckout)
					}
				})
			})
		}
	})

	return r
}
