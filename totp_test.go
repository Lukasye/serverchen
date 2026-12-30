package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// The test vectors of RFC 6238, cut to 6 digits.
func TestTOTPCode(t *testing.T) {
	for at, want := range map[int64]string{
		59: "287082", 1111111109: "081804", 1111111111: "050471", 1234567890: "005924", 2000000000: "279037", 20000000000: "353130",
	} {
		if got := totpCode([]byte("12345678901234567890"), at/totpStep); got != want {
			t.Errorf("at %d: %s, want %s", at, got, want)
		}
	}
}

// Pins output that was compared module by module with another encoder (python-qrcode) and read by real decoders.
// Do both again before changing the hash.
func TestQRCode(t *testing.T) {
	g, err := qrEncode("otpauth://totp/serverchen:admin?secret=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ&issuer=serverchen")
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprintf("%x", sha256.Sum256([]byte(g.svgPath())))[:16]; got != "5f030e6e50e8926c" {
		t.Errorf("hash = %s", got)
	}
	// The longest user name must fit.
	if _, err := qrEncode("otpauth://totp/serverchen:" + strings.Repeat("a", 32) + "?secret=" + strings.Repeat("A", 32) + "&issuer=serverchen"); err != nil {
		t.Error(err)
	}
	if _, err := qrEncode(strings.Repeat("a", qrMax+1)); err == nil {
		t.Error("too long a text was accepted")
	}
}

// codes returns three codes that are valid now, in the order they can be used. If the current time step
// ends soon, it waits for the next one, so that they stay valid during the test.
func codes(secret []byte) (out []string) {
	if left := totpStep - time.Now().Unix()%totpStep; left < 10 {
		time.Sleep(time.Duration(left) * time.Second)
	}
	now := time.Now().Unix() / totpStep
	for step := now - 1; step <= now+1; step++ {
		out = append(out, totpCode(secret, step))
	}
	return out
}

func (s *server) loginCode(user, password, code string) response {
	s.t.Helper()
	b, _ := json.Marshal(map[string]string{"username": user, "password": password, "code": code})
	return s.do("POST", s.admin+"/api/login", string(b))
}

// enableTOTP returns the codes that can still be used.
func enableTOTP(s *server, cookie string) (secret []byte, left []string) {
	s.t.Helper()
	r := s.do("POST", s.admin+"/api/totp/setup", "", cookie)
	wantStatus(s.t, r, 200)
	var out struct{ Secret string }
	decode(s.t, r, &out)
	secret, err := base32Secret.DecodeString(out.Secret)
	if err != nil {
		s.t.Fatal(err)
	}
	c := codes(secret)
	wantStatus(s.t, s.do("POST", s.admin+"/api/totp", `{"code":"`+c[0]+`"}`, cookie), 200)
	return secret, c[1:]
}

func TestTOTPLogin(t *testing.T) {
	s := newServer(t)
	here, elsewhere := s.session(firstUser, testPassword), s.session(firstUser, testPassword)
	bearer := "Authorization: Bearer " + s.newToken(here)
	files := s.admin + "/api/files"

	// A setup that is not confirmed changes nothing.
	wantStatus(t, s.do("POST", s.admin+"/api/totp", `{"code":"123456"}`, here), 409)
	wantStatus(t, s.do("POST", s.admin+"/api/totp/setup", "", here), 200)
	wantStatus(t, s.do("POST", s.admin+"/api/totp", `{"code":"nope"}`, here), 400)
	wantStatus(t, s.login(testPassword), 200)

	_, left := enableTOTP(s, here)
	wantStatus(t, s.do("GET", files, "", here), 200)
	wantStatus(t, s.do("GET", files, "", elsewhere), 401)
	wantStatus(t, s.do("GET", files, "", bearer), 200)

	if r := s.login(testPassword); r.status != 401 || !strings.Contains(r.body, `"needCode":true`) || r.header.Get("Set-Cookie") != "" {
		t.Errorf("login without a code = %d %s", r.status, r.body)
	}
	if r := s.loginCode(firstUser, "wrong", left[0]); r.status != 401 || strings.Contains(r.body, "code") {
		t.Errorf("a wrong password must not tell that codes are on: %d %s", r.status, r.body)
	}
	wantStatus(t, s.loginCode(firstUser, testPassword, left[0][:3]+" "+left[0][3:]), 200) // as apps show it
	wantStatus(t, s.loginCode(firstUser, testPassword, left[0]), 401)                     // only once

	s.stop()
	s.start()
	wantStatus(t, s.login(testPassword), 401)
	wantStatus(t, s.loginCode(firstUser, testPassword, left[1]), 200)

	s.stop()
	s.env = append(s.env, "RESET_ADMIN=1")
	s.start()
	wantStatus(t, s.login(testPassword), 200)
}

