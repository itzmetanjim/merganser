package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/itzmetanjim/merganser/internal/core"
	"github.com/itzmetanjim/merganser/internal/db"
)

// password asks for one, or reads it from a pipe.
func password() (string, error) {
	if term.IsTerminal(int(os.Stdin.Fd())) {
		fmt.Fprint(os.Stderr, "Password: ")
		b, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		return string(b), err
	}
	s, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if s = strings.TrimRight(s, "\r\n"); s != "" {
		return s, nil
	}
	return "", err
}

// with runs something on the data of the instance as the instance itself.
func with(o *options, f func(ctx context.Context, s *core.Service, a []string) error) func(*cobra.Command, []string) error {
	return func(_ *cobra.Command, a []string) error {
		s, err := o.open()
		if err != nil {
			return err
		}
		defer s.Close()
		return f(context.Background(), s, a)
	}
}

func userCmd(o *options) *cobra.Command {
	c := &cobra.Command{Use: "user", Short: "Manage accounts"}
	var n core.NewUser
	add := &cobra.Command{Use: "add <login>", Short: "Make an account; the password is asked for or read from standard input", Args: cobra.ExactArgs(1), RunE: with(o, func(ctx context.Context, s *core.Service, a []string) error {
		p, err := password()
		if err != nil {
			return err
		}
		n.Login, n.Password, n.Verified = a[0], p, true
		u, err := s.CreateUser(ctx, n)
		if err != nil {
			return err
		}
		fmt.Printf("Made %s (%s/%s)\n", u.Login, s.Cfg.Instance.URL, u.Login)
		return nil
	})}
	add.Flags().StringVar(&n.Email, "email", "", "email `address`")
	add.Flags().StringVar(&n.Name, "name", "", "full `name`")
	add.Flags().BoolVar(&n.Admin, "admin", false, "let the account run the instance")
	add.MarkFlagRequired("email")
	set := func(use, short string, f func(ctx context.Context, s *core.Service, u *core.User) error) *cobra.Command {
		return &cobra.Command{Use: use + " <login>", Short: short, Args: cobra.ExactArgs(1), RunE: with(o, func(ctx context.Context, s *core.Service, a []string) error {
			u, err := s.UserByLogin(ctx, a[0])
			if err != nil {
				return fmt.Errorf("%s: %w", a[0], err)
			}
			if err := f(ctx, s, u); err != nil {
				return err
			}
			fmt.Println("Done")
			return nil
		})}
	}
	c.AddCommand(add,
		&cobra.Command{Use: "list", Short: "List accounts", Args: cobra.NoArgs, RunE: with(o, func(ctx context.Context, s *core.Service, _ []string) error {
			l, err := db.Many[core.User](ctx, s.DB, "WHERE t.host='' ORDER BY t.id")
			if err != nil {
				return err
			}
			w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(w, "LOGIN\tKIND\tSTATUS\tADMIN\tSEEN\tADDRESS")
			open, err := s.DB.Pairs(ctx, "SELECT t.id, 1 FROM users t WHERE "+core.Unconfirmed)
			if err != nil {
				return err
			}
			for _, u := range l {
				seen := "never"
				if u.SeenAt > 0 {
					seen = time.Unix(u.SeenAt, 0).Format("2006-01-02")
				}
				address := "confirmed"
				if u.Kind != core.KindUser {
					address = ""
				} else if open[u.ID] != 0 {
					address = "not confirmed"
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%v\t%s\t%s\n", u.Login, u.Kind, u.Status, u.Admin, seen, address)
			}
			return w.Flush()
		})},
		set("password", "Set a new password", func(ctx context.Context, s *core.Service, u *core.User) error {
			p, err := password()
			if err != nil {
				return err
			}
			return s.SetPassword(ctx, u, p, 0)
		}),
		set("reset-link", "Print a link for choosing a new password", func(ctx context.Context, s *core.Service, u *core.User) error {
			l, err := s.ResetLink(ctx, u)
			fmt.Println(l)
			return err
		}),
		set("make-admin", "Let an account run the instance", func(ctx context.Context, s *core.Service, u *core.User) error {
			u.Admin = true
			return s.SaveUser(ctx, u, "admin")
		}),
		set("drop-admin", "Take that away again", func(ctx context.Context, s *core.Service, u *core.User) error {
			u.Admin = false
			return s.SaveUser(ctx, u, "admin")
		}),
		set("suspend", "Lock an account out", func(ctx context.Context, s *core.Service, u *core.User) error {
			u.Status = "suspended"
			return s.SaveUser(ctx, u, "status")
		}),
		set("activate", "Let an account back in, or approve a new one", func(ctx context.Context, s *core.Service, u *core.User) error {
			u.Status = "active"
			return s.SaveUser(ctx, u, "status")
		}),
		&cobra.Command{Use: "confirm <login> [address]", Short: "Confirm an email address of somebody without a mail, by default the main one", Args: cobra.RangeArgs(1, 2), RunE: with(o, func(ctx context.Context, s *core.Service, a []string) error {
			u, err := s.UserByLogin(ctx, a[0])
			if err != nil {
				return fmt.Errorf("%s: %w", a[0], err)
			}
			e, err := s.ConfirmEmail(ctx, u, strings.Join(a[1:], ""))
			if err != nil {
				return err
			}
			fmt.Printf("%s of %s is confirmed\n", e.Email, u.Login)
			return nil
		})},
		deleteCmd(o),
		set("drop-two-factor", "Turn off two-factor authentication for somebody who lost their phone", func(ctx context.Context, s *core.Service, u *core.User) error {
			return s.DisableTOTP(ctx, u)
		}),
	)
	return c
}

// deleteCmd removes an account after the name was typed again.
func deleteCmd(o *options) *cobra.Command {
	var yes bool
	c := &cobra.Command{Use: "delete <login>", Aliases: []string{"rm"}, Short: "Delete an account with everything it owns, for good",
		Long: `Delete an account with everything it owns, for good: repositories, packages,
snippets, projects, apps, runners, keys and tokens. What the person wrote in
places of others stays, under the name ghost. The name and the email address
are free again at once.

"merganser user suspend" only locks somebody out, and can be undone.`,
		Args: cobra.ExactArgs(1), RunE: with(o, func(ctx context.Context, s *core.Service, a []string) error {
			u, err := s.UserByLogin(ctx, a[0])
			if err != nil {
				return fmt.Errorf("%s: %w", a[0], err)
			}
			if !strings.EqualFold(u.Login, a[0]) {
				return fmt.Errorf("%s is called %s now; give that name", a[0], u.Login)
			}
			if u.IsOrg() {
				return fmt.Errorf("%s is an organization; its owners delete it in its settings", u.Login)
			}
			f, err := s.Farewell(ctx, u)
			if err != nil {
				return err
			}
			if err := f.Stop(u); err != nil {
				return err
			}
			if !yes {
				fmt.Fprintf(os.Stderr, "This deletes %s with %d repositories, %d packages, %d snippets, %d projects and %d apps, for good.\nType the name to go on: ", u.Login, f.Repos, f.Packages, f.Snippets, f.Projects, f.Apps)
				l, _ := bufio.NewReader(os.Stdin).ReadString('\n')
				if !strings.EqualFold(strings.TrimSpace(l), u.Login) {
					return fmt.Errorf("that isn't %s, so nothing was deleted", u.Login)
				}
			}
			if err := s.DeleteUser(ctx, u); err != nil {
				return err
			}
			fmt.Printf("Deleted %s\n", u.Login)
			return nil
		})}
	c.Flags().BoolVarP(&yes, "yes", "y", false, "don't ask")
	return c
}

func tokenCmd(o *options) *cobra.Command {
	var scopes []string
	var name string
	c := &cobra.Command{Use: "token <login>", Short: "Make an access token and print it", Args: cobra.ExactArgs(1), RunE: with(o, func(ctx context.Context, s *core.Service, a []string) error {
		u, err := s.UserByLogin(ctx, a[0])
		if err != nil {
			return fmt.Errorf("%s: %w", a[0], err)
		}
		t, err := s.IssueToken(core.As(ctx, u), &core.Token{UserID: u.ID, Kind: core.TokenPersonal, Name: name, Scopes: core.Strings{V: core.CleanScopes(strings.Join(scopes, ","))}})
		if err != nil {
			return err
		}
		fmt.Println(t)
		return nil
	})}
	c.Flags().StringSliceVar(&scopes, "scopes", []string{"repo", "read:org", "workflow", "gist"}, "what the token may do")
	c.Flags().StringVar(&name, "name", "command line", "`name` in the list of tokens")
	return c
}
