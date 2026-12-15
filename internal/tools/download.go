package tools

import (
	"context"

	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/bucket-mcp/internal/save"
	"github.com/nlink-jp/bucket-mcp/internal/toolerr"
)

type downloadArgs struct {
	URI       string  `json:"uri"`
	Version   *string `json:"version"`
	WorkDir   string  `json:"work_dir"`
	Filename  *string `json:"filename"`
	Overwrite bool    `json:"overwrite"`
}

type downloadResult struct {
	URI             string `json:"uri"`
	Version         string `json:"version,omitempty"`
	ETag            string `json:"etag,omitempty"`
	ContentType     string `json:"content_type,omitempty"`
	ContentEncoding string `json:"content_encoding,omitempty"`
	Size            int64  `json:"size"`
	SHA256          string `json:"sha256"`
	WorkDir         string `json:"work_dir"`
	Path            string `json:"path"`
	AbsPath         string `json:"abs_path"`
}

// download follows design §7.4: every refusal that needs no request comes
// before the first one.
func (h *handlers) download(ctx context.Context, a downloadArgs) (any, error) {
	u, ref, s, err := h.object(a.URI, a.Version)
	if err != nil {
		return nil, err
	}
	dir, err := h.workDir.Resolve(ctx, a.WorkDir)
	if err != nil {
		return nil, err
	}
	name, err := save.Name(a.Filename, ref.Key)
	if err != nil {
		return nil, err
	}
	t, err := save.Open(h.workDir, dir, name, a.Overwrite)
	if err != nil {
		return nil, err
	}
	defer func() { _ = t.Close() }()
	o, err := s.Stat(ctx, ref)
	if err != nil {
		return nil, err
	}
	if max := h.limits.DownloadMaxBytes; o.Size > max {
		return nil, mcptool.NewError(toolerr.CodeTooLarge, "the object is larger than this server downloads; the operator can raise download_max_bytes").With("size", o.Size).With("max", max)
	}
	body, err := s.Open(ctx, ref, o.Pin, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = body.Close() }()
	sum, err := t.Write(ctx, body, o.Size, o.CRC32C)
	if err != nil {
		return nil, err
	}
	return downloadResult{
		URI: u.String(), Version: o.Version, ETag: o.ETag, ContentType: o.ContentType, ContentEncoding: o.ContentEncoding,
		Size: o.Size, SHA256: sum, WorkDir: t.WorkDir, Path: t.Rel(), AbsPath: t.Path,
	}, nil
}
