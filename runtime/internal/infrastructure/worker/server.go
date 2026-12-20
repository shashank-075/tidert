package worker

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/tidert/tidert/runtime/internal/platform/safego"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// maxWorkerMsgBytes is the gRPC message ceiling for the daemon↔worker channel,
// raised well above the 4 MiB default so image attachments (base64) fit. Local
// IPC only, so a large ceiling is safe. Applied on BOTH the worker server and
// the daemon client (see manager.go) — both ends must agree.
const maxWorkerMsgBytes = 64 << 20 // 64 MiB

var gracefulStopWindow = 3 * time.Second

type ServerConfig struct {
	Handshake    HandshakeContext
	BindAddr     string
	Register     func(*grpc.Server)
	HealthSetter func(*health.Server)
}

func Run(cfg ServerConfig) error {
	if cfg.Handshake.Secret == "" {
		return ErrAuthBadSecret
	}
	addr := cfg.BindAddr
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	network, listenAddr := "tcp", addr
	if p, ok := strings.CutPrefix(addr, "unix:"); ok {
		network, listenAddr = "unix", p
		if strings.HasSuffix(p, "/") || strings.HasSuffix(p, string(os.PathSeparator)) {
			if err := os.MkdirAll(p, 0o700); err != nil {
				return fmt.Errorf("worker: mkdir socket dir %s: %w", p, err)
			}
			_ = os.Chmod(p, 0o700)
			listenAddr = filepath.Join(p, fmt.Sprintf("w-%d.sock", os.Getpid()))
		}
	}
	if network == "unix" {
		_ = os.Remove(listenAddr)
		defer func() { _ = os.Remove(listenAddr) }()
	}
	ln, err := net.Listen(network, listenAddr)
	if err != nil {
		return fmt.Errorf("worker: listen %s %s: %w", network, listenAddr, err)
	}
	if network == "unix" {
		_ = os.Chmod(listenAddr, 0o600)
	}

	srv := grpc.NewServer(
		// Raise the default 4 MiB gRPC message cap: a chat request can carry an
		// image attachment (base64) that pushes it past 4 MiB, which otherwise
		// fails with ResourceExhausted. This is local IPC (daemon↔worker), so a
		// generous 64 MiB ceiling is safe.
		grpc.MaxRecvMsgSize(maxWorkerMsgBytes),
		grpc.MaxSendMsgSize(maxWorkerMsgBytes),
		grpc.UnaryInterceptor(secretUnaryInterceptor(cfg.Handshake.Secret)),
		grpc.StreamInterceptor(secretStreamInterceptor(cfg.Handshake.Secret)),
	)

	hsrv := health.NewServer()
	grpc_health_v1.RegisterHealthServer(srv, hsrv)
	hsrv.SetServingStatus("", grpc_health_v1.HealthCheckResponse_NOT_SERVING)

	if cfg.Register != nil {
		cfg.Register(srv)
	}

	published := ln.Addr().String()
	if network == "unix" {
		published = "unix:" + published
	}
	fmt.Println(readyLinePrefix + published)

	if cfg.HealthSetter != nil {
		cfg.HealthSetter(hsrv)
	} else {
		hsrv.SetServingStatus("", grpc_health_v1.HealthCheckResponse_SERVING)
	}

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	stopDone := make(chan struct{})
	var stopOnce sync.Once
	go func() {
		defer safego.Recover("worker.Run")
		<-sigCh
		stopOnce.Do(func() {
			hsrv.Shutdown()
			graceful := make(chan struct{})
			go func() {
				defer safego.Recover("worker.Run")
				srv.GracefulStop()
				close(graceful)
			}()
			select {
			case <-graceful:
			case <-time.After(gracefulStopWindow):
				srv.Stop()
				<-graceful
			}
			close(stopDone)
		})
	}()

	serveErr := srv.Serve(ln)
	stopOnce.Do(func() {
		hsrv.Shutdown()
		close(stopDone)
	})
	<-stopDone
	if serveErr != nil && !errors.Is(serveErr, grpc.ErrServerStopped) {
		return serveErr
	}
	return nil
}

func secretUnaryInterceptor(expected string) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if err := validateSecretCtx(ctx, expected); err != nil {
			return nil, err
		}
		return handler(ctx, req)
	}
}

func secretStreamInterceptor(expected string) grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		if err := validateSecretCtx(ss.Context(), expected); err != nil {
			return err
		}
		return handler(srv, ss)
	}
}

func validateSecretCtx(ctx context.Context, expected string) error {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return status.Error(codes.Unauthenticated, "missing metadata")
	}
	got := md.Get(HeaderSecret)
	if len(got) == 0 || got[0] != expected {
		return status.Error(codes.Unauthenticated, "bad worker secret")
	}
	return nil
}
