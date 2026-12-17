package save

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nlink-jp/mcptool"
	"github.com/nlink-jp/mcptool/workdir"

	"github.com/nlink-jp/bucket-mcp/internal/toolerr"
)

func openBatch(t *testing.T, dir string) *Batch {
	t.Helper()
	b, err := OpenBatch(judge(), dir, time.Date(2026, 12, 18, 10, 30, 0, 0, time.FixedZone("JST", 9*3600)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	return b
}

func add(b *Batch, n int, key, content string) (string, error) {
	file, _, err := b.Write(ctx, n, key, strings.NewReader(content), int64(len(content)), "")
	return file, err
}

// inside lists what is in the batch's folder.
func inside(t *testing.T, b *Batch) []string {
	t.Helper()
	_, abs := b.Folder()
	es, err := os.ReadDir(abs)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

func TestABatchIsStoredWithItsIndexBeside(t *testing.T) {
	dir := t.TempDir()
	b := openBatch(t, dir)
	if got := names(t, dir); got != "" {
		t.Errorf("made before the first file: %s", got)
	}
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if file, err := add(b, i+1, "logs/a.gz", fmt.Sprint(i)); err != nil || file != fmt.Sprintf("%06d-a.gz", i+1) {
				t.Errorf("%s, %v", file, err)
			}
		}()
	}
	wg.Wait()
	if err := b.Index(ctx, []byte("{}\n")); err != nil {
		t.Fatal(err)
	}
	rel, abs := b.Folder()
	irel, iabs := b.IndexFile()
	real, _ := filepath.EvalSymlinks(dir)
	if !regexp.MustCompile(`^bucket-mcp/batch-20261218T013000Z-[0-9a-f]{8}$`).MatchString(rel) || abs != filepath.Join(real, filepath.FromSlash(rel)) || irel != rel+".jsonl" || iabs != abs+".jsonl" || b.WorkDir != real {
		t.Errorf("%s %s %s %s %s", rel, abs, irel, iabs, b.WorkDir)
	}
	if got := names(t, dir); got != filepath.Base(rel)+" "+filepath.Base(irel) {
		t.Errorf("left: %s", got)
	}
	files := inside(t, b)
	if len(files) != 40 {
		t.Errorf("%d files: %v", len(files), files)
	}
	for i, f := range files {
		if got, _ := os.ReadFile(filepath.Join(abs, f)); string(got) != fmt.Sprint(i) {
			t.Errorf("%s holds %q", f, got)
		}
	}
	if fi, err := os.Stat(abs); runtime.GOOS != "windows" && (err != nil || fi.Mode().Perm() != 0o700) {
		t.Errorf("%v, %v", fi.Mode(), err)
	}

	// One file goes by itself; a failure leaves nothing.
	if err := b.Remove(files[3]); err != nil {
		t.Fatal(err)
	}
	if _, _, err := b.Write(ctx, 99, "k", strings.NewReader("ab"), 3, ""); code(err) != toolerr.CodeIntegrityFailed {
		t.Errorf("%v", err)
	}
	if got := inside(t, b); len(got) != 39 || slices.Contains(got, files[3]) {
		t.Errorf("left: %v", got)
	}
	if err := b.Discard(); err != nil || names(t, dir) != "" {
		t.Errorf("%v, left: %s", err, names(t, dir))
	}
}

// Whatever the key, the name begins with the number, holds only characters
// that every file system takes, and passes download_object's own check.
func TestFileNames(t *testing.T) {
	dir := t.TempDir()
	b := openBatch(t, dir)
	allowed := regexp.MustCompile(`^[0-9]{6}(-[A-Za-z0-9._=@+-]*[A-Za-z0-9_=@+-])?$`)
	for i, c := range [][2]string{
		{"a/CLAUDE.md", "-CLAUDE.md"}, {".mcp.json", "-.mcp.json"}, {"a/..", "-._"}, {"CON", "-CON"}, {"a/", ""},
		{"a/x\x01\n\x00y", "-x___y"}, {"x‮y​z", "-x_y_z"}, {`a\b:c?d*e"f<g>h|i`, "-a_b_c_d_e_f_g_h_i"},
		{"͸", "-_"}, {"￿", "-_"}, {"a 　", "-a__"}, {"a.", "-a_"}, {"a b", "-a_b"}, {"~$#%&'()[]{};,!`^é", "-" + strings.Repeat("_", 18)},
		{"1/part-0.parquet", "-part-0.parquet"}, {"2/part-0.parquet", "-part-0.parquet"},
		{strings.Repeat("日", 341) + ".gz", "-" + strings.Repeat("_", 190) + ".gz"},
		{strings.Repeat("x", 193), "-" + strings.Repeat("x", 193)}, {strings.Repeat("y", 1) + strings.Repeat("x", 193), "-" + strings.Repeat("x", 193)},
		{"E1ABC.2026-12-17-00.0a1b2c3d.gz", "-E1ABC.2026-12-17-00.0a1b2c3d.gz"},
	} {
		n := i + 1
		file, err := add(b, n, c[0], c[0])
		if err != nil || file != fmt.Sprintf("%06d%s", n, c[1]) || !allowed.MatchString(file) || len(file) > 200 || unusable(file) != "" {
			t.Errorf("%q: %q, %v, %s", c[0], file, err, unusable(file))
		}
		_, abs := b.Folder()
		if got, err := os.ReadFile(filepath.Join(abs, file)); string(got) != c[0] {
			t.Errorf("%q: %q, %v", c[0], got, err)
		}
	}
	// Every character there is, two bytes or more each: none gets through.
	for r := rune(0x80); r <= 0x10ffff; r++ {
		if r >= 0xd800 && r <= 0xdfff {
			continue
		}
		if got := fileName(1, string(r)); got != "000001-_" {
			t.Fatalf("%U: %q", r, got)
		}
	}
}

// Nothing is written through a link, planted where the folder is.
func TestABatchDoesNotFollowALink(t *testing.T) {
	for _, target := range []string{"out", "in"} {
		dir := t.TempDir()
		victim := filepath.Join(t.TempDir(), "victim")
		if target == "in" {
			victim = filepath.Join(dir, Subdir, "victim")
		}
		b := openBatch(t, dir)
		if err := os.Mkdir(victim, 0o700); err != nil {
			t.Fatal(err)
		}
		_, abs := b.Folder()
		step(t, &beforeFolder, func() {
			to := victim
			if target == "in" {
				to = "victim"
			}
			if err := errors.Join(os.Remove(abs), os.Symlink(to, abs)); err != nil {
				t.Fatal(err)
			}
		})
		_, err := add(b, 1, "k", "x")
		if c := code(err); c != workdir.CodeDenied && !(target == "out" && c == toolerr.CodeWriteFailed) {
			t.Errorf("%s: %v", target, err)
		}
		if es, _ := os.ReadDir(victim); len(es) != 0 {
			t.Errorf("%s: written through the link", target)
		}
		beforeFolder = func() {}
		// The folder does not get another try, and the link is not ours to delete.
		if _, again := add(b, 2, "k", "x"); code(again) != code(err) {
			t.Errorf("%s: then %v", target, again)
		}
		if err := b.Discard(); err != nil {
			t.Errorf("%s: %v", target, err)
		}
		if _, err := os.Lstat(abs); err != nil {
			t.Errorf("%s: %v", target, err)
		}
	}
}

func TestABatchsPlaceIsJudged(t *testing.T) {
	// The server's own directory, and a place planted before the call.
	parent := t.TempDir()
	if _, err := OpenBatch(judge(filepath.Join(parent, Subdir)), parent, time.Now()); code(err) != workdir.CodeDenied {
		t.Errorf("%v", err)
	}
	dir := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(dir, Subdir)); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenBatch(judge(), dir, time.Now()); code(err) != workdir.CodeDenied {
		t.Errorf("%v", err)
	}

	// The folder and each file are judged again, by the names the kernel has.
	for _, refuse := range []string{"beneath", "beneath, once made", "path"} {
		dir := t.TempDir()
		b := openBatch(t, dir)
		made := false
		step(t, &beforeFolder, func() { made = true })
		b.place.judge = picky{b.place.judge, refuse, &made}
		if _, err := add(b, 1, "k", "x"); code(err) != workdir.CodeDenied {
			t.Errorf("%s: %v", refuse, err)
		}
		if made == (refuse == "beneath") {
			t.Errorf("%s: made %v", refuse, made)
		}
		if refuse != "path" && names(t, dir) != "" {
			t.Errorf("%s: left %s", refuse, names(t, dir))
		}
		if err := b.Index(ctx, []byte("{}\n")); (code(err) == workdir.CodeDenied) != (refuse == "path") {
			t.Errorf("%s: the index: %v", refuse, err)
		}
		if err := b.Discard(); err != nil || names(t, dir) != "" {
			t.Errorf("%s: %v, left %s", refuse, err, names(t, dir))
		}
	}
}

