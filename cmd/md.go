package cmd

import (
	"fmt"
	"io"
	"os"

	tea "charm.land/bubbletea/v2"
	"charm.land/log/v2"
	"github.com/spf13/cobra"

	"github.com/dlvhdr/gh-dash/v4/internal/tui/mdview"
)

var mdRepoFlag string

// mdCmd previews a local markdown file the way the PR sidebar renders a PR body.
var mdCmd = &cobra.Command{
	Use:   "md <file.md>",
	Short: "Preview a local markdown file as the PR view renders it, with image hints",
	Long: `Render a local markdown file with the same renderer as the PR sidebar.
Each image gets a numbered hint. Press the number to open it with kitten icat.
Relative image paths resolve against the file's directory. The view reloads when
the file changes.`,
	Args: cobra.ExactArgs(1),
	RunE: func(_ *cobra.Command, args []string) error {
		if _, err := os.Stat(args[0]); err != nil {
			return fmt.Errorf("cannot open %s: %w", args[0], err)
		}
		log.SetOutput(io.Discard)
		_, err := tea.NewProgram(mdview.New(args[0], mdRepoFlag)).Run()
		return err
	},
}

func init() {
	mdCmd.Flags().StringVar(
		&mdRepoFlag,
		"repo",
		"",
		"owner/name used to sign github.com attachment URLs when opening them",
	)
	rootCmd.AddCommand(mdCmd)
}
