// Package save writes downloaded objects to <work_dir>/bucket-mcp/ and nowhere
// else (design §9).
//
// The server runs outside the caller's sandbox, and the work directory is
// writable from inside it, so what is found there is input. The directory is
// held open through os.Root, named back by the kernel and judged again, and a
// file appears under its name only once it is complete and checked.
package save

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"hash/crc32"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"github.com/nlink-jp/mcptool"
	"github.com/nlink-jp/mcptool/workdir"

	"github.com/nlink-jp/bucket-mcp/internal/store"
	"github.com/nlink-jp/bucket-mcp/internal/toolerr"
)

// Subdir is the directory of a work directory that this server writes to.
const Subdir = "bucket-mcp"

const codeDenied = workdir.CodeDenied

// Judge is what mcptool/workdir's Resolver says about a place.
type Judge interface {
	Validate(dir string) (string, error)
	CheckBeneath(dir string) error
	LocalPath(raw, resolved string) (reason, why string)
}

// Target is one file to be written: the open directory and the name in it.
type Target struct {
	WorkDir string // as the kernel names it
	Path    string // absolute

	root      *os.Root // the directory name is in
	name      string
	overwrite bool
}

// place is <work_dir>/bucket-mcp, opened and judged.
type place struct {
	workDir string // as the kernel names it
	path    string // absolute, likewise
	root    *os.Root
	judge   Judge
}

// Rel is the file's path from the work directory.
func (t *Target) Rel() string { return Subdir + "/" + t.name }

// Close gives the directory up.
func (t *Target) Close() error { return t.root.Close() }

// Open opens the place for name under dir, a resolved work directory, and
// makes the bucket-mcp directory when it is missing. A file that is already
// there is refused here, before anything is fetched.
func Open(j Judge, dir, name string, overwrite bool) (*Target, error) {
	p, err := openPlace(j, dir)
	if err != nil {
		return nil, err
	}
	t := &Target{WorkDir: p.workDir, Path: filepath.Join(p.path, name), root: p.root, name: name, overwrite: overwrite}
	if err = judged(j, t.Path); err == nil {
		err = t.free()
	}
	if err != nil {
		_ = p.root.Close()
		return nil, err
	}
	return t, nil
}

// judged refuses a file that may not be written where path says.
func judged(j Judge, path string) error {
	if reason, why := j.LocalPath(path, path); why != "" {
		return mcptool.NewError(codeDenied, "the file is refused: "+why).With("reason", reason).With("path", path)
	}
	return nil
}

func openPlace(j Judge, dir string) (*place, error) {
	wd, err := os.OpenRoot(dir)
	if err != nil {
		return nil, failed("the work directory cannot be opened", err)
	}
	defer func() { _ = wd.Close() }()
	real, _, err := identify(wd, dir)
	if err != nil {
		return nil, failed("the work directory cannot be identified", err)
	}
	// What was opened may not be what was judged.
	if _, err := j.Validate(real); err != nil {
		return nil, err
	}

	fi, err := wd.Lstat(Subdir)
	if errors.Is(err, fs.ErrNotExist) {
		if err := j.CheckBeneath(filepath.Join(real, Subdir)); err != nil {
			return nil, denied(err)
		}
		if err := wd.Mkdir(Subdir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, failed("the bucket-mcp directory cannot be made", err)
		}
		fi, err = wd.Lstat(Subdir)
	}
	if err != nil {
		return nil, failed("the bucket-mcp directory cannot be read", err)
	}
	if !fi.IsDir() {
		return nil, mcptool.NewError(codeDenied, "bucket-mcp in the work directory is not a directory").With("reason", "not_a_directory").With("kind", kind(fi))
	}
	beforeOpen()
	root, sub, err := openJudged(j, wd, Subdir, filepath.Join(real, Subdir), fi, "the bucket-mcp directory")
	if err != nil {
		return nil, err
	}
	return &place{workDir: real, path: sub, root: root, judge: j}, nil
}

// openJudged opens the directory name of in, which has to be fi still, and
// judges the path the kernel has for it. path is where it should be, what says
// it in a message.
func openJudged(j Judge, in *os.Root, name, path string, fi fs.FileInfo, what string) (*os.Root, string, error) {
	root, err := in.OpenRoot(name)
	if err != nil {
		return nil, "", failed(what+" cannot be opened", err)
	}
	real, opened, err := identify(root, path)
	switch {
	case err != nil:
		err = failed(what+" cannot be identified", err)
	case !os.SameFile(fi, opened):
		err = mcptool.NewError(codeDenied, what+" was replaced while it was being opened").With("reason", "replaced")
	default:
		if err = j.CheckBeneath(real); err != nil {
			err = denied(err)
		}
	}
	if err != nil {
		_ = root.Close()
		return nil, "", err
	}
	return root, real, nil
}

// identify names an open directory as the kernel does.
func identify(r *os.Root, opened string) (string, fs.FileInfo, error) {
	f, err := r.Open(".")
	if err != nil {
		return "", nil, err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return "", nil, err
	}
	p, err := realPath(f, opened)
	return p, fi, err
}

