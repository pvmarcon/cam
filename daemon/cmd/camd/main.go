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
	"github.com/pvmarcon/cam/daemon/internal/recorder"
	"github.com/pvmarcon/cam/daemon/internal/store"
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
		dataDir    = flag.String("data-dir", envOr("CAM_DATA_DIR", "./data"), "Directory for clips, presets, soundboard and alert config")
		ringSecStr = flag.String("ring-sec", envOr("CAM_RING_SEC", "30"), "Rolling RAM ring buffer length in seconds")
		userIDStr  = flag.String("user-id", envOr("CAM_USER_ID", "0"), "Optional PPCS user ID")
	)
	flag.Parse()

	userID, _ := strconv.ParseUint(*userIDStr, 10, 32)
	ringSec, _ := strconv.Atoi(*ringSecStr)
	if ringSec < 5 {
		ringSec = 30
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	st := store.New(*dataDir)
	ring := recorder.NewRingBuffer(st.ClipsDir(), time.Duration(ringSec)*time.Second, 50)
	alerts := recorder.NewAlertManager(st, ring, *cameraName)

	mgr := ppcs.NewManager(ppcs.Config{
		BindIP:    *bindIP,
		CameraIP:  *cameraIP,
		CameraDID: *cameraDID,
		Password:  *password,
		UserID:    uint32(userID),
	})
	mgr.SetOnPTZMove(alerts.SuppressFor)

	// Background video observer feeding both the 30s Ring Buffer and VBR Motion Detector.
	go func() {
		videoCh, unsub := mgr.SubscribeVideo()
		defer unsub()
		for {
			select {
			case <-ctx.Done():
				return
			case frame := <-videoCh:
				if stInfo := mgr.Status().Stream; stInfo != nil && stInfo.Width > 0 && stInfo.Height > 0 {
					alerts.SetVideoSize(uint16(stInfo.Width), uint16(stInfo.Height))
				}
				ring.Push(frame)
				alerts.ObserveFrame(frame)
			}
		}
	}()

	go mgr.Run(ctx)

	srv := web.NewServer(mgr, st, ring, alerts, *cameraName)
	httpSrv := &http.Server{
		Addr:              *addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}

	go func() {
		log.Printf("[camd] listening on http://localhost%s (name=%q data=%q ring=%ds)", *addr, *cameraName, *dataDir, ringSec)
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
