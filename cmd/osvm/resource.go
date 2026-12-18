package main

import "github.com/spf13/cobra"

// The `osvm <resource> <verb>` plumbing. A resource is registered in ONE place
// (resourceGroup) with its verbs; every later resource (server, image, ...)
// follows the same pattern.

// resourceGroup is the noun command `osvm <use> <verb>`; a bare noun prints
// its help.
func resourceGroup(use, short string, verbs ...*cobra.Command) *cobra.Command {
	g := &cobra.Command{Use: use, Short: short, Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		return cmd.Help()
	}}
	g.AddCommand(verbs...)
	return g
}
