package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func load(t *testing.T, body string) (*Config, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "c.toml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(p, true)
}

func TestDefaults(t *testing.T) {
	cfg, err := load(t, "[aws]\nprofile = \"p\"\n")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AWS.Profile != "p" || cfg.AWS.Region != "" || cfg.GCP != nil {
		t.Errorf("%+v", cfg)
	}
	if cfg.Limits != (Limits{64 << 10, 1 << 20, 1000, 10000, 1 << 30, 10000, 1 << 30}) {
		t.Errorf("limits %+v", cfg.Limits)
	}
}

func TestAnEmptyGCPSectionMeansUseGCP(t *testing.T) {
	cfg, err := load(t, "[gcp]\n")
	if err != nil || cfg.GCP == nil || cfg.AWS != nil {
		t.Fatalf("%+v, %v", cfg, err)
	}
}

// A default that was not written follows a lower maximum; one that was written
// and does not fit is an error.
func TestLimits(t *testing.T) {
	for _, c := range []struct {
		body string
		want Limits
	}{
		{"list_max = 500", Limits{64 << 10, 1 << 20, 500, 500, 1 << 30, 10000, 1 << 30}},
		{"list_max = 50000", Limits{64 << 10, 1 << 20, 1000, 50000, 1 << 30, 10000, 1 << 30}},
		{"list_default = 10000", Limits{64 << 10, 1 << 20, 10000, 10000, 1 << 30, 10000, 1 << 30}},
		{`read_max_bytes = "32KiB"`, Limits{32 << 10, 32 << 10, 1000, 10000, 1 << 30, 10000, 1 << 30}},
		{`download_max_bytes = "5120GiB"`, Limits{64 << 10, 1 << 20, 1000, 10000, 5 << 40, 10000, 1 << 30}},
		{"batch_max_objects = 50000\n" + `batch_max_bytes = "5120GiB"`, Limits{64 << 10, 1 << 20, 1000, 10000, 1 << 30, 50000, 5 << 40}},
		{"batch_max_objects = 1\n" + `batch_max_bytes = "1"`, Limits{64 << 10, 1 << 20, 1000, 10000, 1 << 30, 1, 1}},
		{`read_max_bytes = "2MiB"` + "\n" + `read_default_bytes = "16"`, Limits{16, 2 << 20, 1000, 10000, 1 << 30, 10000, 1 << 30}},
	} {
		cfg, err := load(t, "[gcp]\n[limits]\n"+c.body)
		if err != nil || cfg.Limits != c.want {
			t.Errorf("%s: %+v, %v", c.body, cfg, err)
		}
	}
	for _, body := range []string{
		`download_max_bytes = "0"`, `download_max_bytes = "5121GiB"`, `download_max_bytes = ""`,
		"batch_max_objects = 0", "batch_max_objects = 50001", `batch_max_objects = "1"`, `batch_max_bytes = "0"`, `batch_max_bytes = "5121GiB"`, "batch_max_bytes = 1",
		"list_max = 0", "list_max = 50001", "list_max = -1", "list_default = 0", "list_default = 10001",
		"list_default = 600\nlist_max = 500",
		`read_max_bytes = "2.1MiB"`, `read_max_bytes = "15"`, `read_default_bytes = "15"`, `read_default_bytes = "2MiB"`,
		`read_max_bytes = ""`, `read_max_bytes = "nanMiB"`, `read_max_bytes = "-1KiB"`, `read_max_bytes = 1024`,
	} {
		if cfg, err := load(t, "[gcp]\n[limits]\n"+body); err == nil {
			t.Errorf("%s was accepted: %+v", body, cfg.Limits)
		}
	}
}

func TestRefusals(t *testing.T) {
	for name, c := range map[string]struct{ body, want string }{
		"no provider":         {"", "neither [aws] nor [gcp]"},
		"aws without profile": {"[aws]\nregion = \"r\"", "[aws] needs profile"},
		"empty profile":       {"[aws]\nprofile = \"\"", "[aws] profile"},
		"blank profile":       {"[aws]\nprofile = \" \"", "[aws] profile"},
		"empty region":        {"[aws]\nprofile = \"p\"\nregion = \"\"", "[aws] region"},
		"empty project":       {"[gcp]\nproject = \"\"", "[gcp] project"},
		"empty account":       {"[gcp]\nimpersonate_service_account = \"\"", "impersonate_service_account"},
		"account with a path": {"[gcp]\nimpersonate_service_account = \"a/b@c\"", "impersonate_service_account"},
		"unknown key":         {"[aws]\nprofile = \"p\"\naccess_key = \"x\"", "aws.access_key"},
		"unknown section":     {"[gcp]\n[azure]\n", "azure"},
	} {
		if _, err := load(t, c.body); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want it to say %q", name, err, c.want)
		}
	}
}

