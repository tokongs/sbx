package registry

import (
	"context"
	"io"
	"time"

	"github.com/tokongs/sbx/internal/api"
)

func (r *Registry) emit(p api.DownloadProgress) {
	if r.onProgress != nil {
		r.onProgress(p)
	}
}

// progressReader reports bytes read through it, throttled so clients aren't flooded with events.
type progressReader struct {
	r    io.Reader
	p    api.DownloadProgress
	emit func(api.DownloadProgress)
	last time.Time
}

func (pr *progressReader) Read(b []byte) (int, error) {
	n, err := pr.r.Read(b)
	pr.p.Received += int64(n)

	if err == io.EOF || time.Since(pr.last) >= 100*time.Millisecond {
		pr.last = time.Now()
		pr.emit(pr.p)
	}

	return n, err
}

// openDownload starts downloading url and returns a body that reports progress as it is read.
func (r *Registry) openDownload(ctx context.Context, url string) (io.ReadCloser, error) {
	resp, err := httpGet(ctx, url)
	if err != nil {
		return nil, err
	}

	pr := &progressReader{
		r:    resp.Body,
		p:    api.DownloadProgress{URL: url, Phase: api.PhaseDownloading, Total: resp.ContentLength},
		emit: r.emit,
	}
	r.emit(pr.p)

	return struct {
		io.Reader
		io.Closer
	}{pr, resp.Body}, nil
}
