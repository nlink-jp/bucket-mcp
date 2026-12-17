// Package cmd is the command line: serve, doctor and --version.
package cmd

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"unicode"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// Version is set at build time with -ldflags "-X .../cmd.Version=<vX.Y.Z>".
var Version = "dev"

// streams are the process's own standard streams, kept for the server before
// os.Stdin and os.Stderr are replaced (design §1).
type streams struct {
	in       io.Reader
	out, err io.Writer
}

// std holds the real files for the process's life: an *os.File that nothing
// refers to is closed by the garbage collector.
var std streams

// detach keeps the real streams and points os.Stdin and os.Stderr at the null
// device. The AWS SDK hands both to a credential_process child, which would
// otherwise read the MCP requests and write into our log. The standard logger
// is silenced too: net/http uses it to quote bytes a server sent.
func detach() (streams, error) {
	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return streams{}, fmt.Errorf("cannot open %s: %w", os.DevNull, err)
	}
	s := streams{in: os.Stdin, out: os.Stdout, err: os.Stderr}
	os.Stdin, os.Stderr = null, null
	log.SetOutput(io.Discard)
	return s, nil
}

func newRoot(s streams) *cobra.Command {
	root := &cobra.Command{
		Use:   "bucket-mcp",
		Short: "Read-only MCP server for Amazon S3 and Google Cloud Storage",
		Long: `bucket-mcp lets an agent list and read objects in Amazon S3 and Google Cloud
Storage without reading the credentials: this process, outside the agent's
sandbox, is the only one that opens them.`,
		Version:           Version,
		SilenceUsage:      true,
		CompletionOptions: cobra.CompletionOptions{DisableDefaultCmd: true},
	}
	root.SetVersionTemplate("{{.Version}}\n")
	root.SetIn(s.in)
	root.SetOut(s.out)
	root.SetErr(s.err)
	root.SetFlagErrorFunc(flagError) // the subcommands inherit it
	root.AddCommand(newServe(s), newDoctor())
	return root
}

// flagError explains the mistake an MCP registration invites: "--config <file>"
// written as one element of args arrives as one argument, and all of it is
// taken for the flag's name.
func flagError(_ *cobra.Command, err error) error {
	var unknown *pflag.NotExistError
	if errors.As(err, &unknown) && strings.ContainsFunc(unknown.GetSpecifiedName(), unicode.IsSpace) {
		return fmt.Errorf("%w; a flag and its value must be separate arguments: in an MCP registration, separate elements of args, as in \"--config\", \"<file>\"", err)
	}
	return err
}

// Execute runs the command line and exits.
func Execute() {
	s, err := detach()
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
	std = s
	if err := newRoot(std).Execute(); err != nil {
		os.Exit(1) // cobra has printed it
	}
}
