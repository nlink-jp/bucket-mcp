package cmd

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/nlink-jp/mcptool"
	"github.com/nlink-jp/mcptool/serve"
	"github.com/spf13/cobra"

	"github.com/nlink-jp/bucket-mcp/internal/config"
	"github.com/nlink-jp/bucket-mcp/internal/gcsstore"
	"github.com/nlink-jp/bucket-mcp/internal/objuri"
	"github.com/nlink-jp/bucket-mcp/internal/s3store"
	"github.com/nlink-jp/bucket-mcp/internal/save"
	"github.com/nlink-jp/bucket-mcp/internal/tools"
)

// workers lets a list or a stat answer while a long read runs (design §1).
const workers = 4

func newServe(s streams) *cobra.Command {
	var path string
	c := &cobra.Command{
		Use:   "serve",
		Short: "Serve MCP over stdin and stdout",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load(path, cmd.Flags().Changed("config"))
			if err != nil {
				return err
			}
			logger := slog.New(slog.NewTextHandler(s.err, &slog.HandlerOptions{Level: slog.LevelWarn}))
			srv, err := newServer(cfg, logger)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			if ctx == nil {
				ctx = context.Background()
			}
			return serve.Run(ctx, srv, serve.Options{Stdin: s.in, Stdout: s.out, Logger: logger})
		},
	}
	c.Flags().StringVar(&path, "config", "", "config file (default ~/.config/bucket-mcp/config.toml)")
	return c
}

func newServer(cfg *config.Config, logger *slog.Logger) (*mcptool.Server, error) {
	// Not only with [aws]: no child or library of this process may pick another
	// principal up.
	if s3store.ClearEnv() {
		logger.Warn("AWS_ environment variables are ignored; the config's profile decides the principal")
	}
	if os.Getenv("GOOGLE_APPLICATION_CREDENTIALS") != "" {
		logger.Warn("GOOGLE_APPLICATION_CREDENTIALS is ignored; only gcloud's Application Default Credentials file is used")
	}
	stores := tools.Stores{}
	if cfg.AWS != nil {
		stores[objuri.S3] = s3store.New(cfg.AWS.Profile, cfg.AWS.Region)
	}
	if cfg.GCP != nil {
		stores[objuri.GCS] = gcsstore.New(cfg.GCP.Project, cfg.GCP.ServiceAccount)
	}
	srv, err := mcptool.New(mcptool.Info{Name: "bucket-mcp", Version: Version, Instructions: tools.Instructions}, mcptool.Options{Workers: workers, Logger: logger})
	if err != nil {
		return nil, err
	}
	if err := tools.Register(srv, stores, cfg.Limits, ownPlaces(cfg.Path)); err != nil {
		return nil, err
	}
	return srv, nil
}

// ownPlaces are what no download may reach: the config in use and the default
// config directory. The directory of a config named with --config can hold
// those of other instances; a download lands there only when that directory is
// itself called bucket-mcp, so only then is all of it out of reach. Otherwise
// a config in the home directory would close every work directory below it.
func ownPlaces(configPath string) []string {
	own := []string{configPath}
	if p, err := config.DefaultPath(); err == nil {
		own = append(own, filepath.Dir(p))
	}
	// The config may be a link, and so may its directory: the configs beside
	// the link and beside what it leads to are both out of reach.
	dirs := []string{filepath.Dir(configPath)}
	if real, err := filepath.EvalSymlinks(configPath); err == nil {
		dirs = append(dirs, filepath.Dir(real))
	}
	for _, dir := range dirs {
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			dir = real
		}
		if strings.EqualFold(filepath.Base(dir), save.Subdir) {
			own = append(own, dir)
		}
	}
	return own
}
