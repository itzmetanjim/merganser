package core

import (
	"context"
	"fmt"

	"github.com/itzmetanjim/merganser/internal/db"
)

// sureFor is how many seconds a sign-in, or a confirmation later on, is good
// for what outlasts the session.
const sureFor = 15 * 60

// ErrSure asks to confirm who sits at the browser.
var ErrSure = &Err{Status: 403, Message: "Confirm that it's you first.", Sure: true}

// Sure asks of a browser that somebody showed lately that the account is
// theirs. A stolen or forgotten session is worth less that way: it can't be
// turned into a key, a token or a new way to sign in. Programs with a token
// have the rights of the token and aren't asked.
func (a *Service) Sure(ctx context.Context) error {
	if s := From(ctx).Session; s != nil && db.Now()-s.SudoAt >= sureFor {
		return ErrSure
	}
	return nil
}

// ConfirmPassword checks the password of the person at the browser. Guesses
// are limited, as a session alone must not be enough to find it out.
func (a *Service) ConfirmPassword(ctx context.Context, password string) error {
	u := From(ctx).User
	if u == nil {
		return ErrLogin
	}
	tries := fmt.Sprintf("confirm:%d", u.ID)
	if a.tooMany(ctx, tries, 10) {
		return errTries
	}
	if !a.PasswordOK(u.Password, password) {
		return Bad(403, "That isn't your current password.")
	}
	a.forgive(ctx, tries)
	return a.Confirmed(ctx)
}

// ConfirmCode does the same with a code from the phone, for people who have no
// password.
func (a *Service) ConfirmCode(ctx context.Context, code string) error {
	u := From(ctx).User
	if u == nil {
		return ErrLogin
	}
	if err := a.CheckCode(ctx, u, code); err != nil {
		return err
	}
	return a.Confirmed(ctx)
}

// Confirmed notes that the person showed who they are.
func (a *Service) Confirmed(ctx context.Context) error {
	s := From(ctx).Session
	if s == nil {
		return nil
	}
	s.SudoAt = db.Now()
	_, err := a.DB.Exec(ctx, "UPDATE sessions SET sudo_at=? WHERE id=?", s.SudoAt, s.ID)
	return err
}
