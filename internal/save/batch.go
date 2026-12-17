package save

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/bucket-mcp/internal/toolerr"
)

// Batch is where one call of download_objects writes: a new folder in
// <work_dir>/bucket-mcp, made when the first file comes, and an index beside
// it (design §9.3).
type Batch struct {
	WorkDir string // as the kernel names it

	place *place
	name  string

	mu    sync.Mutex
	dir   *os.Root // the folder; nil before the first file and after Discard
	path  string   // its path as the kernel names it
	made  fs.FileInfo
	err   error // why there is no folder; stays
	files map[string]bool
	index bool // the index is in its place
}

// OpenBatch opens <work_dir>/bucket-mcp and names the folder by the time and
// chance. Nothing else is made yet.
func OpenBatch(j Judge, dir string, now time.Time) (*Batch, error) {
	p, err := openPlace(j, dir)
	if err != nil {
		return nil, err
	}
	var b [4]byte
	_, _ = rand.Read(b[:]) // does not fail
	return &Batch{WorkDir: p.workDir, place: p, files: map[string]bool{},
		name: "batch-" + now.UTC().Format("20060102T150405Z") + "-" + hex.EncodeToString(b[:])}, nil
}

// Close gives the directories up.
func (b *Batch) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.dir != nil {
		_ = b.dir.Close()
		b.dir = nil
	}
	return b.place.root.Close()
}

// Folder is the folder's path, from the work directory and absolute.
func (b *Batch) Folder() (rel, abs string) {
	return Subdir + "/" + b.name, filepath.Join(b.place.path, b.name)
}

func (b *Batch) indexName() string { return b.name + ".jsonl" }

// IndexFile is the index's path, from the work directory and absolute.
func (b *Batch) IndexFile() (rel, abs string) {
	return Subdir + "/" + b.indexName(), filepath.Join(b.place.path, b.indexName())
}

// folder makes and opens the folder once; what happened then stays.
func (b *Batch) folder() (*os.Root, string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.dir == nil && b.err == nil {
		b.err = b.make()
	}
	return b.dir, b.path, b.err
}

func (b *Batch) make() error {
	_, abs := b.Folder()
	if err := b.place.judge.CheckBeneath(abs); err != nil {
		return denied(err)
	}
	root := b.place.root
	if err := root.Mkdir(b.name, 0o700); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return mcptool.NewError(toolerr.CodeFileExists, "there is already something with the folder's name")
		}
		return failed("the folder cannot be made", err)
	}
	fi, err := root.Lstat(b.name)
	if err != nil {
		return failed("the folder cannot be read", err)
	}
	beforeFolder()
	dir, path, err := openJudged(b.place.judge, root, b.name, abs, fi, "the folder")
	if err != nil {
		if now, lerr := root.Lstat(b.name); lerr == nil && os.SameFile(fi, now) {
			_ = root.Remove(b.name) // empty: nothing was written yet
		}
		return err
	}
	b.dir, b.path, b.made = dir, path, fi
	return nil
}

// Write stores the object key, the n-th of the call, as Target.Write does, and
// returns the file's name in the folder with the content's SHA-256.
func (b *Batch) Write(ctx context.Context, n int, key string, body io.Reader, size int64, crc32c string) (file, sha256 string, err error) {
	dir, path, err := b.folder()
	if err != nil {
		return "", "", err
	}
	t := &Target{Path: filepath.Join(path, fileName(n, key)), root: dir, name: fileName(n, key)}
	if err := judged(b.place.judge, t.Path); err != nil {
		return "", "", err
	}
	sum, err := t.Write(ctx, body, size, crc32c)
	if err != nil {
		return "", "", err
	}
	b.mu.Lock()
	b.files[t.name] = true
	b.mu.Unlock()
	return t.name, sum, nil
}

// Index writes the index, beside the folder.
func (b *Batch) Index(ctx context.Context, lines []byte) error {
	_, abs := b.IndexFile()
	t := &Target{Path: abs, root: b.place.root, name: b.indexName()}
	if err := judged(b.place.judge, t.Path); err != nil {
		return err
	}
	_, err := t.Write(ctx, bytes.NewReader(lines), int64(len(lines)), "")
	b.index = b.index || err == nil
	return err
}

// Remove deletes one file that Write made.
func (b *Batch) Remove(file string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.remove(file)
}

func (b *Batch) remove(file string) error {
	if !b.files[file] {
		return nil
	}
	if err := b.dir.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return failed("a file of this call cannot be deleted", err)
	}
	delete(b.files, file)
	return nil
}

// Discard deletes what this call made, by name, and then the folder when
// nothing is left in it: a file that is not ours stays, and the folder with it.
// It goes on after a failure and returns the first. No call is under way, and
// no Write comes after it.
func (b *Batch) Discard() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	var first error
	if b.index {
		if err := b.place.root.Remove(b.indexName()); err != nil && !errors.Is(err, fs.ErrNotExist) {
			first = failed("the index cannot be deleted", err)
		} else {
			b.index = false
		}
	}
	if b.dir == nil {
		return first
	}
	for file := range b.files {
		if err := b.remove(file); err != nil && first == nil {
			first = err
		}
	}
	foreign := false
	if d, err := b.dir.Open("."); err == nil {
		names, _ := d.Readdirnames(-1)
		_ = d.Close()
		for _, n := range names {
			foreign = foreign || !b.files[n]
		}
	}
	_ = b.dir.Close() // Windows does not delete an open directory
	b.dir = nil
	if b.err == nil {
		b.err = mcptool.NewError(toolerr.CodeInternalError, "the folder was already given up")
	}
	if first != nil || foreign {
		return first
	}
	fi, err := b.place.root.Lstat(b.name)
	if err != nil || !os.SameFile(fi, b.made) {
		return nil // moved or replaced: no longer ours
	}
	if err := b.place.root.Remove(b.name); err != nil {
		return failed("the folder of this call cannot be deleted", err)
	}
	return nil
}

// fileName is the name of a call's n-th object: the number, and the end of the
// key in characters every file system takes. Keys are chosen by whoever writes
// to the bucket. Beginning with a number, no name is one that a program looks
// for (CLAUDE.md, .mcp.json), that a system reserves, or that another object of
// the call has. What is replaced is in the index.
func fileName(n int, key string) string {
	number := fmt.Sprintf("%06d", n)
	tail := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._-=@+", r) {
			return r
		}
		return '_'
	}, key[strings.LastIndex(key, "/")+1:])
	if tail == "" {
		return number
	}
	if over := len(number) + 1 + len(tail) - maxName; over > 0 {
		tail = tail[over:] // the front, so that the extension stays
	}
	if strings.HasSuffix(tail, ".") {
		tail = tail[:len(tail)-1] + "_"
	}
	return number + "-" + tail
}

// beforeFolder is a point where a test steps in.
var beforeFolder = func() {}
