package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/KDZZZZZZ/human-worth/backend/internal/platform"
	"google.golang.org/grpc"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials/insecure"
)

func TestReadinessRecoversAfterIdle(t *testing.T) {
	start := func(address string) (*grpc.Server, string) {
		t.Helper()
		listener, err := net.Listen("tcp", address)
		if err != nil {
			t.Fatal(err)
		}
		server := grpc.NewServer()
		go func() { _ = server.Serve(listener) }()
		t.Cleanup(server.Stop)
		return server, listener.Addr().String()
	}
	server, address := start("127.0.0.1:0")
	conns := map[string]*grpc.ClientConn{}
	for _, name := range []string{"identity", "content", "voting"} {
		conn, err := platform.GRPCClient("passthrough:///"+address,
			grpc.WithTransportCredentials(insecure.NewCredentials()),
			grpc.WithIdleTimeout(200*time.Millisecond))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		conn.Connect()
		conns[name] = conn
	}
	wait := func(label string, condition func() bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for !condition() {
			if time.Now().After(deadline) {
				t.Fatalf("%s: identity=%s content=%s voting=%s", label,
					conns["identity"].GetState(), conns["content"].GetState(), conns["voting"].GetState())
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	probe := platform.NewRuntime("discovery").Health("", func(context.Context) error {
		return dependenciesReady(conns)
	})
	status := func(path string) int {
		response := httptest.NewRecorder()
		probe.Handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		return response.Code
	}
	wait("startup did not become ready", func() bool { return status("/readyz") == http.StatusNoContent })
	// Real TCP/gRPC channels enter Idle without business RPCs. Readiness probes
	// alone must restore service, including after more than one idle period.
	for range 2 {
		wait("connections did not become idle", func() bool {
			return conns["identity"].GetState() == connectivity.Idle &&
				conns["content"].GetState() == connectivity.Idle &&
				conns["voting"].GetState() == connectivity.Idle
		})
		wait("readiness did not recover after idle", func() bool {
			return status("/readyz") == http.StatusNoContent
		})
		if conns["voting"].GetState() != connectivity.Idle {
			t.Fatal("ordinary discovery readiness must not wake Voting")
		}
	}
	// A real dependency outage must still remove Discovery from endpoints;
	// recovery at the same address must not require a Discovery restart.
	server.Stop()
	wait("dependency outage was not observed", func() bool {
		return conns["identity"].GetState() != connectivity.Ready &&
			conns["content"].GetState() != connectivity.Ready
	})
	if got := status("/readyz"); got != http.StatusServiceUnavailable {
		t.Fatalf("dependency outage: readiness=%d, want 503", got)
	}
	if got := status("/livez"); got != http.StatusNoContent {
		t.Fatalf("dependency outage: liveness=%d, want 204", got)
	}
	start(address)
	wait("readiness did not recover after dependency restart", func() bool {
		return status("/readyz") == http.StatusNoContent
	})
}
