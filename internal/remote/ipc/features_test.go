package ipc

import (
	"context"
	"os"
	"reflect"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/remote/core"
	"github.com/avivsinai/agent-message-queue/internal/remote/requests"
)

func TestEndpointFeaturesReportsCaptureSeats(t *testing.T) {
	stateDir, err := os.MkdirTemp("", "ipcf")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })
	store, err := requests.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	ep := core.New(core.Config{Store: store})
	t.Cleanup(func() { _ = ep.Close() })
	server, err := Listen(stateDir, ep)
	if err != nil {
		t.Fatal(err)
	}
	server.SetCaptureSeats([]string{"lead", "team-lead"}, "remote")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = server.Serve(ctx) }()
	features, ok, err := EndpointFeatures(stateDir)
	if err != nil || !ok || features.EndpointHandle != "remote" || !reflect.DeepEqual(features.CaptureSeats, []string{"lead", "team-lead"}) {
		t.Fatalf("features = %#v, ok=%v, err=%v", features, ok, err)
	}
}
