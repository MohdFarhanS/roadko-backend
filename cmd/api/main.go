package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/roadko/roadko-backend/internal/auth"
	"github.com/roadko/roadko-backend/internal/billing"
	"github.com/roadko/roadko-backend/internal/config"
	"github.com/roadko/roadko-backend/internal/handler"
	"github.com/roadko/roadko-backend/internal/mailer"
	"github.com/roadko/roadko-backend/internal/migrate"
	"github.com/roadko/roadko-backend/internal/repository/postgres"
	"github.com/roadko/roadko-backend/internal/service"
	"github.com/roadko/roadko-backend/internal/storage"
	"github.com/roadko/roadko-backend/internal/worker"
	"github.com/roadko/roadko-backend/migrations"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		slog.Error("failed to load configuration", slog.String("error", err.Error()))
		os.Exit(1)
	}

	logger := newLogger(cfg.AppEnv)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	db, err := postgres.New(ctx, cfg.DatabaseURL, cfg.DBMaxConns, cfg.DBMinConns)
	if err != nil {
		logger.Error("failed to connect to PostgreSQL", slog.String("error", err.Error()))
		os.Exit(1)
	}
	defer db.Close()

	if cfg.AutoMigrate {
		runner, err := migrate.NewRunner(db.Pool(), migrations.Files)
		if err != nil {
			logger.Error("failed to initialize migration runner", slog.String("error", err.Error()))
			os.Exit(1)
		}
		applied, err := runner.Up(ctx)
		if err != nil {
			logger.Error("failed to apply database migrations", slog.String("error", err.Error()))
			os.Exit(1)
		}
		logger.Info("database migrations complete", slog.Int("applied", applied))
	}

	tokenManager, err := auth.NewTokenManager(cfg.SessionSecret, cfg.SessionTTL)
	if err != nil {
		logger.Error("failed to initialize token manager", slog.String("error", err.Error()))
		os.Exit(1)
	}

	userRepo := postgres.NewUserRepo(db.Pool())
	magicLinkRepo := postgres.NewMagicLinkRepo(db.Pool())
	workspaceRepo := postgres.NewWorkspaceRepo(db.Pool())
	boardRepo := postgres.NewBoardRepo(db.Pool())
	postRepo := postgres.NewPostRepo(db.Pool())
	commentRepo := postgres.NewCommentRepo(db.Pool())
	changelogRepo := postgres.NewChangelogRepo(db.Pool())
	attachmentRepo := postgres.NewAttachmentRepo(db.Pool())
	jobRepo := postgres.NewJobRepo(db.Pool())
	billingRepo := postgres.NewBillingRepo(db.Pool())

	var objectStore storage.ObjectStore
	var localUploadsDir string
	if cfg.R2Configured() {
		r2Store, err := storage.NewR2Store(ctx, storage.R2Config{
			AccountID:       cfg.R2AccountID,
			AccessKeyID:     cfg.R2AccessKeyID,
			SecretAccessKey: cfg.R2SecretAccessKey,
			BucketName:      cfg.R2BucketName,
			PublicBaseURL:   cfg.R2PublicBaseURL,
		})
		if err != nil {
			logger.Error("failed to initialize Cloudflare R2 store", slog.String("error", err.Error()))
			os.Exit(1)
		}
		objectStore = r2Store
		logger.Info("media storage driver initialized", slog.String("driver", "cloudflare_r2"), slog.String("bucket", cfg.R2BucketName))
	} else {
		localStore, err := storage.NewLocalStore(cfg.LocalUploadDir, cfg.APIBaseURL+"/uploads")
		if err != nil {
			logger.Error("failed to initialize local upload store", slog.String("error", err.Error()))
			os.Exit(1)
		}
		objectStore = localStore
		if cfg.AppEnv != "production" {
			localUploadsDir = localStore.BaseDir()
		}
		logger.Info("media storage driver initialized", slog.String("driver", "local_disk"), slog.String("dir", localStore.BaseDir()))
	}

	emailDriver := mailer.New(cfg.ResendAPIKey, cfg.EmailFrom, cfg.AppEnv, logger)
	googleVerifier := auth.NewHTTPGoogleVerifier(cfg.GoogleClientID, nil)

	authService := service.NewAuthService(service.AuthServiceDeps{
		Users:          userRepo,
		MagicLinks:     magicLinkRepo,
		Workspaces:     workspaceRepo,
		Tokens:         tokenManager,
		GoogleVerifier: googleVerifier,
		Mailer:         emailDriver,
		AppBaseURL:     cfg.AppBaseURL,
		MagicLinkTTL:   cfg.MagicLinkTTL,
	})
	workspaceService := service.NewWorkspaceService(workspaceRepo, boardRepo)
	domainService := service.NewDomainService(workspaceRepo, service.NetDNSResolver{}, cfg.PrimaryDomain, cfg.CustomDomainCNAMETarget)
	postService := service.NewPostService(workspaceRepo, postRepo, commentRepo)
	changelogService := service.NewChangelogService(workspaceRepo, changelogRepo).WithPrimaryDomain(cfg.PrimaryDomain)
	uploadService := service.NewUploadService(workspaceRepo, attachmentRepo, objectStore)
	unsubscribeService := service.NewUnsubscribeService(tokenManager, jobRepo)

	paddlePrices := billing.PriceCatalog{
		ProMonthly:    cfg.PaddlePriceProMonthly,
		ProYearly:     cfg.PaddlePriceProYearly,
		GrowthMonthly: cfg.PaddlePriceGrowthMonthly,
		GrowthYearly:  cfg.PaddlePriceGrowthYearly,
	}
	var paddleClient billing.CheckoutClient
	switch {
	case cfg.PaddleAPIKey != "":
		paddleClient = billing.NewHTTPPaddleClient(cfg.PaddleAPIBaseURL, cfg.PaddleAPIKey, nil)
		logger.Info("billing driver initialized", slog.String("driver", "paddle_api"), slog.String("paddle_env", cfg.PaddleEnv))
	case cfg.AppEnv != "production":
		paddlePrices = paddlePrices.WithDevFallbacks()
		paddleClient = billing.NewDevMockPaddleClient(cfg.AppBaseURL)
		logger.Info("billing driver initialized", slog.String("driver", "paddle_dev_mock"), slog.String("paddle_env", cfg.PaddleEnv))
	default:
		paddleClient = billing.UnconfiguredPaddleClient{}
		logger.Warn("billing driver unconfigured in production: set PADDLE_API_KEY and price IDs to enable checkout")
	}

	billingService := service.NewBillingService(service.BillingServiceDeps{
		Workspaces:    workspaceRepo,
		Billing:       billingRepo,
		Client:        paddleClient,
		Prices:        paddlePrices,
		PaddleEnv:     cfg.PaddleEnv,
		WebhookSecret: cfg.PaddleWebhookSecret,
		AppBaseURL:    cfg.AppBaseURL,
	})

	router := handler.NewRouter(handler.RouterDeps{
		Logger:             logger,
		DB:                 db,
		CORSAllowedOrigins: cfg.CORSAllowedOrigins,
		Tokens:             tokenManager,
		AuthService:        authService,
		WorkspaceService:   workspaceService,
		DomainService:      domainService,
		PostService:        postService,
		ChangelogService:   changelogService,
		UploadService:      uploadService,
		UnsubscribeService: unsubscribeService,
		BillingService:     billingService,
		LocalUploadsDir:    localUploadsDir,
	})

	var workerWG sync.WaitGroup
	if cfg.WorkerEnabled {
		emailWorker := worker.New(worker.Options{
			Jobs:         jobRepo,
			Mailer:       emailDriver,
			Tokens:       tokenManager,
			AppBaseURL:   cfg.AppBaseURL,
			APIBaseURL:   cfg.APIBaseURL,
			Logger:       logger,
			PollInterval: cfg.WorkerPollInterval,
			Concurrency:  cfg.WorkerConcurrency,
		})
		workerWG.Add(1)
		go func() {
			defer workerWG.Done()
			emailWorker.Run(ctx)
		}()
	}

	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           router,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       cfg.ReadTimeout,
		WriteTimeout:      cfg.WriteTimeout,
		IdleTimeout:       cfg.IdleTimeout,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("starting RoadKo API server",
			slog.String("env", cfg.AppEnv),
			slog.String("addr", srv.Addr),
		)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case <-ctx.Done():
		logger.Info("shutdown signal received")
	case err := <-errCh:
		logger.Error("server error", slog.String("error", err.Error()))
		stop()
		workerWG.Wait()
		os.Exit(1)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("graceful shutdown failed", slog.String("error", err.Error()))
		workerWG.Wait()
		os.Exit(1)
	}
	workerWG.Wait()
	logger.Info("RoadKo API server stopped cleanly")
}

func newLogger(appEnv string) *slog.Logger {
	opts := &slog.HandlerOptions{Level: slog.LevelInfo}
	if appEnv == "production" {
		return slog.New(slog.NewJSONHandler(os.Stdout, opts))
	}
	return slog.New(slog.NewTextHandler(os.Stdout, opts))
}
