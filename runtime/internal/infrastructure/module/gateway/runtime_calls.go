package gateway

import (
	"context"

	"google.golang.org/grpc"

	"github.com/tidert/tidert/runtime/internal/infrastructure/module/service"
	pkgmodule "github.com/tidert/tidert/runtime/pkg/module"
)

const runtimeServiceName = "tide.module.v1.RuntimeService"

// ToolsChanged says that the tools a module offers to one user of an app are no longer the same.
type ToolsChanged struct {
	AppID  string `json:"app_id"`
	UserID string `json:"user_id"`
}

// ToolProgress says how far a call has gone.
type ToolProgress struct {
	AppID     string             `json:"app_id"`
	UserID    string             `json:"user_id"`
	SessionID string             `json:"session_id"`
	CallID    string             `json:"call_id"`
	Tool      string             `json:"tool"`
	Progress  pkgmodule.Progress `json:"progress"`
}

// Calls is what the modules in workers tell the runtime.
type Calls struct {
	ToolsChanged func(ToolsChanged)
	ToolProgress func(ToolProgress)
}

type nothing struct{}

func registerCalls(s *grpc.Server, calls Calls) {
	s.RegisterService(&grpc.ServiceDesc{
		ServiceName: runtimeServiceName,
		HandlerType: (*any)(nil),
		Methods:     []grpc.MethodDesc{told("ToolsChanged", calls.ToolsChanged), told("ToolProgress", calls.ToolProgress)},
	}, calls)
}

func told[T any](method string, tell func(T)) grpc.MethodDesc {
	return grpc.MethodDesc{
		MethodName: method,
		Handler: func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
			in := new(T)
			if err := dec(in); err != nil {
				return nil, err
			}
			handle := func(context.Context, any) (any, error) {
				if tell != nil {
					tell(*in)
				}
				return &nothing{}, nil
			}
			if interceptor == nil {
				return handle(ctx, in)
			}
			return interceptor(ctx, in, &grpc.UnaryServerInfo{Server: srv, FullMethod: "/" + runtimeServiceName + "/" + method}, handle)
		},
	}
}

// TellToolsChanged and TellToolProgress are how a worker reports to the runtime.
func TellToolsChanged(ctx context.Context, cc *grpc.ClientConn, c ToolsChanged) error {
	return tellRuntime(ctx, cc, "ToolsChanged", &c)
}

func TellToolProgress(ctx context.Context, cc *grpc.ClientConn, p ToolProgress) error {
	return tellRuntime(ctx, cc, "ToolProgress", &p)
}

func tellRuntime(ctx context.Context, cc *grpc.ClientConn, method string, in any) error {
	return cc.Invoke(ctx, "/"+runtimeServiceName+"/"+method, in, new(nothing), grpc.CallContentSubtype(service.CodecName))
}
