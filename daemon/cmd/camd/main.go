package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/pvmarcon/cam/daemon/internal/ppcs"
	"github.com/pvmarcon/cam/daemon/internal/web"
)

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func main() {
	var (
		addr       = flag.String("addr", envOr("CAM_ADDR", ":47831"), "HTTP listen address")
		bindIP     = flag.String("bind-ip", envOr("CAM_BIND_IP", ""), "Optional local IPv4 interface to bind UDP discovery")
		cameraIP   = flag.String("camera-ip", envOr("CAM_IP", ""), "Optional target camera IP filter")
		cameraDID  = flag.String("camera-did", envOr("CAM_DID", ""), "Optional target camera DID filter")
		password   = flag.String("password", envOr("CAM_PASSWORD", ""), "Camera password (empty by default)")
		cameraName = flag.String("name", envOr("CAM_NAME", "Porta da frente"), "Display name for camera")
		userIDStr  = flag.String("user-id", envOr("CAM_USER_ID", "0"), "Optional PPCS user ID")
	)
	flag.Parse()

	userID, _ := strconv.ParseUint(*userIDStr, 10, 32)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	mgr := ppcs.NewManager(ppcs.Config{
		BindIP:    *bindIP,
		CameraIP:  *cameraIP,
		CameraDID: *cameraDID,
		Password:  *password,
		UserID:    uint32(userID),
	})

	go mgr.Run(ctx)

	srv := web.NewServer(mgr, *cameraName)
	httpSrv := &http.Server{
		Addr:              *addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}

	go func() {
		log.Printf("[camd] listening on http://localhost%s (name=%q)", *addr, *cameraName)
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("[camd] http server error: %v", err)
		}
	}()

	<-ctx.Done()
	log.Printf("[camd] shutting down gracefully...")

	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutCtx)
}
