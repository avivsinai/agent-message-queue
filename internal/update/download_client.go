package update

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// downloadStallLimit bounds how long a request may receive nothing. It does
// not bound the total transfer time.
const downloadStallLimit = 30 * time.Second

var errDownloadStalled = fmt.Errorf("download stalled: no data arrived for %s", downloadStallLimit)

// NewDownloadClient returns a client for release requests. A request ends when
// no response headers or body bytes arrive for 30 seconds. A slow transfer
// that keeps delivering bytes has no time limit.
func NewDownloadClient() *http.Client {
	return newDownloadClient(http.DefaultTransport)
}

func newDownloadClient(base http.RoundTripper) *http.Client {
	return &http.Client{Transport: stallTransport{base: base}}
}

type stallTransport struct{ base http.RoundTripper }

func (t stallTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithCancelCause(req.Context())
	timer := time.AfterFunc(downloadStallLimit, func() { cancel(errDownloadStalled) })
	resp, err := t.base.RoundTrip(req.WithContext(ctx))
	if err != nil {
		timer.Stop()
		err = stallError(ctx, err)
		cancel(nil)
		return nil, err
	}
	timer.Reset(downloadStallLimit)
	resp.Body = &stallBody{ReadCloser: resp.Body, ctx: ctx, cancel: cancel, timer: timer}
	return resp, nil
}

type stallBody struct {
	io.ReadCloser
	ctx    context.Context
	cancel context.CancelCauseFunc
	timer  *time.Timer
}

func (b *stallBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.timer.Reset(downloadStallLimit)
	}
	if err != nil {
		b.timer.Stop()
		if !errors.Is(err, io.EOF) {
			err = stallError(b.ctx, err)
		}
		b.cancel(nil)
	}
	return n, err
}

func (b *stallBody) Close() error {
	b.timer.Stop()
	err := b.ReadCloser.Close()
	b.cancel(nil)
	return err
}

// stallError reports errDownloadStalled when the stall timer ended the request.
// A cancel by the caller keeps the caller's error.
func stallError(ctx context.Context, err error) error {
	if errors.Is(context.Cause(ctx), errDownloadStalled) {
		return errDownloadStalled
	}
	return err
}
