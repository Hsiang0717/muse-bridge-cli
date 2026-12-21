package main

import (
	"errors"
	"io"

	"muse/internal/terminal"
)

// Temporary strangler bridge delegating root package terminal helpers to
// muse/internal/terminal until all callers migrate.

type terminalSender = terminal.TerminalSender

func runTerminal(in io.Reader, out io.Writer, s terminalSender) {
	terminal.RunTerminal(in, out, s)
}

func cmdTerminal(args []string) int {
	return terminal.CmdTerminal(args, func() error {
		if !ensureLogin() {
			return errors.New("login failed")
		}
		return nil
	})
}
