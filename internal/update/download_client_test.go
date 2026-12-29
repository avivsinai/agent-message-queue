package update

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// pacedBody delivers one chunk per gap and then ends, or stays silent when
// stall is set. Like the real transport, it fails when the request is canceled.
type pacedBody struct {
	ctx    context.Context
	gap    time.Duration
	chunks int
	stall  bool
}

func (b *pacedBody) Read(p []byte) (int, error) {
	var next <-chan time.Time
	if b.chunks > 0 {
		next = time.After(b.gap)
	} else if !b.stall {
		return 0, io.EOF
	}
	select {
	case <-b.ctx.Done():
		return 0, b.ctx.Err()
	case <-next:
		b.chunks--
		return copy(p, "data"), nil
	}
}

func (b *pacedBody) Close() error { return nil }

// The slow row is a regression test for bead agent-message-queue-hr7y: the
// 30 s client limit cut a slow download of the 43 MB release archive.
func TestDownloadClientLimitsSilenceNotTotalTime(t *testing.T) {
	for _, tc := range []struct {
		name    string
		chunks  int
		stall   bool
		wantErr error
	}{
		{name: "slow body completes", chunks: 6},
		{name: "silent body stalls", chunks: 1, stall: true, wantErr: errDownloadStalled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dest := filepath.Join(t.TempDir(), "asset")
			synctest.Test(t, func(t *testing.T) {
				client := newDownloadClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
					body := &pacedBody{ctx: req.Context(), gap: 20 * time.Second, chunks: tc.chunks, stall: tc.stall}
					return &http.Response{StatusCode: http.StatusOK, Body: body, Request: req}, nil
				}))
				err := DownloadReleaseAsset(context.Background(), client, "v1.2.3", "asset.tar.gz", dest)
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("error = %v, want %v", err, tc.wantErr)
				}
				got, readErr := os.ReadFile(dest)
				if tc.wantErr != nil {
					if !errors.Is(readErr, fs.ErrNotExist) {
						t.Fatalf("partial file left at destination: %q, %v", got, readErr)
					}
					return
				}
				if want := strings.Repeat("data", tc.chunks); readErr != nil || string(got) != want {
					t.Fatalf("file = %q, %v, want %q", got, readErr, want)
				}
			})
		})
	}
}
