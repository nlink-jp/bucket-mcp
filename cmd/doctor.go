package cmd

import (
	"context"
	"errors"
	"fmt"

	"github.com/nlink-jp/mcptool"
	"github.com/spf13/cobra"

	"github.com/nlink-jp/bucket-mcp/internal/config"
	"github.com/nlink-jp/bucket-mcp/internal/doctor"
	"github.com/nlink-jp/bucket-mcp/internal/objuri"
)

var errChecksFailed = errors.New("a check failed")

func newDoctor() *cobra.Command {
	var path string
	c := &cobra.Command{
		Use:   "doctor [URI ...]",
		Short: "Check the config, the credentials and what they can read",
		Long: `doctor gets the credentials the config names and reads each URI with them, the
way the server would, and names the permission that is missing. It only reads:
of an object, the first byte, which it does not show.

Give an object's URI to check that content can be read (s3://bucket/key or
gs://bucket/key). A bucket alone, or a URI that ends in /, is only listed.

Run it in your own terminal: an agent's sandbox hides the credentials, so there
it fails although the server works. For a server registered with --config, pass
the same --config. It does not look at how the server is registered, and the
server may be started with another PATH or proxy than your terminal has.

The exit code is 1 when a check failed. A NOTE costs only the tool or argument
it names, or tells of ignored environment variables; a SKIP was not checked.`,
		Example: "  bucket-mcp doctor\n  bucket-mcp doctor s3://example-bucket/logs/a.txt gs://example-bucket/",
		RunE: func(cmd *cobra.Command, args []string) error {
			uris := make([]objuri.URI, 0, len(args))
			for _, a := range args {
				u, err := objuri.Parse(a)
				if err != nil {
					var te *mcptool.Error
					if errors.As(err, &te) {
						return fmt.Errorf("%q: %s", a, te.Message)
					}
					return err
				}
				uris = append(uris, u)
			}
			r := doctor.NewReport(cmd.OutOrStdout())
			cfg, err := config.Load(path, cmd.Flags().Changed("config"))
			if err != nil {
				r.Fail("config", err.Error())
			} else {
				r.OK("config", cfg.Path)
				providers := openStores(cfg, func(msg string) { r.Note("environment", msg) })
				ctx := cmd.Context()
				if ctx == nil {
					ctx = context.Background()
				}
				doctor.Run(ctx, r, providers, uris)
			}
			if !r.End() {
				cmd.SilenceErrors = true // the report has said it
				return errChecksFailed
			}
			return nil
		},
	}
	c.Flags().StringVar(&path, "config", "", "config file (default ~/.config/bucket-mcp/config.toml)")
	return c
}
