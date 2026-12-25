package gateway

import (
	"context"
	"fmt"
	"net"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/tidert/tidert/runtime/internal/infrastructure/embeddings"
	"github.com/tidert/tidert/runtime/internal/infrastructure/worker"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
)

const EnvGatewayAddr = "TIDE_SERVICE_GATEWAY_ADDR"

const EnvGatewaySecret = "TIDE_SERVICE_GATEWAY_SECRET"

// EnvGatewayEmbeds is set when the runtime can embed text for its modules.
const EnvGatewayEmbeds = "TIDE_SERVICE_GATEWAY_EMBEDS"

type EmbedFunc func(ctx context.Context, req *embeddings.EmbedRequest) (*embeddings.EmbedResponse, error)

type RerankFunc func(ctx context.Context, req *embeddings.RerankRequest) (*embeddings.RerankResponse, error)

type Server struct {
	grpc *grpc.Server
	lis  net.Listener
}

// Start serves what the modules in workers ask of the runtime. embed is nil when the runtime has no embeddings.
func Start(secret string, embed EmbedFunc, rerank RerankFunc, calls Calls) (*Server, error) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("gateway: listen: %w", err)
	}
	s := grpc.NewServer(grpc.UnaryInterceptor(secretUnaryInterceptor(secret)))
	if embed != nil {
		embeddings.RegisterService(s, embedForwarder{embed: embed, rerank: rerank})
	}
	registerCalls(s, calls)

	srv := &Server{grpc: s, lis: lis}
	go func() {
		defer safego.Recover("gateway.Start")
		_ = s.Serve(lis)
	}()
	return srv, nil
}

func (s *Server) Addr() string {
	if s == nil || s.lis == nil {
		return ""
	}
	return s.lis.Addr().String()
}

func (s *Server) Stop() {
	if s != nil && s.grpc != nil {
		s.grpc.GracefulStop()
	}
}

func Dial(addr, secret string) (*grpc.ClientConn, error) {
	if addr == "" {
		return nil, fmt.Errorf("gateway: empty address")
	}
	return grpc.NewClient(addr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithUnaryInterceptor(func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
			ctx = metadata.AppendToOutgoingContext(ctx, worker.HeaderSecret, secret)
			return invoker(ctx, method, req, reply, cc, opts...)
		}),
	)
}

type embedForwarder struct {
	embed  EmbedFunc
	rerank RerankFunc
}

func (f embedForwarder) Embed(ctx context.Context, req *embeddings.EmbedRequest) (*embeddings.EmbedResponse, error) {
	return f.embed(ctx, req)
}

func (f embedForwarder) Rerank(ctx context.Context, req *embeddings.RerankRequest) (*embeddings.RerankResponse, error) {
	if f.rerank == nil {
		return &embeddings.RerankResponse{}, nil
	}
	return f.rerank(ctx, req)
}

func (f embedForwarder) Info(ctx context.Context, _ *embeddings.InfoRequest) (*embeddings.InfoResponse, error) {
	resp, err := f.embed(ctx, &embeddings.EmbedRequest{})
	if err != nil {
		return nil, err
	}
	return &embeddings.InfoResponse{Model: resp.Model, Dimension: resp.Dimension}, nil
}

func secretUnaryInterceptor(expected string) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		md, ok := metadata.FromIncomingContext(ctx)
		if !ok {
			return nil, status.Error(codes.Unauthenticated, "missing metadata")
		}
		got := md.Get(worker.HeaderSecret)
		if len(got) == 0 || got[0] != expected {
			return nil, status.Error(codes.Unauthenticated, "bad worker secret")
		}
		return handler(ctx, req)
	}
}
