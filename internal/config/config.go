// Package config reads bucket-mcp's configuration (design §2).
//
// One instance serves one S3 principal and one GCP principal; several accounts
// are several registrations with their own --config. The file holds names, not
// credentials.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/nlink-jp/toml"

	"github.com/nlink-jp/bucket-mcp/internal/textpage"
)

// Defaults and ceilings (design §2).
const (
	DefaultReadDefaultBytes = 64 << 10
	DefaultReadMaxBytes     = 1 << 20
	DefaultListDefault      = 1000
	DefaultListMax          = 10000
	DefaultDownloadMaxBytes = 1 << 30
	DefaultBatchMaxObjects  = 10000
	DefaultBatchMaxBytes    = 1 << 30

	ceilingReadMaxBytes = 2 << 20
	ceilingListMax      = 50000
	ceilingDownload     = 5 << 40 // and for a batch
	ceilingBatchObjects = 50000
)

// AWS is the [aws] section.
type AWS struct {
	Profile string
	Region  string
}

// GCP is the [gcp] section.
type GCP struct {
	Project string
	// ServiceAccount is who to act as; "" is the signed-in user.
	ServiceAccount string
}

// Limits is the [limits] section.
type Limits struct {
	ReadDefaultBytes int64
	ReadMaxBytes     int64
	ListDefault      int
	ListMax          int
	DownloadMaxBytes int64
	// For one call of download_objects.
	BatchMaxObjects int
	BatchMaxBytes   int64
}

// Config is the resolved configuration. AWS or GCP is nil when its section is
// not in the file.
type Config struct {
	AWS    *AWS
	GCP    *GCP
	Limits Limits
	Path   string // the file read, absolute
}

type file struct {
	AWS *struct {
		Profile *string `toml:"profile"`
		Region  *string `toml:"region"`
	} `toml:"aws"`
	GCP *struct {
		Project        *string `toml:"project"`
		ServiceAccount *string `toml:"impersonate_service_account"`
	} `toml:"gcp"`
	Limits struct {
		ReadDefaultBytes *string `toml:"read_default_bytes"`
		ReadMaxBytes     *string `toml:"read_max_bytes"`
		ListDefault      *int    `toml:"list_default"`
		ListMax          *int    `toml:"list_max"`
		DownloadMaxBytes *string `toml:"download_max_bytes"`
		BatchMaxObjects  *int    `toml:"batch_max_objects"`
		BatchMaxBytes    *string `toml:"batch_max_bytes"`
	} `toml:"limits"`
}

const example = `[aws]
profile = "example-readonly"

[gcp]
project = "example-project"`

// DefaultPath is ~/.config/bucket-mcp/config.toml.
func DefaultPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", errors.New("the home directory is unknown; name the config with --config")
	}
	return filepath.Join(home, ".config", "bucket-mcp", "config.toml"), nil
}

// expandHome replaces a leading ~/ with the home directory. An MCP client
// starts the server without a shell, so nothing else would do it. No other
// shell notation is expanded.
func expandHome(path string) (string, error) {
	rest, ok := strings.CutPrefix(path, "~/")
	if !ok {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", errors.New("the home directory is unknown; give --config an absolute path")
	}
	return filepath.Join(home, rest), nil
}

// Load reads the config. named says the operator gave path with --config: then
// only that file counts, and one that is not there is an error rather than a
// reason to run as whoever the default file names.
func Load(path string, named bool) (*Config, error) {
	if named && path == "" {
		return nil, errors.New("--config is empty; give a path or leave the flag out")
	}
	if !named {
		p, err := DefaultPath()
		if err != nil {
			return nil, err
		}
		path = p
	} else {
		p, err := expandHome(path)
		if err != nil {
			return nil, err
		}
		path = p
	}
	var f file
	if _, err := toml.DecodeFile(path, &f); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			if named && !filepath.IsAbs(path) {
				return nil, fmt.Errorf("config %s does not exist; give an absolute path (only a leading ~/ is expanded)", path)
			}
			if named {
				return nil, fmt.Errorf("config %s does not exist", path)
			}
			return nil, fmt.Errorf("no config at %s; create it, with the sections you need, for example:\n\n%s\n", path, example)
		}
		return nil, fmt.Errorf("config %s: %s", path, describe(err))
	}
	cfg, err := resolve(&f)
	if err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	if cfg.Path, err = filepath.Abs(path); err != nil {
		return nil, fmt.Errorf("config %s: its place is unknown: %w", path, err)
	}
	return cfg, nil
}

// describe says where a file is wrong without quoting what it holds.
func describe(err error) string {
	var parse *toml.ParseError
	var unknown *toml.UnknownKeysError
	var decode *toml.DecodeError
	switch {
	case errors.As(err, &parse):
		return fmt.Sprintf("not valid TOML at line %d, column %d", parse.Line, parse.Column)
	case errors.As(err, &unknown):
		names := make([]string, len(unknown.Keys))
		for i, k := range unknown.Keys {
			names[i] = k.String()
			// A name that would act on the terminal is quoted.
			if strings.ContainsFunc(names[i], func(r rune) bool { return !unicode.IsPrint(r) }) {
				names[i] = strconv.Quote(names[i])
			}
		}
		return "unknown key(s): " + strings.Join(names, ", ")
	case errors.As(err, &decode):
		return fmt.Sprintf("line %d: %s has a value of the wrong type", decode.Line, decode.Key)
	}
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return pathErr.Err.Error()
	}
	return "cannot be read"
}

