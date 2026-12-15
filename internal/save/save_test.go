package save

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/nlink-jp/mcptool"
	"github.com/nlink-jp/mcptool/workdir"
	"github.com/nlink-jp/pathguard"
	pgwd "github.com/nlink-jp/pathguard/workdir"

	"github.com/nlink-jp/bucket-mcp/internal/toolerr"
)

var ctx = context.Background()

func judge(own ...string) workdir.Resolver {
	var places []pathguard.Place
	for _, p := range own {
		places = append(places, pathguard.ServerDir(p, ""))
	}
	return workdir.New(pgwd.Options{Protected: places})
}

func code(err error) string {
	var te *mcptool.Error
	if !errors.As(err, &te) {
		return fmt.Sprint("not a tool error: ", err)
	}
	return te.Code
}

func detail(err error, key string) any {
	var te *mcptool.Error
	if !errors.As(err, &te) {
		return nil
	}
	return te.Details[key]
}

// put stores content as a call would.
func put(ctx context.Context, dir, name, content string, overwrite bool) (string, error) {
	t, err := Open(judge(), dir, name, overwrite)
	if err != nil {
		return "", err
	}
	defer func() { _ = t.Close() }()
	return t.Write(ctx, strings.NewReader(content), int64(len(content)), "")
}

// names lists what is in <dir>/bucket-mcp.
func names(t *testing.T, dir string) string {
	t.Helper()
	es, err := os.ReadDir(filepath.Join(dir, Subdir))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return strings.Join(out, " ")
}

func TestAFileIsStored(t *testing.T) {
	dir := t.TempDir()
	tg, err := Open(judge(), dir, "a b.bin", false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tg.Close() }()
	// The CRC32C of "123456789" is the published check value e3069283.
	sum, err := tg.Write(ctx, strings.NewReader("123456789"), 9, "4waSgw==")
	if err != nil {
		t.Fatal(err)
	}
	want := sha256.Sum256([]byte("123456789"))
	real, _ := filepath.EvalSymlinks(dir)
	if sum != hex.EncodeToString(want[:]) || tg.WorkDir != real || tg.Rel() != "bucket-mcp/a b.bin" || tg.Path != filepath.Join(real, Subdir, "a b.bin") {
		t.Errorf("%s %+v", sum, tg)
	}
	if got, err := os.ReadFile(tg.Path); string(got) != "123456789" {
		t.Errorf("%q, %v", got, err)
	}
	if got := names(t, dir); got != "a b.bin" {
		t.Errorf("left: %s", got)
	}
	if runtime.GOOS == "windows" {
		return
	}
	for p, want := range map[string]os.FileMode{filepath.Dir(tg.Path): 0o700, tg.Path: 0o600} {
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != want {
			t.Errorf("%s: %v, %v", p, fi.Mode(), err)
		}
	}
	// A replaced file is 0600 too.
	if err := os.Chmod(tg.Path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := put(ctx, dir, "a b.bin", "new", true); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(tg.Path); fi.Mode().Perm() != 0o600 || fi.Size() != 3 {
		t.Errorf("%v %d", fi.Mode(), fi.Size())
	}
}

func TestWhatIsThereStays(t *testing.T) {
	dir := t.TempDir()
	if _, err := put(ctx, dir, "file", "old", false); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(dir, Subdir)
	outside := filepath.Join(dir, "outside")
	for _, err := range []error{
		os.Mkdir(filepath.Join(sub, "directory"), 0o700), os.WriteFile(outside, []byte("mine"), 0o600),
		os.Symlink(outside, filepath.Join(sub, "symlink")),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name      string
		overwrite bool
	}{{"file", false}, {"directory", false}, {"directory", true}, {"symlink", false}, {"symlink", true}} {
		if _, err := put(ctx, dir, c.name, "new", c.overwrite); code(err) != toolerr.CodeFileExists || detail(err, "kind") != c.name {
			t.Errorf("%+v: %v", c, err)
		}
	}
	for p, want := range map[string]string{filepath.Join(sub, "file"): "old", outside: "mine"} {
		if got, _ := os.ReadFile(p); string(got) != want {
			t.Errorf("%s: %q", p, got)
		}
	}
	if got := names(t, dir); got != "directory file symlink" {
		t.Errorf("left: %s", got)
	}
}

type failing struct{ err error }

func (f failing) Read([]byte) (int, error) { return 0, f.err }

// step replaces one of the points where a test steps in.
func step[T any](t *testing.T, at *T, with T) {
	old := *at
	*at = with
	t.Cleanup(func() { *at = old })
}

// After any failure the name is as it was and nothing else is left.
func TestAFailureLeavesNothing(t *testing.T) {
	theirs := mcptool.NewError(toolerr.CodeUpstreamError, "cut").AsRetryable()
	for _, c := range []struct {
		name   string
		body   io.Reader
		size   int64
		crc    string
		cancel string // "" never, "body", "place"
		rename error
		want   string
	}{
		{name: "cut", body: io.MultiReader(strings.NewReader("ab"), failing{theirs}), size: 4, want: toolerr.CodeUpstreamError},
		{name: "short", body: strings.NewReader("abc"), size: 4, want: toolerr.CodeIntegrityFailed},
		{name: "long", body: strings.NewReader("abcde"), size: 4, want: toolerr.CodeIntegrityFailed},
		{name: "longer than nothing", body: strings.NewReader("a"), size: 0, want: toolerr.CodeIntegrityFailed},
		{name: "checksum", body: strings.NewReader("abcd"), size: 4, crc: "AAAAAA==", want: toolerr.CodeIntegrityFailed},
		{name: "cancelled in the body", body: strings.NewReader("ab"), size: 4, cancel: "body", want: toolerr.CodeCancelled},
		{name: "cancelled at the end", body: strings.NewReader("abcd"), size: 4, cancel: "place", want: toolerr.CodeCancelled},
		{name: "rename", body: strings.NewReader("abcd"), size: 4, rename: errors.New("no"), want: toolerr.CodeWriteFailed},
	} {
		for _, overwrite := range []bool{false, true} {
			t.Run(fmt.Sprint(c.name, overwrite), func(t *testing.T) {
				dir := t.TempDir()
				left := ""
				if overwrite {
					if _, err := put(ctx, dir, "k", "old", false); err != nil {
						t.Fatal(err)
					}
					left = "k"
				}
				cctx, cancel := context.WithCancel(ctx)
				defer cancel()
				body := c.body
				if s, ok := body.(io.Seeker); ok {
					_, _ = s.Seek(0, io.SeekStart)
				}
				if c.cancel == "body" {
					body = io.MultiReader(body, readFunc(func([]byte) (int, error) { cancel(); return 0, theirs }))
				}
				if c.cancel == "place" {
					step(t, &beforePlace, func() { cancel() })
				}
				if c.rename != nil {
					step(t, &rename, func(*os.Root, string, string) error { return c.rename })
				}
				tg, err := Open(judge(), dir, "k", overwrite)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tg.Close() }()
				if _, err := tg.Write(cctx, body, c.size, c.crc); code(err) != c.want {
					t.Errorf("%v, want %s", err, c.want)
				}
				if got := names(t, dir); got != left {
					t.Errorf("left: %q, want %q", got, left)
				}
				if overwrite {
					if got, _ := os.ReadFile(tg.Path); string(got) != "old" {
						t.Errorf("the old file holds %q", got)
					}
				}
			})
		}
	}
}

