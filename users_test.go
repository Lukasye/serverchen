package main

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const bobsPassword = "bobs-own-password"

// addBob creates a user through the API, chooses their password and returns their Cookie header.
func addBob(s *server, admin string) string {
	s.t.Helper()
	var out struct{ Password string }
	r := s.do("POST", s.admin+"/api/users", `{"name":"Bob"}`, admin) // names are lowercased
	wantStatus(s.t, r, 200)
	decode(s.t, r, &out)
	bob := s.session("bob", out.Password)
	wantStatus(s.t, s.do("POST", s.admin+"/api/password", `{"password":"`+bobsPassword+`"}`, bob), 200)
	return bob
}

func TestNewUserMustChoosePassword(t *testing.T) {
	s := newServer(t)
	admin := s.session(firstUser, testPassword)
	var out struct{ Password string }
	decode(t, s.do("POST", s.admin+"/api/users", `{"name":"bob"}`, admin), &out)
	bob := s.session("bob", out.Password)
	wantStatus(t, s.do("GET", s.admin+"/api/files", "", bob), 403)
	wantStatus(t, s.do("POST", s.admin+"/api/tokens", `{"name":"x"}`, bob), 403)
	if r := s.do("GET", s.admin+"/api/me", "", bob); !strings.Contains(r.body, `"mustChange":true`) {
		t.Errorf("me = %s", r.body)
	}
	for _, bad := range []string{"short", out.Password} {
		wantStatus(t, s.do("POST", s.admin+"/api/password", `{"password":"`+bad+`"}`, bob), 400)
	}
	wantStatus(t, s.do("POST", s.admin+"/api/password", `{"password":"`+bobsPassword+`"}`, bob), 200)
	wantStatus(t, s.do("GET", s.admin+"/api/files", "", bob), 200)
	wantStatus(t, s.loginAs("bob", out.Password), 401)
	wantStatus(t, s.loginAs(" BOB ", bobsPassword), 200)
}

func TestAddUserRejectsBadNames(t *testing.T) {
	s := newServer(t)
	admin := s.session(firstUser, testPassword)
	for body, want := range map[string]int{
		`{}`: 400, `{"name":"a b"}`: 400, `{"name":"<b>"}`: 400, `{"name":"` + strings.Repeat("a", 33) + `"}`: 400,
		`{"name":"ADMIN"}`: 409, `{"name":"ok.name-1"}`: 200,
	} {
		if r := s.do("POST", s.admin+"/api/users", body, admin); r.status != want {
			t.Errorf("%s: status %d, want %d", body, r.status, want)
		}
	}
}

func TestRemoveUserEndsAccess(t *testing.T) {
	s := newServer(t)
	admin := s.session(firstUser, testPassword)
	bob := addBob(s, admin)
	bearer := "Authorization: Bearer " + s.newToken(bob)
	wantStatus(t, s.do("GET", s.admin+"/api/files", "", bearer), 200)

	wantStatus(t, s.do("DELETE", s.admin+"/api/users?name=admin", "", admin), 400) // not yourself
	wantStatus(t, s.do("DELETE", s.admin+"/api/users?name=nobody", "", admin), 404)
	wantStatus(t, s.do("DELETE", s.admin+"/api/users?name=bob", "", admin), 200)
	wantStatus(t, s.do("GET", s.admin+"/api/files", "", bob), 401)
	wantStatus(t, s.do("GET", s.admin+"/api/files", "", bearer), 401)
	wantStatus(t, s.loginAs("bob", bobsPassword), 401)
}

func TestResetPassword(t *testing.T) {
	s := newServer(t)
	admin := s.session(firstUser, testPassword)
	bob := addBob(s, admin)
	bearer := "Authorization: Bearer " + s.newToken(bob)
	wantStatus(t, s.do("POST", s.admin+"/api/users/reset?name=admin", "", admin), 400)
	r := s.do("POST", s.admin+"/api/users/reset?name=bob", "", admin)
	wantStatus(t, r, 200)
	var out struct{ Password string }
	decode(t, r, &out)
	wantStatus(t, s.do("GET", s.admin+"/api/files", "", bob), 401)
	wantStatus(t, s.do("GET", s.admin+"/api/files", "", bearer), 200) // scripts go on
	wantStatus(t, s.loginAs("bob", bobsPassword), 401)
	wantStatus(t, s.loginAs("bob", out.Password), 200)
}

