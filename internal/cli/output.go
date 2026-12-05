package cli

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/spf13/cobra"
)

// Output formats of the data commands.
const (
	formatText = "text"
	formatJSON = "json"
)

func addOutputFlag(root *cobra.Command) {
	root.PersistentFlags().StringP("output", "o", formatText, "output format: text or json")
}

// printResult writes v as indented JSON with --output json, else calls text.
func printResult(cmd *cobra.Command, v any, text func(w io.Writer) error) error {
	f, _ := cmd.Flags().GetString("output")
	switch f {
	case formatJSON:
		enc := json.NewEncoder(cmd.OutOrStdout())
		enc.SetIndent("", "  ")
		return enc.Encode(v)
	case formatText:
		return text(cmd.OutOrStdout())
	default:
		return &UsageError{Err: fmt.Errorf("--output: %q is not text or json", f)}
	}
}