type readFunc func([]byte) (int, error)

func (f readFunc) Read(p []byte) (int, error) { return f(p) }

// Nothing is written through a link, planted before the call or in the middle.
func TestALinkIsNotFollowed(t *testing.T) {
	for _, target := range []string{"out", "in"} { // os.Root alone follows one that stays inside
		for _, when := range []string{"before", "during"} {
			dir := t.TempDir()
			victim := filepath.Join(dir, "victim")
			if target == "out" {
				victim = filepath.Join(t.TempDir(), "victim")
			}
			if err := os.Mkdir(victim, 0o700); err != nil {
				t.Fatal(err)
			}
			to := victim
			if target == "in" {
				to = "victim"
			}
			sub := filepath.Join(dir, Subdir)
			plant := func() {
				_ = os.Remove(sub)
				if err := os.Symlink(to, sub); err != nil {
					t.Fatal(err)
				}
			}
			if when == "before" {
				plant()
			} else {
				step(t, &beforeOpen, plant)
			}
			_, err := put(ctx, dir, "k", "x", true)
			if c := code(err); c != workdir.CodeDenied && !(when == "during" && target == "out" && c == toolerr.CodeWriteFailed) {
				t.Errorf("%s, %s: %v", target, when, err)
			}
			if es, _ := os.ReadDir(victim); len(es) != 0 {
				t.Errorf("%s, %s: written through the link", target, when)
			}
			beforeOpen = func() {}
		}
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, Subdir), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := put(ctx, dir, "k", "x", true); code(err) != workdir.CodeDenied || detail(err, "kind") != "file" {
		t.Errorf("a file in the directory's place: %v", err)
	}
}

// The directory held open stays the one that was judged.
func TestASwapAfterOpeningChangesNothing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("an open directory cannot be moved")
	}
	dir, victim := t.TempDir(), t.TempDir()
	tg, err := Open(judge(), dir, "k", false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tg.Close() }()
	sub := filepath.Join(dir, Subdir)
	if err := errors.Join(os.Rename(sub, sub+".moved"), os.Symlink(victim, sub)); err != nil {
		t.Fatal(err)
	}
	if _, err := tg.Write(ctx, strings.NewReader("x"), 1, ""); err != nil {
		t.Fatal(err)
	}
	if es, _ := os.ReadDir(victim); len(es) != 0 {
		t.Error("written through the link")
	}
}

