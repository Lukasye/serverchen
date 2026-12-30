package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	sessionTTL = 12 * time.Hour
	maxFails   = 5
	lockFor    = time.Minute
	cookieName = "sc_sid"
)

type session struct {
	user    string
	expires time.Time
}

type failure struct {
	n       int
	expires time.Time
}

var (
	authMu   sync.Mutex
	sessions = map[string]session{} // by session id
	failures = map[string]failure{} // client ip -> recent failures
)

// pruneLocked drops expired entries once the maps grow. Caller holds authMu.
func pruneLocked() {
	now := time.Now()
	if len(sessions) > 1000 {
		for k, s := range sessions {
			if s.expires.Before(now) {
				delete(sessions, k)
			}
		}
	}
	if len(failures) > 1000 {
		for k, f := range failures {
			if f.expires.Before(now) {
				delete(failures, k)
			}
		}
	}
}

// checkPassword tests a user's password for a client and counts failures. It returns the user as checked,
// or nil. The attempt counts as failed until the slow hash says otherwise, so parallel guesses are limited too.
func checkPassword(r *http.Request, name, password string) (u *User, locked bool) {
	ip := remoteIP(r)
	now := time.Now()
	authMu.Lock()
	f := failures[ip]
	if !f.expires.After(now) {
		f.n = 0
	}
	if f.n >= maxFails {
		authMu.Unlock()
		return nil, true
	}
	pruneLocked()
	failures[ip] = failure{f.n + 1, now.Add(lockFor)}
	// An unknown name takes as long as a wrong password, so timing does not tell which names exist.
	checked := User{Salt: make([]byte, 16), Rounds: hashRounds}
	if found := findUser(users, name); found != nil {
		checked = *found
	}
	authMu.Unlock()

	if !checked.passwordOK(password) || checked.Name == "" {
		return nil, false
	}
	authMu.Lock()
	delete(failures, ip)
	authMu.Unlock()
	return &checked, false
}

// identity is who sent a request.
type identity struct {
	name       string
	session    string // empty when a token was used
	mustChange bool
}

// authenticate returns nil if the request has no valid token or session.
func authenticate(r *http.Request) *identity {
	authMu.Lock()
	defer authMu.Unlock()
	if token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		h := tokenHash(token)
		for _, u := range users {
			for _, t := range u.Tokens {
				if t.Hash == h {
					return &identity{name: u.Name}
				}
			}
		}
		return nil
	}
	c, err := r.Cookie(cookieName)
	if err != nil {
		return nil
	}
	s, found := sessions[c.Value]
	if !found {
		return nil
	}
	u := findUser(users, s.user)
	if u == nil || s.expires.Before(time.Now()) {
		delete(sessions, c.Value)
		return nil
	}
	return &identity{name: u.Name, session: c.Value, mustChange: u.MustChange}
}

// endSessionsLocked logs a user out everywhere, except in the session keep. Caller holds authMu.
func endSessionsLocked(user, keep string) {
	for id, s := range sessions {
		if s.user == user && id != keep {
			delete(sessions, id)
		}
	}
}

// login returns a Set-Cookie value on success, "" on a wrong name or password. locked is true while the client is locked out.
func login(r *http.Request, name, password string) (cookie string, locked bool) {
	checked, locked := checkPassword(r, strings.ToLower(strings.TrimSpace(name)), password)
	if checked == nil {
		return "", locked
	}
	b := make([]byte, 32)
	rand.Read(b)
	id := hex.EncodeToString(b)
	authMu.Lock()
	defer authMu.Unlock()
	// The user may have been removed or reset while the password was being checked.
	if u := findUser(users, checked.Name); u == nil || !bytes.Equal(u.Hash, checked.Hash) {
		return "", false
	}
	pruneLocked()
	sessions[id] = session{checked.Name, time.Now().Add(sessionTTL)}
	cookie = fmt.Sprintf("%s=%s; HttpOnly; SameSite=Strict; Path=/; Max-Age=%d", cookieName, id, int(sessionTTL.Seconds()))
	// Behind a TLS proxy this server sees plain HTTP, but the browser's Origin has the scheme it uses.
	// Never set Secure for plain HTTP: the browser would drop the cookie, and the login with it.
	if strings.HasPrefix(r.Header.Get("Origin"), "https://") {
		cookie += "; Secure"
	}
	return cookie, false
}

func logout(r *http.Request) string {
	if c, err := r.Cookie(cookieName); err == nil {
		authMu.Lock()
		delete(sessions, c.Value)
		authMu.Unlock()
	}
	return cookieName + "=; HttpOnly; SameSite=Strict; Path=/; Max-Age=0"
}
