package main

import (
	"fmt"
	"os/user"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/garamsh/garam-bot/internal/daemon"
)

// newAdmitCommand returns the "garam-bot admit" subcommand, which writes or removes a person's file
// in the packaged daemon's admission directory (ADR 0057). It takes no other directory: the polkit
// action in packaging/ runs it as root.
func newAdmitCommand() *cobra.Command {
	var revoke bool
	command := &cobra.Command{
		Use:   "admit <uid|user>",
		Short: "Admit a person to the daemon's socket, or take that back; run as root",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			uid, err := accountUID(args[0])
			if err != nil {
				return err
			}
			if revoke {
				return daemon.Revoke(daemon.DefaultAdmitDir, uid)
			}
			return daemon.Admit(daemon.DefaultAdmitDir, uid)
		},
	}
	command.Flags().BoolVar(&revoke, "revoke", false, "take the admission back")
	return command
}

// accountUID reads who as a uid, or looks it up as an account's name.
func accountUID(who string) (int, error) {
	if n, err := strconv.ParseUint(who, 10, 32); err == nil && n < 1<<32-1 {
		return int(n), nil
	}
	account, err := user.Lookup(who)
	if err != nil {
		return 0, fmt.Errorf("%q is neither a uid nor an account: %w", who, err)
	}
	return strconv.Atoi(account.Uid)
}