// free reports whether the name may be used.
func (t *Target) free() error {
	fi, err := t.root.Lstat(t.name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return failed("the file's place cannot be read", err)
	}
	if t.overwrite && fi.Mode().IsRegular() {
		return nil
	}
	return exists(kind(fi))
}

func exists(kind string) *mcptool.Error {
	msg := "there is already something with this name; give another filename"
	if kind == "file" {
		msg = "there is already a file with this name; give another filename, or overwrite true"
	}
	return mcptool.NewError(toolerr.CodeFileExists, msg).With("kind", kind)
}

func kind(fi fs.FileInfo) string {
	switch m := fi.Mode(); {
	case m.IsRegular():
		return "file"
	case m.IsDir():
		return "directory"
	case m&fs.ModeSymlink != 0:
		return "symlink"
	}
	return "other"
}

// commit is held while a name is taken and filled, so that of two calls for
// one name the second sees the first one's file.
var commit sync.Mutex

// Write stores body, which must be size bytes and match crc32c (as GCS writes
// it; "" for none), and returns the content's SHA-256. On any failure the name
// is as it was and the temporary file is gone.
func (t *Target) Write(ctx context.Context, body io.Reader, size int64, crc32c string) (string, error) {
	tmp := ".bucket-mcp-" + nonce() + ".part"
	f, err := t.root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", failed("the file cannot be made", err)
	}
	placed := false
	defer func() {
		if !placed {
			_ = f.Close() // again after a success: harmless
			_ = t.root.Remove(tmp)
		}
	}()

	sha, crc := sha256.New(), crc32.New(crc32.MakeTable(crc32.Castagnoli))
	n, err := copyAtMost(io.MultiWriter(f, sha, crc), body, size)
	if c := store.Cancelled(ctx); c != nil {
		return "", c
	}
	if err != nil {
		return "", err
	}
	if n != size {
		return "", mcptool.NewError(toolerr.CodeIntegrityFailed, "the object is not as long as its metadata says").AsRetryable()
	}
	if crc32c != "" && base64.StdEncoding.EncodeToString(binary.BigEndian.AppendUint32(nil, crc.Sum32())) != crc32c {
		return "", mcptool.NewError(toolerr.CodeIntegrityFailed, "the content does not match the checksum the provider has for it").AsRetryable()
	}
	if err := f.Close(); err != nil {
		return "", failed("the file cannot be written", err)
	}

	commit.Lock()
	defer commit.Unlock()
	beforePlace()
	if c := store.Cancelled(ctx); c != nil {
		return "", c
	}
	if t.overwrite {
		if err := t.free(); err != nil {
			return "", err
		}
	} else {
		// Take the name first: a rename would replace what is there.
		p, err := t.root.OpenFile(t.name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			if err := t.free(); err != nil {
				return "", err
			}
			return "", exists("file")
		}
		if err != nil {
			return "", failed("the file cannot be made", err)
		}
		_ = p.Close()
		defer func() {
			if !placed {
				_ = t.root.Remove(t.name)
			}
		}()
	}
	if err := rename(t.root, tmp, t.name); err != nil {
		return "", failed("the file cannot be put in its place", err)
	}
	placed = true
	return hex.EncodeToString(sha.Sum(nil)), nil
}

// copyAtMost copies up to limit bytes and one more, which tells that there
// were too many. A read error comes mapped from the store and is passed on; a
// write error is ours.
func copyAtMost(w io.Writer, r io.Reader, limit int64) (int64, error) {
	r = io.LimitReader(r, limit+1)
	buf := make([]byte, 256<<10)
	for n := int64(0); ; {
		k, rerr := r.Read(buf)
		if k > 0 {
			if n += int64(k); n > limit {
				return n, nil
			}
			if _, err := w.Write(buf[:k]); err != nil {
				return n, failed("the file cannot be written", err)
			}
		}
		if rerr == io.EOF {
			return n, nil
		}
		if rerr != nil {
			return n, rerr
		}
	}
}

// failed is a local failure. The system's own words name the cause (no space,
// no permission); err's path, if any, is left out.
func failed(what string, err error) *mcptool.Error {
	var pe *fs.PathError
	var le *os.LinkError
	switch {
	case errors.As(err, &pe):
		err = pe.Err
	case errors.As(err, &le):
		err = le.Err
	}
	return mcptool.NewError(toolerr.CodeWriteFailed, what+": "+err.Error())
}

// denied turns any refusal of the place into the one the design names.
func denied(err error) error {
	var te *mcptool.Error
	if !errors.As(err, &te) || te.Code == codeDenied {
		return err
	}
	return mcptool.NewError(codeDenied, te.Message).WithDetails(te.Details)
}

func nonce() string {
	var b [8]byte
	_, _ = rand.Read(b[:]) // does not fail
	return hex.EncodeToString(b[:])
}

// The points where a test steps in.
var (
	beforeOpen  = func() {}
	beforePlace = func() {}
	rename      = (*os.Root).Rename
)
