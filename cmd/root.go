package cmd

import (
	"io"
	"os"
	"strings"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/spf13/cobra"
)

var (
	rootCmd = &cobra.Command{
		Use:           "slackmoji-notifier",
		Short:         "A CLI tool to notify users of new emojis in a Slack workspace",
		Long:          `A CLI tool to notify users of new emojis in a Slack workspace.`,
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRun: func(cmd *cobra.Command, args []string) {
			setupLogger()
		},
	}

	verbose bool
)

func Execute() {
	if err := rootCmd.Execute(); err != nil {
		log.Error().Err(err).Msg("failed to execute root command")
		os.Exit(1)
	}
}

// setupLogger configures the global logger. Reads LOG_FORMAT straight
// from the environment rather than from pkg/config, because this runs in
// PersistentPreRun -- before config.New(), which itself logs. Routing it
// through Config would emit those first lines in the wrong format.
func setupLogger() {
	log.Logger = newLogger(os.Getenv("LOG_FORMAT"), os.Stderr)
	if verbose {
		zerolog.SetGlobalLevel(zerolog.DebugLevel)
	} else {
		zerolog.SetGlobalLevel(zerolog.InfoLevel)
	}
	log.Debug().Msg("verbose mode enabled")
}

// newLogger builds a logger for the given LOG_FORMAT. "json" emits one
// structured object per line, which is what log aggregators parse;
// anything else keeps the human-readable console writer. Both carry a
// timestamp -- without one, aggregated logs fall back to ingest time.
func newLogger(format string, w io.Writer) zerolog.Logger {
	if strings.EqualFold(strings.TrimSpace(format), "json") {
		return zerolog.New(w).With().Timestamp().Logger()
	}
	return zerolog.New(zerolog.ConsoleWriter{Out: w}).With().Timestamp().Logger()
}

func init() {
	rootCmd.PersistentFlags().BoolVarP(&verbose, "verbose", "v", false, "enable verbose mode")
}
