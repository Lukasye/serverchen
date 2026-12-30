package server

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	bin "encoding/binary" // "binary" is taken in the tests
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/Lukasye/serverchen/internal/qr"
)

// Two-factor login with a code from an authenticator app (TOTP, RFC 6238: SHA-1, 6 digits, 30 seconds;
// the only variant that all apps support).

const (
	totpStep     = 30
	maxCodeFails = 5
	// Longer than the lock for passwords and per user, not per IP: whoever gets to the code already knows
	// the password, and six digits must hold against guesses from many addresses over weeks.
	codeLockFor = 15 * time.Minute
)

var (
	codeFailures = map[string]failure{} // by user name; guarded by authMu
	lastStep     = map[string]int64{}   // time step of each user's last accepted code; guarded by authMu
	base32Secret = base32.StdEncoding.WithPadding(base32.NoPadding)
)

func totpCode(secret []byte, step int64) string {
	m := hmac.New(sha1.New, secret)
	bin.Write(m, bin.BigEndian, step)
	h := m.Sum(nil)
	o := h[len(h)-1] & 15
	return fmt.Sprintf("%06d", (bin.BigEndian.Uint32(h[o:])&0x7fffffff)%1_000_000)
}

// matchCode returns the time step that code belongs to, or 0. One step of clock difference is fine.
func matchCode(secret []byte, code string) (match int64) {
	code = strings.ReplaceAll(strings.TrimSpace(code), " ", "")
	now := time.Now().Unix() / totpStep
	for step := now - 1; step <= now+1; step++ {
		if subtle.ConstantTimeCompare([]byte(totpCode(secret, step)), []byte(code)) == 1 {
			match = step
		}
	}
	return match
}

// checkCodeLocked tests a login code and counts failures. Each code works once. Caller holds authMu.
func checkCodeLocked(u *User, code string) (ok, locked bool) {
	now := time.Now()
	f := codeFailures[u.Name]
	if !f.expires.After(now) {
		f.n = 0
	}
	if f.n >= maxCodeFails {
		return false, true
	}
	if step := matchCode(u.TOTP, code); step > lastStep[u.Name] {
		lastStep[u.Name] = step
		delete(codeFailures, u.Name)
		return true, false
	}
	codeFailures[u.Name] = failure{f.n + 1, now.Add(codeLockFor)}
	return false, false
}

// clearTOTPLocked forgets what belongs to a user's old secret. Caller holds authMu.
func clearTOTPLocked(name string) {
	delete(codeFailures, name)
	delete(lastStep, name)
}

// confirmOwnPassword guards changes to a second factor that is already on: a stolen session must not remove it.
func confirmOwnPassword(r *http.Request, name, password string) error {
	checked, locked := checkPassword(r, name, password)
	if locked {
		return herr(429, "too many attempts, wait 60 seconds")
	}
	if checked == nil {
		return herr(403, "the current password is wrong")
	}
	return nil
}

// setupTOTP makes a new secret. It takes effect only when a code from it is confirmed, so a failed scan
// cannot lock anyone out.
func setupTOTP(r *http.Request, who *identity, password string) (map[string]any, error) {
	if who.totp {
		if err := confirmOwnPassword(r, who.name, password); err != nil {
			return nil, err
		}
	}
	secret := make([]byte, 20)
	rand.Read(secret)
	text := base32Secret.EncodeToString(secret)
	uri := "otpauth://totp/serverchen:" + who.name + "?secret=" + text + "&issuer=serverchen"
	code, err := qr.Encode(uri)
	if err != nil {
		return nil, err
	}
	authMu.Lock()
	defer authMu.Unlock()
	s, ok := sessions[who.session]
	if !ok {
		return nil, herr(401, "unauthorized")
	}
	s.newTOTP = secret
	sessions[who.session] = s
	return map[string]any{"secret": text, "uri": uri, "qr": code.SVGPath(), "qrSize": qr.Size}, nil
}

// confirmTOTP turns the new secret on and ends the user's other sessions.
func confirmTOTP(who *identity, code string) error {
	authMu.Lock()
	defer authMu.Unlock()
	s, ok := sessions[who.session]
	if !ok {
		return herr(401, "unauthorized")
	}
	if s.newTOTP == nil {
		return herr(409, "start the setup again")
	}
	step := matchCode(s.newTOTP, code)
	if step == 0 {
		return herr(400, "wrong code. If it stays wrong, check the clocks of your phone and of the server")
	}
	if err := setTOTPLocked(who.name, s.newTOTP); err != nil {
		return err
	}
	lastStep[who.name] = step
	s.newTOTP = nil
	sessions[who.session] = s
	endSessionsLocked(who.name, who.session)
	log.Printf("%s turned on two-factor login", who.name)
	return nil
}

func setTOTPLocked(name string, secret []byte) error {
	err := changeUsersLocked(func(list *[]User) error {
		u := findUser(*list, name)
		if u == nil {
			return herr(404, "user not found")
		}
		u.TOTP = secret
		return nil
	})
	if err == nil {
		clearTOTPLocked(name)
	}
	return err
}

func disableTOTP(r *http.Request, who *identity, password string) error {
	if err := confirmOwnPassword(r, who.name, password); err != nil {
		return err
	}
	authMu.Lock()
	defer authMu.Unlock()
	if requireTOTP {
		return herr(409, "two-factor login is required for all users")
	}
	if err := setTOTPLocked(who.name, nil); err != nil {
		return err
	}
	log.Printf("%s turned off two-factor login", who.name)
	return nil
}

// resetTOTP helps another user who lost their phone. It ends their sessions: the phone may be stolen.
func resetTOTP(by, name string) error {
	if by == name {
		return herr(400, "change your own two-factor login instead")
	}
	authMu.Lock()
	defer authMu.Unlock()
	if findUser(users, by) == nil {
		return herr(401, "unauthorized")
	}
	if err := setTOTPLocked(name, nil); err != nil {
		return err
	}
	endSessionsLocked(name, "")
	log.Printf("%s reset the two-factor login of %s", by, name)
	return nil
}

// setRequireTOTP changes the rule for everyone. Whoever turns it on must have shown that it works for them.
func setRequireTOTP(by string, on bool) error {
	authMu.Lock()
	defer authMu.Unlock()
	u := findUser(users, by)
	if u == nil {
		return herr(401, "unauthorized")
	}
	if on && u.TOTP == nil {
		return herr(409, "set up two-factor login for yourself first")
	}
	before := requireTOTP
	requireTOTP = on
	if err := changeUsersLocked(func(*[]User) error { return nil }); err != nil {
		requireTOTP = before
		return err
	}
	log.Printf("%s set two-factor login required for all: %v", by, on)
	return nil
}
