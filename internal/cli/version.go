package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/tosinshada/pg-lifeboat/internal/buildinfo"
)

func newVersionCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the pg-lifeboat version",
		Args:  noArgs,
		// Deliberately reads no configuration, so it works anywhere.
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "pg-lifeboat %s\n", buildinfo.String())
			return err
		},
	}
}