func TestTheOpenedWorkDirectoryIsJudged(t *testing.T) {
	guarded := t.TempDir()
	link := filepath.Join(t.TempDir(), "wd")
	if err := os.Symlink(guarded, link); err != nil {
		t.Fatal(err)
	}
	// As if link had been a plain directory when it was judged.
	if _, err := Open(judge(guarded), link, "k", false); code(err) != workdir.CodeDenied {
		t.Errorf("%v", err)
	}
	if es, _ := os.ReadDir(guarded); len(es) != 0 {
		t.Error("something was made there")
	}

	// The file system's root is refused itself, not what is beneath it.
	link = filepath.Join(t.TempDir(), "wd")
	if err := os.Symlink(filepath.VolumeName(guarded)+string(filepath.Separator), link); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(judge(), link, "k", false); code(err) != workdir.CodeDenied {
		t.Errorf("%v", err)
	}
}

// Of calls for one name, one wins, and its content is whole.
func TestTwoCallsForOneName(t *testing.T) {
	for range 20 {
		dir := t.TempDir()
		var wg sync.WaitGroup
		sums, errs := make([]string, 4), make([]error, 4)
		for i := range sums {
			wg.Add(1)
			go func() {
				defer wg.Done()
				sums[i], errs[i] = put(ctx, dir, "k", strings.Repeat(string(rune('a'+i)), 1<<20), false)
			}()
		}
		wg.Wait()
		got, err := os.ReadFile(filepath.Join(dir, Subdir, "k"))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(got)
		won := 0
		for i, err := range errs {
			switch {
			case err == nil && sums[i] == hex.EncodeToString(sum[:]):
				won++
			case code(err) != toolerr.CodeFileExists:
				t.Errorf("%d: %s, %v", i, sums[i], err)
			}
		}
		if won != 1 || names(t, dir) != "k" {
			t.Errorf("%d won; left: %s", won, names(t, dir))
		}
	}
}

func TestLocalFailuresNameNoPath(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("needs permissions that bind")
	}
	dir := t.TempDir()
	if _, err := put(ctx, dir, "k", "x", false); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(dir, Subdir)
	if err := os.Chmod(sub, 0o500); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(sub, 0o700) }()
	if _, err := put(ctx, dir, "other", "x", false); code(err) != toolerr.CodeWriteFailed || strings.Contains(err.Error(), dir) || !strings.Contains(err.Error(), "permission") {
		t.Errorf("%v", err)
	}
}

func TestName(t *testing.T) {
	s := func(v string) *string { return &v }
	for _, c := range []struct {
		filename *string
		key, ok  string
	}{
		{nil, "a/b/c.txt", "c.txt"}, {nil, "c", "c"}, {nil, "日本 語.csv", "日本 語.csv"}, {nil, "a%2Fb", "a%2Fb"},
		{s("x"), "a/..", "x"}, {nil, strings.Repeat("x", 200), strings.Repeat("x", 200)},
		{s("console.txt"), "", "console.txt"}, {s("COM10"), "", "COM10"}, {s("a.nul"), "", "a.nul"},
		{nil, "a/", ""}, {nil, "a/..", ""}, {nil, "a/.mcp.json", ""}, {nil, `a\b`, ""}, {nil, "a:b", ""},
		{nil, strings.Repeat("x", 201), ""}, {nil, strings.Repeat("あ", 67), ""}, {nil, "a\x01", ""}, {nil, "a‮b", ""}, {nil, "a​b", ""},
		{nil, "a.", ""}, {nil, "a ", ""}, {nil, "a　", ""}, {nil, "a\xff", ""},
		{s(""), "good", ""}, {s("a/b"), "good", ""}, {s(".."), "good", ""},
		{nil, "con", ""}, {nil, "NUL.txt", ""}, {nil, "com1.tar.gz", ""}, {nil, "LPT¹", ""}, {nil, "aux .txt", ""}, {nil, "CONIN$", ""},
	} {
		got, err := Name(c.filename, c.key)
		if c.ok != "" && (got != c.ok || err != nil) {
			t.Errorf("%q: %q, %v", c.key, got, err)
		}
		if c.ok == "" && (code(err) != toolerr.CodeInvalidArguments || detail(err, "argument") != "filename") {
			t.Errorf("%q: %q, %v", c.key, got, err)
		}
	}
}

// The copy is checked against a size larger than its buffer.
func TestLargeContent(t *testing.T) {
	content := bytes.Repeat([]byte("0123456789abcdef"), 60000)
	sum, err := put(ctx, t.TempDir(), "k", string(content), false)
	if want := sha256.Sum256(content); err != nil || sum != hex.EncodeToString(want[:]) {
		t.Errorf("%s, %v", sum, err)
	}
}
