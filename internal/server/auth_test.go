package server

import (
	"strings"
	"testing"
)

func TestAuthRequired(t *testing.T) {
	s := newServer(t)
	wantStatus(t, s.do("GET", s.admin+"/api/files", ""), 401)
	wantStatus(t, s.do("GET", s.admin+"/api/files", "", "Authorization: Bearer nope"), 401)
	wantStatus(t, s.do("GET", s.admin+"/api/files", "", "Authorization: Bearer "+testPassword), 401) // tokens only
	wantStatus(t, s.do("GET", s.admin+"/api/files", "", "Cookie: sc_sid=made-up"), 401)
	wantStatus(t, s.do("GET", s.admin+"/", ""), 200) // the login page itself
}

func TestLoginAndLogout(t *testing.T) {
	s := newServer(t)
	wantStatus(t, s.login("wrong"), 401)
	r := s.login(testPassword)
	wantStatus(t, r, 200)
	set := r.header.Get("Set-Cookie")
	for _, attr := range []string{"HttpOnly", "SameSite=Strict"} {
		if !strings.Contains(set, attr) {
			t.Errorf("cookie %q lacks %s", set, attr)
		}
	}
	cookie := "Cookie: " + strings.SplitN(set, ";", 2)[0]
	wantStatus(t, s.do("GET", s.admin+"/api/files", "", cookie), 200)

	r = s.do("POST", s.admin+"/api/logout", "", cookie)
	wantStatus(t, r, 200)
	if !strings.Contains(r.header.Get("Set-Cookie"), "Max-Age=0") {
		t.Errorf("logout does not clear the cookie: %q", r.header.Get("Set-Cookie"))
	}
	wantStatus(t, s.do("GET", s.admin+"/api/files", "", cookie), 401) // ended on the server too
}

// Behind a TLS proxy the cookie must never travel over plain HTTP; without TLS, Secure would break the login.
func TestCookieSecureOverHTTPS(t *testing.T) {
	s := newServer(t)
	host := strings.TrimPrefix(s.admin, "http://")
	for origin, want := range map[string]bool{"https://" + host: true, "http://" + host: false} {
		r := s.do("POST", s.admin+"/api/login", `{"username":"admin","password":"`+testPassword+`"}`, "Origin: "+origin)
		wantStatus(t, r, 200)
		if set := r.header.Get("Set-Cookie"); strings.Contains(set, "; Secure") != want {
			t.Errorf("Origin %s: cookie %q, want Secure: %v", origin, set, want)
		}
	}
}

func TestLoginRejectsBadBodies(t *testing.T) {
	s := newServer(t)
	wantStatus(t, s.do("POST", s.admin+"/api/login", "{"), 400)
	wantStatus(t, s.do("POST", s.admin+"/api/login", strings.Repeat("x", 5000)), 413)
	wantStatus(t, s.do("POST", s.admin+"/api/login", ""), 401)
}

func TestCrossOriginRefused(t *testing.T) {
	s := newServer(t)
	wantStatus(t, s.api("POST", "/api/mkdir?path=evil", "", "Origin: "+s.pub), 403)
	s.wantMissing("evil")
	wantStatus(t, s.api("POST", "/api/mkdir?path=fine", "", "Origin: "+s.admin), 200)
}

func TestLockout(t *testing.T) {
	s := newServer(t)
	s.ok("GET", "/api/files", "")
	for i := range maxFails {
		wantStatus(t, s.loginAs([]string{"admin", "nobody"}[i%2], "bad"), 401)
	}
	wantStatus(t, s.login("bad"), 429)
	wantStatus(t, s.login(testPassword), 429) // even the correct password is refused while locked
	s.ok("GET", "/api/files", "")             // tokens cannot be guessed, so scripts go on
}

func TestSuccessResetsFailures(t *testing.T) {
	s := newServer(t)
	for range 2 {
		for range maxFails - 1 {
			wantStatus(t, s.login("bad"), 401)
		}
		wantStatus(t, s.login(testPassword), 200)
	}
}
