package tools

import (
	"context"
	"strings"
	"time"

	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/bucket-mcp/internal/batch"
	"github.com/nlink-jp/bucket-mcp/internal/objuri"
	"github.com/nlink-jp/bucket-mcp/internal/save"
	"github.com/nlink-jp/bucket-mcp/internal/store"
)

// maxFailuresShown is how many failures an answer holds; the index has all.
const maxFailuresShown = 20

// maxKey is the longest key there is, on both providers.
const maxKey = 1024

type batchArgs struct {
	URI     string `json:"uri"`
	WorkDir string `json:"work_dir"`
	keyRange
	MaxObjects        *int   `json:"max_objects"`
	ContinuationToken string `json:"continuation_token"`
}

type batchFailure struct {
	Key     string         `json:"key"`
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

type batchResult struct {
	URI string `json:"uri"`
	keyRange
	Stored            int            `json:"stored"`
	Bytes             int64          `json:"bytes"`
	Failed            int            `json:"failed"`
	FolderMarkers     int            `json:"folder_markers,omitempty"`
	Failures          []batchFailure `json:"failures,omitempty"`
	FirstKey          string         `json:"first_key,omitempty"`
	LastKey           string         `json:"last_key,omitempty"`
	WorkDir           string         `json:"work_dir"`
	Path              string         `json:"path,omitempty"`
	AbsPath           string         `json:"abs_path,omitempty"`
	IndexPath         string         `json:"index_path,omitempty"`
	IndexAbsPath      string         `json:"index_abs_path,omitempty"`
	Truncated         bool           `json:"truncated"`
	StoppedBy         string         `json:"stopped_by,omitempty"`
	Error             *mcptool.Error `json:"error,omitempty"`
	ContinuationToken string         `json:"continuation_token,omitempty"`
}

// downloadBatch follows design §7.4: like download, it refuses what it can
// before the first request.
func (h *handlers) downloadBatch(ctx context.Context, a batchArgs) (any, error) {
	u, err := objuri.Parse(a.URI)
	if err != nil {
		return nil, err
	}
	if err := objuri.CheckRange(u.Key, a.KeyAfter, a.KeyBefore); err != nil {
		return nil, err
	}
	max := h.limits.BatchMaxObjects
	if a.MaxObjects != nil {
		if *a.MaxObjects < 1 || *a.MaxObjects > max {
			return nil, invalid("max_objects", "max_objects must be between 1 and %d", max).With("max", max)
		}
		max = *a.MaxObjects
	}
	q := batch.Query{Bucket: u.Bucket, Prefix: u.Key, After: a.KeyAfter, Before: a.KeyBefore}
	query := store.Fingerprint("download_objects", string(u.Provider), u.Bucket, u.Key, a.KeyAfter, a.KeyBefore)
	if q.Resume, err = store.Unseal(query, a.ContinuationToken); err != nil {
		return nil, err
	}
	// The token holds the last key handled, which lies in the range.
	if k := q.Resume; k != "" && (len(k) > maxKey || !strings.HasPrefix(k, u.Key) || k <= a.KeyAfter || a.KeyBefore != "" && k >= a.KeyBefore) {
		return nil, store.BadToken()
	}
	s, err := h.store(u.Provider)
	if err != nil {
		return nil, err
	}
	dir, err := h.workDir.Resolve(ctx, a.WorkDir)
	if err != nil {
		return nil, err
	}
	dst, err := save.OpenBatch(h.workDir, dir, time.Now())
	if err != nil {
		return nil, err
	}
	defer func() { _ = dst.Close() }()
	r, err := batch.Run(ctx, s, dst, q, batch.Limits{Objects: max, Bytes: h.limits.BatchMaxBytes, Object: min(batch.MaxObject, h.limits.DownloadMaxBytes)})
	if err != nil {
		return nil, err
	}

	out := batchResult{URI: u.String(), keyRange: a.keyRange, FolderMarkers: r.Folders, FirstKey: r.First, LastKey: r.Last,
		WorkDir: dst.WorkDir, Truncated: r.Stopped != "", StoppedBy: r.Stopped, Error: r.Err}
	for _, it := range r.Items {
		if it.Err == nil {
			out.Stored, out.Bytes = out.Stored+1, out.Bytes+it.Size
			continue
		}
		if out.Failed++; out.Failed <= maxFailuresShown {
			out.Failures = append(out.Failures, batchFailure{it.Key, it.Err.Code, it.Err.Message, it.Err.Details})
		}
	}
	if out.Stored > 0 {
		out.Path, out.AbsPath = dst.Folder()
	}
	if len(r.Items) > 0 {
		out.IndexPath, out.IndexAbsPath = dst.IndexFile()
	}
	if out.Truncated {
		out.ContinuationToken = store.Seal(query, r.Last)
	}
	return out, nil
}
