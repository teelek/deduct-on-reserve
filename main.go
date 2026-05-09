package main

import (
	"context"
	_ "embed"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/mm-fund/poc-redis/handlers"
	redisclient "github.com/mm-fund/poc-redis/redis"
)

//go:embed web/demo/index.html
var demoHTML []byte

func main() {
	addr := getenv("HTTP_ADDR", ":8080")

	rdb, err := redisclient.NewClient()
	if err != nil {
		log.Fatalf("redis: %v", err)
	}
	log.Printf("ttl: reserve=%ds rollback-buffer=%ds rollback-key=%ds",
		rdb.ReserveTTL(), rdb.RollbackTTLBuffer(),
		rdb.ReserveTTL()+rdb.RollbackTTLBuffer())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := rdb.LoadScripts(context.Background()); err != nil {
		log.Fatalf("load lua: %v", err)
	}
	rdb.StartExpiryRollback(ctx)

	h := handlers.NewFundHandlers(rdb)

	gin.SetMode(gin.ReleaseMode)
	router := gin.New()
	router.Use(gin.Recovery(), gin.Logger())

	router.GET("/health", h.Health)
	router.GET("/api/v1/config", h.Config)
	router.PATCH("/api/v1/config", h.PatchConfig)
	router.GET("/", func(c *gin.Context) {
		c.Data(http.StatusOK, "text/html; charset=utf-8", demoHTML)
	})

	api := router.Group("/api/v1/fund")
	api.GET("/pending-reservations", h.ListPendingReservations)
	api.GET("/:fund_code/inventory", h.Inventory)
	api.POST("/:fund_code/inventory/add", h.AddInventory)
	api.GET("/:fund_code/key-ttls", h.KeyTTLs)
	api.POST("/:fund_code/reserve", h.Reserve)
	api.POST("/confirm", h.Confirm)
	api.POST("/cancel", h.Cancel)

	srv := &http.Server{
		Addr:              addr,
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      60 * time.Second,
	}

	go func() {
		log.Printf("listening on %s", addr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("http: %v", err)
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit
	log.Println("shutting down")
	cancel()

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("shutdown: %v", err)
	}
}

func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
