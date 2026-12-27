package core

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

// common are words that the most used passwords consist of, with a few digits
// or signs around them. Longer lists are at the service that Leaked asks.
var common = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`password passwort passwd pass passw motdepasse contrasena parola senha wachtwoord secret geheim qwerty qwertz azerty qwertyuiop
		qwertyui qwert asdf asdfgh asdfghjkl zxcvbn zxcvbnm yxcvbnm letmein welcome willkommen bienvenue admin administrator adminadmin root toor guest user username test testing tester demo
		login logon access master hello hallo hellothere iloveyou loveyou lovely love trustno trustme changeme changeit default temp temporary computer internet server system
		football soccer baseball basketball hockey tennis cricket monkey dragon tiger lion eagle panther shadow sunshine moonlight princess prince queen king flower butterfly
		superman batman spiderman pokemon starwars minecraft fortnite roblox naruto samsung google facebook apple windows linux ubuntu android iphone
		michael jordan jessica jennifer michelle ashley daniel thomas robert charlie andrew matthew joshua george anthony william nicole amanda samantha
		summer winter spring autumn january february march april june july august september october november december monday friday sunday
		cheese chocolate cookie coffee banana orange purple yellow silver golden diamond freedom forever whatever nothing killer hunter ranger pepper ginger buster
		maverick mustang ferrari porsche mercedes corvette harley yankees lakers cowboys chelsea arsenal liverpool barcelona juventus
		abc abcd abcde abcdef abcdefg abcdefgh abcxyz aaaa qazwsx qazwsxedc qweasd qweasdzxc qwe asd zxc blink matrix phoenix angel devil jesus god fuckyou fuckoff asshole
		github gitlab gitea forgejo merganser developer programmer hunter correcthorsebatterystaple`) {
		m[w] = true
	}
	return m
}()

var unleet = strings.NewReplacer("0", "o", "1", "i", "3", "e", "4", "a", "5", "s", "7", "t", "8", "b", "@", "a", "$", "s", "!", "i", "|", "l")

// guessable reports whether a password is one of those that are tried first:
// a common word, or the name of the account or the instance, with some digits
// and signs around it, or a simple pattern.
func guessable(p string, names ...string) bool {
	l := strings.ToLower(p)
	letter := func(r rune) bool { return r >= 'a' && r <= 'z' || r > 127 }
	n := utf8.RuneCountInString(l)
	if n < 12 && !strings.ContainsFunc(l, letter) {
		return true // digits and signs alone
	}
	for unit := 1; unit <= 4; unit++ {
		if len(l) > unit && strings.HasPrefix(strings.Repeat(l[:unit], len(l)/unit+1), l) {
			return true // aaaaaaaa, abcabcabc
		}
	}
	if n >= 20 {
		return false
	}
	known := func(w string) bool {
		if common[w] || common[strings.ReplaceAll(w, "i", "l")] {
			return true
		}
		for _, x := range names {
			if x = strings.ToLower(x); x != "" && w == x {
				return true
			}
		}
		// twice the same: testtest, adminadmin
		return len(w) > 5 && len(w)%2 == 0 && w[:len(w)/2] == w[len(w)/2:] && common[w[:len(w)/2]]
	}
	no := func(r rune) bool { return !letter(r) }
	// p4ssw0rd!, Password123 and 123Password all come to the same word. Digits
	// at the ends are looked at both ways, as letters and as what was added.
	bare := strings.TrimFunc(l, no)
	return known(bare) || known(unleet.Replace(bare)) || known(unleet.Replace(l)) || known(strings.TrimFunc(unleet.Replace(strings.TrimRightFunc(l, no)), no)) || known(unleet.Replace(strings.TrimRight(l, "0123456789")))
}

// CheckPassword refuses passwords that are easy to guess.
func (a *Service) CheckPassword(ctx context.Context, p, login string) error {
	if utf8.RuneCountInString(p) < 8 {
		return Invalid("User", "password", "too_short", "A password needs at least 8 characters.")
	}
	if len(p) > 1000 {
		return Invalid("User", "password", "too_long", "That password is too long.")
	}
	if len(login) > 3 && strings.Contains(lower(p), lower(login)) && len(p) < 16 || guessable(p, login, a.Cfg.Instance.Name) {
		return Invalid("User", "password", "weak", "That password is too easy to guess. A few words in a row that don't belong together are better.")
	}
	if a.leaked(ctx, p) {
		return Invalid("User", "password", "leaked", "That password is in a list of leaked ones, which are tried first. Choose another.")
	}
	return nil
}

// leaked asks a service in the way of Have I Been Pwned whether a password is
// known from break-ins. Only the first 5 of the 40 digits of its SHA-1 go
// there. The answer has every known hash that starts like that, a few hundred,
// and the comparison is made here. When the service can't be reached, the
// password counts as unknown.
func (a *Service) leaked(ctx context.Context, p string) bool {
	at := strings.TrimSuffix(a.Cfg.Accounts.LeakedPasswords, "/")
	if at == "" {
		return false
	}
	h := sha1.Sum([]byte(p))
	sum := strings.ToUpper(hex.EncodeToString(h[:]))
	ctx, stop := context.WithTimeout(ctx, 4*time.Second)
	defer stop()
	fail := func(err error) bool {
		a.Log.Warn("leaked passwords can't be looked up, so this one was not compared", "service", at, "error", err)
		return false
	}
	q, err := http.NewRequestWithContext(ctx, "GET", at+"/range/"+sum[:5], nil)
	if err != nil {
		return fail(err)
	}
	q.Header.Set("User-Agent", "merganser-passwords")
	q.Header.Set("Add-Padding", "true") // so that the size of the answer tells nobody anything
	r, err := http.DefaultClient.Do(q)
	if err != nil {
		return fail(err)
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		return fail(fmt.Errorf("it answered %s", r.Status))
	}
	for l := bufio.NewScanner(io.LimitReader(r.Body, 4<<20)); l.Scan(); {
		if rest, n, ok := strings.Cut(strings.TrimSpace(l.Text()), ":"); ok && strings.EqualFold(rest, sum[5:]) {
			return n != "0" // padding
		}
	}
	return false
}
