package main

import (
	"errors"
	"fmt"
	"time"

	"github.com/spf13/cobra"
)

// importWait shows how an import gets on until it is done.
func (a *app) importWait(m M) error {
	last := ""
	for {
		if s := str(m, "status_text"); s != last && s != "" {
			last = s
			fmt.Fprintln(a.err, s)
		}
		switch str(m, "status") {
		case "complete":
			fmt.Fprintln(a.out, str(m, "html_url"))
			return nil
		case "error":
			return errors.New(or(str(m, "message"), "the import failed"))
		}
		time.Sleep(2 * time.Second)
		if err := a.get(str(m, "url"), &m); err != nil {
			return err
		}
	}
}

func (a *app) runLocal() *cobra.Command {
	return cmd("local [<workflow>]", "Run a workflow on this computer", func(*cobra.Command, []string) error {
		return errors.New("not there yet")
	})
}
