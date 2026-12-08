package grpc

import (
	"context"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

type fakeServerStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (f *fakeServerStream) Context() context.Context { return f.ctx }
func (f *fakeServerStream) SendHeader(metadata.MD) error {
	return nil
}

func TestGetStreamSafeAndNilEndpoint(t *testing.T) {
	if got := GetStream(context.Background()); got != nil {
		t.Fatalf("GetStream on empty context = %v, want nil", got)
	}

	srv := NewServer() // endpoint is nil until Endpoint()/Start() is called
	interceptor := srv.streamServerInterceptor()
	ss := &fakeServerStream{ctx: context.Background()}

	var gotStream grpc.ServerStream
	err := interceptor(nil, ss, &grpc.StreamServerInfo{FullMethod: "/test.Svc/Stream"}, func(_ any, stream grpc.ServerStream) error {
		gotStream = GetStream(stream.Context())
		return nil
	})
	if err != nil {
		t.Fatalf("streamServerInterceptor returned error: %v", err)
	}
	if gotStream != ss {
		t.Fatalf("GetStream() = %v, want %v", gotStream, ss)
	}
}
