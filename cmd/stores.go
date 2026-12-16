package cmd

import (
	"os"

	"github.com/nlink-jp/bucket-mcp/internal/config"
	"github.com/nlink-jp/bucket-mcp/internal/doctor"
	"github.com/nlink-jp/bucket-mcp/internal/gcsstore"
	"github.com/nlink-jp/bucket-mcp/internal/objuri"
	"github.com/nlink-jp/bucket-mcp/internal/s3store"
)

// openStores clears the environment and makes the configured providers. serve
// and doctor share it, so that doctor checks the principals serve would use.
// ignored is told about variables that have no effect.
func openStores(cfg *config.Config, ignored func(msg string)) map[objuri.Provider]doctor.Provider {
	// Not only with [aws]: no child or library of this process may pick another
	// principal up.
	if s3store.ClearEnv() {
		ignored("AWS_ environment variables are ignored; the config's profile decides the principal")
	}
	if os.Getenv("GOOGLE_APPLICATION_CREDENTIALS") != "" {
		ignored("GOOGLE_APPLICATION_CREDENTIALS is ignored; only gcloud's Application Default Credentials file is used")
	}
	stores := map[objuri.Provider]doctor.Provider{}
	if cfg.AWS != nil {
		stores[objuri.S3] = s3store.New(cfg.AWS.Profile, cfg.AWS.Region)
	}
	if cfg.GCP != nil {
		stores[objuri.GCS] = gcsstore.New(cfg.GCP.Project, cfg.GCP.ServiceAccount)
	}
	return stores
}