// Whoever guesses codes knows the password, so a correct password must not reset the count.
func TestTOTPLockout(t *testing.T) {
	s := newServer(t)
	admin := s.session(firstUser, testPassword)
	bob := addBob(s, admin)
	_, left := enableTOTP(s, bob)
	for range maxCodeFails {
		wantStatus(t, s.loginAs("bob", bobsPassword), 401)
		wantStatus(t, s.loginCode("bob", bobsPassword, "nope"), 401)
	}
	wantStatus(t, s.loginCode("bob", bobsPassword, left[0]), 429)
	wantStatus(t, s.login(testPassword), 200) // others are not affected

	// Another user's reset helps at once.
	wantStatus(t, s.do("POST", s.admin+"/api/users/reset-totp?name=admin", "", admin), 400)
	wantStatus(t, s.do("POST", s.admin+"/api/users/reset-totp?name=nobody", "", admin), 404)
	wantStatus(t, s.do("POST", s.admin+"/api/users/reset-totp?name=bob", "", admin), 200)
	wantStatus(t, s.do("GET", s.admin+"/api/files", "", bob), 401)
	wantStatus(t, s.loginAs("bob", bobsPassword), 200)
}

// A stolen session must not be able to replace or remove the second factor.
func TestTOTPChangesNeedPassword(t *testing.T) {
	s := newServer(t)
	admin := s.session(firstUser, testPassword)
	enableTOTP(s, admin)
	wantStatus(t, s.do("POST", s.admin+"/api/totp/setup", "", admin), 403)
	wantStatus(t, s.do("DELETE", s.admin+"/api/totp", `{"password":"wrong"}`, admin), 403)
	wantStatus(t, s.do("POST", s.admin+"/api/totp/setup", `{"password":"`+testPassword+`"}`, admin), 200)
	wantStatus(t, s.do("DELETE", s.admin+"/api/totp", `{"password":"`+testPassword+`"}`, admin), 200)
	wantStatus(t, s.login(testPassword), 200)
}

func TestTOTPRequiredForAll(t *testing.T) {
	s := newServer(t)
	admin := s.session(firstUser, testPassword)
	bob := addBob(s, admin)
	adminToken, bobToken := s.newToken(admin), s.newToken(bob)
	require := func(on string, auth string) response {
		return s.do("POST", s.admin+"/api/users/require-totp", `{"on":`+on+`}`, auth)
	}
	wantStatus(t, require("true", admin), 409) // not before it works for yourself
	enableTOTP(s, admin)
	wantStatus(t, require(`"yes"`, admin), 400)
	wantStatus(t, require("true", admin), 200)
	wantStatus(t, require("false", "Authorization: Bearer "+adminToken), 403)
	wantStatus(t, s.do("DELETE", s.admin+"/api/totp", `{"password":"`+testPassword+`"}`, admin), 409)

	s.stop()
	s.start() // the rule survives

	wantStatus(t, s.do("GET", s.admin+"/api/files", "", "Authorization: Bearer "+bobToken), 200)
	bob = s.session("bob", bobsPassword)
	for _, c := range [][2]string{{"GET", "/api/files"}, {"GET", "/api/users"}, {"POST", "/api/tokens"}, {"POST", "/api/users/require-totp"}} {
		if r := s.do(c[0], s.admin+c[1], `{"on":false}`, bob); r.status != 403 {
			t.Errorf("%s %s before the setup: status %d, want 403", c[0], c[1], r.status)
		}
	}
	if r := s.do("GET", s.admin+"/api/me", "", bob); !strings.Contains(r.body, `"mustSetUpTotp":true`) {
		t.Errorf("me = %s", r.body)
	}
	enableTOTP(s, bob)
	wantStatus(t, s.do("GET", s.admin+"/api/files", "", bob), 200)
	wantStatus(t, require("false", bob), 200)
}