// picky refuses what is in a batch's folder.
type picky struct {
	Judge
	refuse string
	made   *bool
}

func (p picky) CheckBeneath(dir string) error {
	if (p.refuse == "beneath" || p.refuse == "beneath, once made" && *p.made) && strings.Contains(dir, "batch-") {
		return mcptool.NewError(workdir.CodeDenied, "no")
	}
	return p.Judge.CheckBeneath(dir)
}

func (p picky) LocalPath(raw, resolved string) (string, string) {
	if p.refuse == "path" && strings.Contains(raw, "batch-") {
		return "reason", "no"
	}
	return p.Judge.LocalPath(raw, resolved)
}

func TestDiscardDeletesOnlyWhatIsOurs(t *testing.T) {
	// Somebody else's file keeps the folder.
	dir := t.TempDir()
	b := openBatch(t, dir)
	for i := range 3 {
		if _, err := add(b, i+1, "k", "x"); err != nil {
			t.Fatal(err)
		}
	}
	rel, abs := b.Folder()
	if err := errors.Join(os.WriteFile(filepath.Join(abs, "theirs"), []byte("x"), 0o600), os.Remove(filepath.Join(abs, "000002-k"))); err != nil {
		t.Fatal(err)
	}
	if err := b.Discard(); err != nil || fmt.Sprint(inside(t, b)) != "[theirs]" || names(t, dir) != filepath.Base(rel) {
		t.Errorf("%v, left: %v", err, inside(t, b))
	}

	// A folder that is there already is not taken over.
	dir = t.TempDir()
	b = openBatch(t, dir)
	_, abs = b.Folder()
	if err := os.Mkdir(abs, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := add(b, 1, "k", "x"); code(err) != toolerr.CodeFileExists {
		t.Errorf("%v", err)
	}
	if err := b.Discard(); err != nil || names(t, dir) == "" {
		t.Errorf("%v, left %q", err, names(t, dir))
	}

	// What was put in the folder's place stays.
	if runtime.GOOS == "windows" {
		return
	}
	dir = t.TempDir()
	b = openBatch(t, dir)
	if _, err := add(b, 1, "k", "x"); err != nil {
		t.Fatal(err)
	}
	_, abs = b.Folder()
	if err := errors.Join(os.Rename(abs, abs+".moved"), os.Mkdir(abs, 0o700)); err != nil {
		t.Fatal(err)
	}
	if err := b.Discard(); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(abs); err != nil {
		t.Error(err)
	}
	if es, _ := os.ReadDir(abs + ".moved"); len(es) != 0 {
		t.Errorf("left: %v", es)
	}

	// A folder that cannot be cleaned is an error, not a success.
	if os.Getuid() == 0 {
		t.Skip("needs permissions that bind")
	}
	dir = t.TempDir()
	b = openBatch(t, dir)
	file, err := add(b, 1, "k", "x")
	if err != nil {
		t.Fatal(err)
	}
	_, abs = b.Folder()
	if err := os.Chmod(abs, 0o500); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(abs, 0o700) }()
	if err := b.Remove(file); code(err) != toolerr.CodeWriteFailed || strings.Contains(err.Error(), dir) {
		t.Errorf("%v", err)
	}
	if err := b.Discard(); code(err) != toolerr.CodeWriteFailed {
		t.Errorf("%v", err)
	}
}

func TestACancelledIndexLeavesNothing(t *testing.T) {
	dir := t.TempDir()
	b := openBatch(t, dir)
	if _, err := add(b, 1, "k", "x"); err != nil {
		t.Fatal(err)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := b.Index(cctx, []byte("{}\n")); code(err) != toolerr.CodeCancelled {
		t.Errorf("%v", err)
	}
	if err := b.Discard(); err != nil || names(t, dir) != "" {
		t.Errorf("%v, left: %s", err, names(t, dir))
	}
}
