package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"google.golang.org/grpc"

	"github.com/tidert/tidert/runtime/internal/infrastructure/embeddings"
	"github.com/tidert/tidert/runtime/internal/infrastructure/worker"
)

func main() {
	hs, err := worker.ReadEnvHandshake()
	if err != nil {
		fmt.Fprintf(os.Stderr, "worker-embeddings: bad handshake: %v\n", err)
		os.Exit(2)
	}

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	mgr := embeddings.NewManager(modelsBaseDir(), embedMode(), quantized(), log)
	defer mgr.Close()

	// The worker serves at once and loads models on first use, so a model that downloads for minutes never holds
	// its start (and never trips the start timeout). The models named in TIDE_EMBED_PRELOAD are loaded right away
	// in the background, so they are ready by the first request.
	for _, model := range preload() {
		go func(model string) {
			if _, _, _, err := mgr.Embed(context.Background(), model, "", []string{"warm up"}, true); err != nil {
				fmt.Fprintf(os.Stderr, "worker-embeddings: preload %s: %v\n", model, err)
				return
			}
			fmt.Fprintf(os.Stderr, "worker-embeddings: mode=%s model %s ready\n", embedMode(), model)
		}(model)
	}

	svc := embeddings.NewServer(mgr)

	bindAddr := os.Getenv("TIDE_WORKER_BIND")
	if bindAddr == "" {
		bindAddr = "127.0.0.1:0"
	}

	if err := worker.Run(worker.ServerConfig{
		Handshake: hs,
		BindAddr:  bindAddr,
		Register: func(s *grpc.Server) {
			embeddings.RegisterService(s, svc)
		},
	}); err != nil {
		fmt.Fprintf(os.Stderr, "worker-embeddings: run: %v\n", err)
		os.Exit(1)
	}
}

func embedMode() embeddings.Mode {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("TIDE_EMBED_BACKEND"))) {
	case "deterministic", "fallback", "mock":
		return embeddings.ModeDeterministic
	case "onnx":
		return embeddings.ModeONNX
	default:
		return embeddings.ModeAuto
	}
}

func modelsBaseDir() string {
	if base := strings.TrimSpace(os.Getenv("TIDE_EMBED_MODELS_DIR")); base != "" {
		return base
	}
	if legacy := strings.TrimSpace(os.Getenv("TIDE_EMBED_MODEL_DIR")); legacy != "" {
		return filepath.Dir(legacy)
	}
	return ""
}

func quantized() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("TIDE_EMBED_QUANTIZED"))) {
	case "1", "true", "yes":
		return true
	}
	return false
}

func preload() []string {
	var out []string
	for _, m := range strings.Split(os.Getenv("TIDE_EMBED_PRELOAD"), ",") {
		if m = strings.TrimSpace(m); m != "" {
			out = append(out, m)
		}
	}
	return out
}
