package cmd

import (
	"github.com/particledecay/slackmoji-notifier/pkg/build"
	"github.com/spf13/cobra"
)

var versionCmd = &cobra.Command{
	Use:   "version",
	Short: "Print version",
	Long:  `Print version information`,
	Args:  cobra.NoArgs,
	Run: func(cmd *cobra.Command, args []string) {
		if verbose {
			build.PrintLongVersion()
			return
		}
		build.PrintVersion()
	},
}

func init() {
	rootCmd.AddCommand(versionCmd)
}