func TestChangeOwnPassword(t *testing.T) {
	s := newServer(t)
	here, elsewhere := s.session(firstUser, testPassword), s.session(firstUser, testPassword)
	change := func(current, next string) response {
		return s.do("POST", s.admin+"/api/password", `{"current":"`+current+`","password":"`+next+`"}`, here)
	}
	wantStatus(t, change("wrong", "a-new-password"), 403)
	wantStatus(t, change("", "a-new-password"), 403)
	wantStatus(t, change(testPassword, testPassword), 400)
	wantStatus(t, change(testPassword, "a-new-password"), 200)
	wantStatus(t, s.do("GET", s.admin+"/api/files", "", here), 200)
	wantStatus(t, s.do("GET", s.admin+"/api/files", "", elsewhere), 401)
	wantStatus(t, s.login(testPassword), 401)

	// ADMIN_PASSWORD does not come back at a restart, unless asked for.
	s.stop()
	s.start()
	wantStatus(t, s.login(testPassword), 401)
	wantStatus(t, s.login("a-new-password"), 200)
	s.stop()
	s.env = append(s.env, "RESET_ADMIN=1")
	s.start()
	wantStatus(t, s.login(testPassword), 200)
}

// The documented way back in must also work when someone removed admin, and must leave the others alone.
func TestResetAdminRecreatesUser(t *testing.T) {
	s := newServer(t)
	admin := s.session(firstUser, testPassword)
	bob := addBob(s, admin)
	wantStatus(t, s.do("DELETE", s.admin+"/api/users?name=admin", "", bob), 200)
	s.stop()
	s.env = append(s.env, "RESET_ADMIN=1")
	s.start()
	wantStatus(t, s.login(testPassword), 200)
	wantStatus(t, s.loginAs("bob", bobsPassword), 200)
}

func TestTokens(t *testing.T) {
	s := newServer(t)
	admin := s.session(firstUser, testPassword)
	bob := addBob(s, admin)
	token := s.newToken(admin)
	bearer := "Authorization: Bearer " + token
	wantStatus(t, s.do("GET", s.admin+"/api/files", "", bearer), 200)
	// A token must not lead to more access than itself.
	for _, c := range [][2]string{
		{"GET", "/api/users"}, {"POST", "/api/users"}, {"DELETE", "/api/users?name=bob"}, {"POST", "/api/users/reset?name=bob"},
		{"GET", "/api/tokens"}, {"POST", "/api/tokens"}, {"DELETE", "/api/tokens?id=x"}, {"POST", "/api/password"},
	} {
		if r := s.do(c[0], s.admin+c[1], `{"name":"x"}`, bearer); r.status != 403 {
			t.Errorf("%s %s with a token: status %d, want 403", c[0], c[1], r.status)
		}
	}

	s.stop()
	s.start()
	wantStatus(t, s.do("GET", s.admin+"/api/files", "", bearer), 200)
	admin, bob = s.session(firstUser, testPassword), s.session("bob", bobsPassword)
	r := s.do("GET", s.admin+"/api/tokens", "", admin)
	var l struct{ Tokens []Token }
	decode(t, r, &l)
	if len(l.Tokens) != 1 || l.Tokens[0].Name != "test" || strings.Contains(r.body, "hash") {
		t.Fatalf("tokens = %s", r.body)
	}
	path := s.admin + "/api/tokens?id=" + url.QueryEscape(l.Tokens[0].ID)
	wantStatus(t, s.do("DELETE", path, "", bob), 404) // only your own
	wantStatus(t, s.do("DELETE", path, "", admin), 200)
	wantStatus(t, s.do("GET", s.admin+"/api/files", "", bearer), 401)
}

func TestUsersFileKeepsNoSecrets(t *testing.T) {
	s := newServer(t)
	token := s.newToken(s.session(firstUser, testPassword))
	file := filepath.Join(s.root, "data", "users.json")
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), token) || strings.Contains(string(b), testPassword) {
		t.Errorf("users.json = %s", b)
	}
	if st, err := os.Stat(file); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, %v; want 0600", st.Mode(), err)
	}
}

// Guesses sent at the same time must not get around the lockout.
func TestLockoutCountsParallelGuesses(t *testing.T) {
	s := newServer(t)
	var mu sync.Mutex
	got := map[int]int{}
	var wg sync.WaitGroup
	for range 4 * maxFails {
		wg.Go(func() {
			r := s.login("bad")
			mu.Lock()
			got[r.status]++
			mu.Unlock()
		})
	}
	wg.Wait()
	if got[401] != maxFails || got[429] != 3*maxFails {
		t.Errorf("statuses = %v, want %d times 401 and the rest 429", got, maxFails)
	}
}