// A file that cannot be read says where, never what it holds.
func TestErrorsDoNotQuoteTheFile(t *testing.T) {
	const mark = "SECRETMARK"
	for _, body := range []string{
		"[aws]\nprofile = " + mark, "[aws]\nprofile = \"" + mark, mark, "[aws]\nprofile = [\"" + mark + "\"]",
		"[gcp]\n[limits]\nlist_max = \"" + mark + "\"", "[gcp]\n[limits]\nread_max_bytes = \"" + mark + "\"",
		"[aws]\nprofile = \"" + mark + " \"",
	} {
		_, err := load(t, body)
		if err == nil || strings.Contains(err.Error(), mark) {
			t.Errorf("%q: %v", body, err)
		}
	}
}

// The names of unknown keys are shown, but do not act on the terminal.
func TestUnknownKeysArePrintable(t *testing.T) {
	_, err := load(t, "\"\\u001b[2Jx\" = 1\n[aws]\nprofile = \"p\"\nother = 1\n")
	if err == nil || strings.Contains(err.Error(), "\x1b") || !strings.Contains(err.Error(), `\x1b[2Jx`) || !strings.Contains(err.Error(), "aws.other") {
		t.Errorf("%q", err)
	}
}

// A file named with --config that is not there is an error even when the
// default file is: falling back would run as another principal.
func TestANamedFileIsTheOnlyOneRead(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	def := filepath.Join(home, ".config", "bucket-mcp", "config.toml")

	if _, err := Load("", false); err == nil || !strings.Contains(err.Error(), def) || !strings.Contains(err.Error(), "[aws]") {
		t.Errorf("no default file: %v, want its place and an example", err)
	}
	if err := os.MkdirAll(filepath.Dir(def), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(def, []byte("[gcp]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load("", false); err != nil {
		t.Errorf("the default file: %v", err)
	}
	if _, err := Load(filepath.Join(home, "other.toml"), true); err == nil {
		t.Error("a missing named file fell back to the default one")
	}
	if _, err := Load("", true); err == nil {
		t.Error("an empty --config fell back to the default file")
	}
}

// An MCP client passes --config without a shell, so ~/ arrives as it is.
func TestANamedFileUnderTheHomeDirectory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Chdir(t.TempDir())
	want := filepath.Join(home, "sub", "other.toml")
	if err := os.MkdirAll(filepath.Dir(want), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(want, []byte("[gcp]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load("~/sub/other.toml", true)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Path != want {
		t.Errorf("the config in use is %q, want %q", cfg.Path, want)
	}

	const hint = "give an absolute path"
	for _, path := range []string{"~someone/other.toml", `~\sub\other.toml`, "$HOME/sub/other.toml", "sub/other.toml", "~"} {
		if _, err := Load(path, true); err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), hint) {
			t.Errorf("%q: %v, want the path and %q", path, err, hint)
		}
	}
	// Where a file was looked for is shown, not how it was written.
	missing := filepath.Join(home, "no.toml")
	for _, path := range []string{"~/no.toml", missing} {
		if _, err := Load(path, true); err == nil || !strings.Contains(err.Error(), missing) || strings.Contains(err.Error(), hint) {
			t.Errorf("%q: %v, want %q and no hint", path, err, missing)
		}
	}
}

func TestParseSize(t *testing.T) {
	for in, want := range map[string]int64{"0": 0, "1048576": 1 << 20, "64KiB": 64 << 10, "1.5MiB": 3 << 19, "1GiB": 1 << 30, "1KB": 1000, "2MB": 2e6, "1GB": 1e9} {
		if got, err := ParseSize(in); err != nil || got != want {
			t.Errorf("ParseSize(%q) = %d, %v", in, got, err)
		}
	}
	for _, in := range []string{"", " 1", "1 KiB", "1.5", "1kib", "1TiB", "inf", "nan", "1e3", "0x10", "-1", "999999999999GiB", "1B"} {
		if got, err := ParseSize(in); err == nil {
			t.Errorf("ParseSize(%q) = %d, want an error", in, got)
		}
	}
}
