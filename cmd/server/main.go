package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"
	docker "github.com/moby/moby/client"

	"kosmikpod/internal/admin"
	"kosmikpod/internal/ai"
	"kosmikpod/internal/auth"
	"kosmikpod/internal/config"
	"kosmikpod/internal/containers"
	"kosmikpod/internal/database"
	"kosmikpod/internal/health"
	"kosmikpod/internal/wallet"
	"kosmikpod/migrations"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("load config: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pgPool, err := database.NewPostgres(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("connect postgres: %v", err)
	}
	defer pgPool.Close()

	if err := database.RunMigrations(ctx, pgPool, migrations.FS); err != nil {
		log.Fatalf("run migrations: %v", err)
	}
	log.Println("database migrations applied")

	redisClient, err := database.NewRedis(ctx, cfg.RedisURL)
	if err != nil {
		log.Fatalf("connect redis: %v", err)
	}
	defer func() { _ = redisClient.Close() }()

	var dockerCheck health.Checker
	dockerClient, derr := docker.New(docker.FromEnv)
	if derr != nil {
		log.Printf("warning: docker client init failed (container deploy disabled until daemon available): %v", derr)
	} else {
		defer func() { _ = dockerClient.Close() }()
		dockerCheck = func(probeCtx context.Context) error {
			_, perr := dockerClient.Ping(probeCtx, docker.PingOptions{})
			return perr
		}
	}

	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.RealIP)
	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer)
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins:   cfg.CORSAllowedOrigins,
		AllowedMethods:   []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		AllowedHeaders:   []string{"Accept", "Authorization", "Content-Type", "X-Api-Key"},
		ExposedHeaders:   []string{"Link", "X-KosmikPod-Provider", "X-KosmikPod-Mode", "X-KosmikPod-Cost-IDR", "X-KosmikPod-Balance-After"},
		AllowCredentials: true,
		MaxAge:           300,
	}))

	healthHandler := health.NewHandler(
		func(probeCtx context.Context) error { return pgPool.Ping(probeCtx) },
		func(probeCtx context.Context) error { return redisClient.Ping(probeCtx).Err() },
		dockerCheck,
	)
	r.Get("/health", healthHandler.ServeHTTP)

	tokenManager := auth.NewTokenManager(cfg.JWTSecret, 24*time.Hour)
	authService := auth.NewService(pgPool, redisClient, tokenManager)
	authHandler := auth.NewHandler(authService, tokenManager)

	if cfg.SeedDemoAccounts {
		if err := authService.EnsureSeedAccount(ctx, "Admin KosmikPod", cfg.DemoAdminEmail, cfg.DemoAdminPassword, "admin", 500_000); err != nil {
			log.Fatalf("seed admin account: %v", err)
		}
		if err := authService.EnsureSeedAccount(ctx, "User Demo KosmikPod", cfg.DemoUserEmail, cfg.DemoUserPassword, "user", 100_000); err != nil {
			log.Fatalf("seed user account: %v", err)
		}
		log.Printf("demo accounts ready (admin=%s, user=%s)", cfg.DemoAdminEmail, cfg.DemoUserEmail)
	}

	r.Route("/api/auth", func(ar chi.Router) {
		ar.Post("/register", authHandler.Register)
		ar.Post("/login", authHandler.Login)
		ar.Group(func(protected chi.Router) {
			protected.Use(authHandler.RequireAuth)
			protected.Post("/logout", authHandler.Logout)
			protected.Get("/me", authHandler.Me)
		})
	})

	var payProvider wallet.PaymentProvider = wallet.LocalMockPaymentProvider{}
	allowLocalSim := cfg.AppEnv == "development" && cfg.SumopodPayAPIKey == ""
	if cfg.SumopodPayAPIKey != "" {
		payProvider = wallet.NewSumopodClient(cfg.SumopodPayBaseURL, cfg.SumopodPayAPIKey)
	} else {
		log.Println("info: SUMOPOD_PAY_API_KEY belum diisi; menggunakan mode simulasi QRIS lokal (development)")
	}
	walletService := wallet.NewService(pgPool, payProvider, cfg.SumopodPayWebhookSecret, cfg.SumopodPayWebhookToken, allowLocalSim)
	walletHandler := wallet.NewHandler(walletService)

	r.Post("/api/webhooks/sumopod-pay", walletHandler.SumopodWebhook)
	r.Group(func(protected chi.Router) {
		protected.Use(authHandler.RequireAuth)
		protected.Get("/api/wallet", walletHandler.GetWallet)
		protected.Post("/api/topups", walletHandler.CreateTopup)
		protected.Get("/api/topups/{orderID}", walletHandler.GetTopup)
		if allowLocalSim {
			protected.Post("/api/topups/{orderID}/simulate-paid", walletHandler.SimulateTopupPaid)
		}
	})

	adminHandler := admin.NewHandler(pgPool)
	r.Route("/api/admin", func(ar chi.Router) {
		ar.Use(authHandler.RequireAuth)
		ar.Use(authHandler.RequireAdmin)
		ar.Get("/overview", adminHandler.Overview)
	})

	aiAllowLocalMock := cfg.AppEnv == "development"
	aiRouter := ai.NewGatewayRouter(cfg.GroqAPIKey, cfg.GeminiAPIKey, cfg.OpenRouterAPIKey, aiAllowLocalMock)
	aiService := ai.NewService(pgPool, aiRouter, cfg.GroqAPIKey, cfg.GeminiAPIKey, cfg.OpenRouterAPIKey, aiAllowLocalMock)
	aiHandler := ai.NewHandler(aiService)

	r.Get("/v1/models", aiHandler.ListOpenAIModels)
	r.Post("/v1/chat/completions", aiHandler.OpenAIChatCompletions)
	r.Route("/api/ai", func(ar chi.Router) {
		ar.Use(authHandler.RequireAuth)
		ar.Get("/overview", aiHandler.GetOverview)
		ar.Post("/keys", aiHandler.CreateKey)
		ar.Delete("/keys/{keyID}", aiHandler.RevokeKey)
		ar.Post("/chat", aiHandler.PlaygroundChat)
	})

	dockerRuntime := containers.NewDockerRuntime(dockerClient)
	containerService := containers.NewService(pgPool, dockerRuntime, cfg.PublicContainerURL)
	containerHandler := containers.NewHandler(containerService)

	r.Group(func(protected chi.Router) {
		protected.Use(authHandler.RequireAuth)
		protected.Get("/api/containers/overview", containerHandler.GetOverview)
		protected.Post("/api/containers", containerHandler.Deploy)
		protected.Post("/api/containers/{id}/start", containerHandler.Start)
		protected.Post("/api/containers/{id}/stop", containerHandler.Stop)
		protected.Get("/api/containers/{id}/logs", containerHandler.Logs)
		protected.Delete("/api/containers/{id}", containerHandler.Delete)
	})

	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           r,
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		log.Printf("KOSMIKPOD backend listening on http://localhost:%s (%s)", cfg.Port, cfg.AppEnv)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("server error: %v", err)
		}
	}()

	<-ctx.Done()
	log.Println("shutting down server...")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("graceful shutdown error: %v", err)
	}
}