func resolve(f *file) (*Config, error) {
	cfg := &Config{}
	if f.AWS != nil {
		a := &AWS{}
		if f.AWS.Profile == nil {
			return nil, errors.New("[aws] needs profile")
		}
		if err := text(&a.Profile, f.AWS.Profile, "[aws] profile"); err != nil {
			return nil, err
		}
		if err := text(&a.Region, f.AWS.Region, "[aws] region"); err != nil {
			return nil, err
		}
		cfg.AWS = a
	}
	if f.GCP != nil {
		g := &GCP{}
		if err := text(&g.Project, f.GCP.Project, "[gcp] project"); err != nil {
			return nil, err
		}
		const sa = "[gcp] impersonate_service_account"
		if err := text(&g.ServiceAccount, f.GCP.ServiceAccount, sa); err != nil {
			return nil, err
		}
		if g.ServiceAccount != "" && !serviceAccount.MatchString(g.ServiceAccount) {
			return nil, errors.New(sa + " is not a service account's email address")
		}
		cfg.GCP = g
	}
	if cfg.AWS == nil && cfg.GCP == nil {
		return nil, errors.New("neither [aws] nor [gcp] is present; add the one you use")
	}

	l := &cfg.Limits
	var err error
	if l.ReadDefaultBytes, l.ReadMaxBytes, err = pair(
		"read_default_bytes", "read_max_bytes",
		f.Limits.ReadDefaultBytes, f.Limits.ReadMaxBytes, ParseSize,
		DefaultReadDefaultBytes, DefaultReadMaxBytes, textpage.MinBytes, ceilingReadMaxBytes); err != nil {
		return nil, err
	}
	count := func(n int) (int64, error) { return int64(n), nil }
	def, max, err := pair("list_default", "list_max", f.Limits.ListDefault, f.Limits.ListMax, count,
		DefaultListDefault, DefaultListMax, 1, ceilingListMax)
	if err != nil {
		return nil, err
	}
	l.ListDefault, l.ListMax = int(def), int(max)
	if _, l.DownloadMaxBytes, err = pair("", "download_max_bytes", nil, f.Limits.DownloadMaxBytes, ParseSize,
		DefaultDownloadMaxBytes, DefaultDownloadMaxBytes, 1, ceilingDownload); err != nil {
		return nil, err
	}
	_, max, err = pair("", "batch_max_objects", nil, f.Limits.BatchMaxObjects, count, DefaultBatchMaxObjects, DefaultBatchMaxObjects, 1, ceilingBatchObjects)
	if err != nil {
		return nil, err
	}
	l.BatchMaxObjects = int(max)
	if _, l.BatchMaxBytes, err = pair("", "batch_max_bytes", nil, f.Limits.BatchMaxBytes, ParseSize,
		DefaultBatchMaxBytes, DefaultBatchMaxBytes, 1, ceilingDownload); err != nil {
		return nil, err
	}
	return cfg, nil
}

// text copies a string key that is present. A key that is there but blank is
// an error: it names nothing, and guessing would pick a principal.
func text(dst, src *string, name string) error {
	if src == nil {
		return nil
	}
	if *src == "" || *src != strings.TrimSpace(*src) {
		return fmt.Errorf("%s is empty or has spaces around it; remove the key if it is not used", name)
	}
	*dst = *src
	return nil
}

// serviceAccount is the form that goes into a request path: an address and
// nothing that could change the path.
var serviceAccount = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*@[A-Za-z0-9][A-Za-z0-9.-]*$`)

// pair resolves a default and its maximum. Only a written value can be wrong:
// a default left out follows a maximum set below it.
func pair[T any](defName, maxName string, defIn, maxIn *T, read func(T) (int64, error), def, max, floor, ceiling int64) (int64, int64, error) {
	if maxIn != nil {
		n, err := read(*maxIn)
		if err != nil {
			return 0, 0, fmt.Errorf("[limits] %s: %w", maxName, err)
		}
		if n < floor || n > ceiling {
			return 0, 0, fmt.Errorf("[limits] %s must be %d to %d", maxName, floor, ceiling)
		}
		max = n
	}
	if defIn == nil {
		return min(def, max), max, nil
	}
	n, err := read(*defIn)
	if err != nil {
		return 0, 0, fmt.Errorf("[limits] %s: %w", defName, err)
	}
	if n < floor || n > max {
		return 0, 0, fmt.Errorf("[limits] %s must be %d to %s (%d)", defName, floor, maxName, max)
	}
	return n, max, nil
}

var sizePattern = regexp.MustCompile(`^([0-9]{1,12})(\.[0-9]{1,6})?([KMG]i?B)?$`)

// ParseSize reads "64KiB", "1.5MiB", "1GB" or a bare number of bytes. KiB, MiB
// and GiB are powers of 1024; KB, MB and GB powers of 1000.
func ParseSize(s string) (int64, error) {
	m := sizePattern.FindStringSubmatch(s)
	if m == nil || (m[2] != "" && m[3] == "") {
		return 0, errors.New(`not a size; write it as "64KiB", "1MiB" or a number of bytes`)
	}
	mult := map[string]float64{"": 1, "KB": 1e3, "MB": 1e6, "GB": 1e9, "KiB": 1 << 10, "MiB": 1 << 20, "GiB": 1 << 30}[m[3]]
	f, err := strconv.ParseFloat(m[1]+m[2], 64)
	if err != nil || f*mult > 1<<62 {
		return 0, errors.New("the size is out of range")
	}
	return int64(f * mult), nil
}
