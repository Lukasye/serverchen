package main

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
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

type failure struct {
	n       int
	expires time.Time
}

var (
	authMu   sync.Mutex
	sessions = map[string]time.Time{} // session id -> expiry
	failures = map[string]failure{}   // client ip -> recent failures
)

func passwordOK(given string) bool {
	a, b := sha256.Sum256([]byte(given)), sha256.Sum256([]byte(cfg.password))
	return subtle.ConstantTimeCompare(a[:], b[:]) == 1
}

// pruneLocked drops expired entries once the maps grow. Caller holds authMu.
func pruneLocked() {
	now := time.Now()
	if len(sessions) > 1000 {
		for k, exp := range sessions {
			if exp.Before(now) {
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

// check tests a password for a client and counts failures. Applies to login and Bearer alike.
func check(r *http.Request, password string) (ok, locked bool) {
	ip := remoteIP(r)
	authMu.Lock()
	defer authMu.Unlock()
	now := time.Now()
	f := failures[ip]
	if f.expires.After(now) && f.n >= maxFails {
		return false, true
	}
	if passwordOK(password) {
		delete(failures, ip)
		return true, false
	}
	pruneLocked()
	n := 1
	if f.expires.After(now) {
		n = f.n + 1
	}
	failures[ip] = failure{n, now.Add(lockFor)}
	return false, false
}

func isAuthed(r *http.Request) bool {
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") && len(h) > 7 {
		ok, _ := check(r, h[7:]) // locked out counts as not authed
		return ok
	}
	c, err := r.Cookie(cookieName)
	if err != nil {
		return false
	}
	authMu.Lock()
	defer authMu.Unlock()
	exp, found := sessions[c.Value]
	if !found {
		return false
	}
	if exp.Before(time.Now()) {
		delete(sessions, c.Value)
		return false
	}
	return true
}

// login returns a Set-Cookie value on success, "" on a wrong password. locked is true while the client is locked out.
func login(r *http.Request, password string) (cookie string, locked bool) {
	ok, locked := check(r, password)
	if !ok {
		return "", locked
	}
	b := make([]byte, 32)
	rand.Read(b)
	id := hex.EncodeToString(b)
	authMu.Lock()
	pruneLocked()
	sessions[id] = time.Now().Add(sessionTTL)
	authMu.Unlock()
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
