package server

import (
	"bytes"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Accounts. Every user has the same rights, including adding and removing users. Kept in memory;
// saved to USERS_FILE on every change when that is set.

const (
	firstUser   = "admin" // created from ADMIN_PASSWORD
	minPassword = 12      // for passwords chosen in the UI
	maxTokens   = 50      // per user
	hashRounds  = 600_000 // PBKDF2-HMAC-SHA256, as OWASP recommends
	tokenPrefix = "sct_"
)

type User struct {
	Name       string  `json:"name"`
	Created    int64   `json:"created"` // ms since the epoch
	Salt       []byte  `json:"salt"`
	Hash       []byte  `json:"hash"`
	Rounds     int     `json:"rounds"`
	MustChange bool    `json:"mustChange"`     // the password was generated for them; they must choose their own
	TOTP       []byte  `json:"totp,omitempty"` // secret of the second factor; nil = off
	Tokens     []Token `json:"tokens"`
}

// Token lets a script use the API as its user. Only a hash is kept. The token itself is random and
// long, so a fast hash is enough.
type Token struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Created int64  `json:"created"`
	Hash    string `json:"hash"`
}

var (
	users       []User // guarded by authMu
	requireTOTP bool   // every user must set up a second factor; guarded by authMu, saved with the users
	userName    = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,31}$`)
	hashing     = make(chan struct{}, 1) // one password hash at a time, so logins cannot take over a small CPU
)

func (u *User) setPassword(password string) {
	u.Salt = make([]byte, 16)
	rand.Read(u.Salt)
	u.Rounds = hashRounds
	u.Hash = hashPassword(password, u.Salt, u.Rounds)
}

func hashPassword(password string, salt []byte, rounds int) []byte {
	hashing <- struct{}{}
	defer func() { <-hashing }()
	h, err := pbkdf2.Key(sha256.New, password, salt, rounds, sha256.Size)
	if err != nil {
		panic(err) // only for invalid parameters
	}
	return h
}

func (u *User) passwordOK(password string) bool {
	return subtle.ConstantTimeCompare(hashPassword(password, u.Salt, u.Rounds), u.Hash) == 1
}

func tokenHash(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

// usersFile is the content of USERS_FILE. The rule about second factors is here and not with the
// settings, because damaged settings fall back to defaults and API tokens can change them.
type usersFile struct {
	Users       []User `json:"users"`
	RequireTOTP bool   `json:"requireTotp"`
}

func findUser(list []User, name string) *User {
	for i := range list {
		if list[i].Name == name {
			return &list[i]
		}
	}
	return nil
}

// changeUsersLocked applies fn to a copy and keeps it only if it could be saved. Caller holds authMu.
func changeUsersLocked(fn func(list *[]User) error) error {
	next := slices.Clone(users)
	for i := range next {
		next[i].Tokens = slices.Clone(next[i].Tokens)
	}
	if err := fn(&next); err != nil {
		return err
	}
	if cfg.usersFile != "" {
		b, err := json.Marshal(usersFile{next, requireTOTP})
		if err != nil {
			return err
		}
		if err := writeFileAtomic(cfg.usersFile, b, 0o600); err != nil {
			return err
		}
	}
	users = next
	return nil
}

// loadUsers reads USERS_FILE, or creates the first user from ADMIN_PASSWORD. A damaged file is an
// error: starting over would bring back an old password and drop all users.
func loadUsers() error {
	authMu.Lock()
	defer authMu.Unlock()
	if cfg.usersFile != "" {
		b, err := os.ReadFile(cfg.usersFile)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("cannot read USERS_FILE: %w", err)
		}
		if err == nil {
			var saved usersFile
			if err := json.Unmarshal(b, &saved); err != nil {
				return fmt.Errorf("USERS_FILE %s is damaged: %w", cfg.usersFile, err)
			}
			for _, u := range saved.Users {
				if u.Name == "" || len(u.Salt) == 0 || len(u.Hash) != sha256.Size || u.Rounds < 1 {
					return fmt.Errorf("USERS_FILE %s is damaged: incomplete user %q", cfg.usersFile, u.Name)
				}
			}
			if len(saved.Users) == 0 {
				return fmt.Errorf("USERS_FILE %s has no users", cfg.usersFile)
			}
			users, requireTOTP = saved.Users, saved.RequireTOTP
		}
	}
	if len(users) > 0 && !cfg.resetAdmin {
		return nil
	}
	if len(cfg.password) < 8 {
		return errors.New("ADMIN_PASSWORD must be set (min 8 chars). See .env.example")
	}
	if cfg.password == examplePassword {
		return errors.New("ADMIN_PASSWORD is still the example value from .env.example. Choose your own")
	}
	if cfg.usersFile != "" {
		if err := os.MkdirAll(filepath.Dir(cfg.usersFile), 0o755); err != nil {
			return err
		}
	}
	err := changeUsersLocked(func(list *[]User) error {
		u := findUser(*list, firstUser)
		if u == nil {
			*list = append(*list, User{Name: firstUser, Created: time.Now().UnixMilli()})
			u = &(*list)[len(*list)-1]
		}
		u.setPassword(cfg.password)
		u.MustChange, u.TOTP = false, nil // the phone may be what was lost
		return nil
	})
	if err != nil {
		return fmt.Errorf("cannot save USERS_FILE: %w", err)
	}
	if cfg.resetAdmin {
		log.Printf("RESET_ADMIN: user %q now has the password from ADMIN_PASSWORD and no two-factor login. Remove RESET_ADMIN, or every start does this again", firstUser)
	}
	return nil
}

func addUser(by, name string) (password string, err error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if !userName.MatchString(name) {
		return "", herr(400, "a user name has 1 to 32 characters: a-z, 0-9, dot, dash or underscore")
	}
	password = rand.Text()[:16]
	u := User{Name: name, Created: time.Now().UnixMilli(), MustChange: true}
	u.setPassword(password)
	authMu.Lock()
	defer authMu.Unlock()
	err = changeUsersLocked(func(list *[]User) error {
		if findUser(*list, by) == nil {
			return herr(401, "unauthorized") // removed in the meantime
		}
		if findUser(*list, name) != nil {
			return herr(409, "user "+name+" already exists")
		}
		*list = append(*list, u)
		return nil
	})
	if err != nil {
		return "", err
	}
	log.Printf("%s added user %s", by, name)
	return password, nil
}

// resetPassword gives another user a new generated password and ends their sessions.
func resetPassword(by, name string) (password string, err error) {
	if by == name {
		return "", herr(400, "change your own password instead")
	}
	password = rand.Text()[:16]
	var fresh User
	fresh.setPassword(password)
	authMu.Lock()
	defer authMu.Unlock()
	err = changeUsersLocked(func(list *[]User) error {
		if findUser(*list, by) == nil {
			return herr(401, "unauthorized")
		}
		u := findUser(*list, name)
		if u == nil {
			return herr(404, "user not found")
		}
		u.Salt, u.Hash, u.Rounds, u.MustChange = fresh.Salt, fresh.Hash, fresh.Rounds, true
		return nil
	})
	if err != nil {
		return "", err
	}
	endSessionsLocked(name, "")
	log.Printf("%s reset the password of %s", by, name)
	return password, nil
}

// removeUser also ends the user's sessions and tokens. Nobody can remove themselves, and by must still
// exist, so one user always remains.
func removeUser(by, name string) error {
	if by == name {
		return herr(400, "you cannot remove yourself")
	}
	authMu.Lock()
	defer authMu.Unlock()
	err := changeUsersLocked(func(list *[]User) error {
		if findUser(*list, by) == nil {
			return herr(401, "unauthorized")
		}
		if findUser(*list, name) == nil {
			return herr(404, "user not found")
		}
		*list = slices.DeleteFunc(*list, func(u User) bool { return u.Name == name })
		return nil
	})
	if err != nil {
		return err
	}
	endSessionsLocked(name, "")
	clearTOTPLocked(name)
	log.Printf("%s removed user %s", by, name)
	return nil
}

// changePassword sets the caller's own password and ends their other sessions. A user with a generated
// password has just logged in with it, so only others must repeat the current one.
func changePassword(r *http.Request, who *identity, current, password string) error {
	if len(password) < minPassword {
		return herr(400, fmt.Sprintf("the new password needs at least %d characters", minPassword))
	}
	authMu.Lock()
	u := findUser(users, who.name)
	if u == nil {
		authMu.Unlock()
		return herr(401, "unauthorized")
	}
	before := *u
	authMu.Unlock()
	if !before.MustChange {
		checked, locked := checkPassword(r, who.name, current)
		if locked {
			return herr(429, "too many attempts, wait 60 seconds")
		}
		if checked == nil {
			return herr(403, "the current password is wrong")
		}
		before = *checked
	}
	if before.passwordOK(password) {
		return herr(400, "the new password must differ from the current one")
	}
	var fresh User
	fresh.setPassword(password)
	authMu.Lock()
	defer authMu.Unlock()
	err := changeUsersLocked(func(list *[]User) error {
		u := findUser(*list, who.name)
		if u == nil || !bytes.Equal(u.Hash, before.Hash) {
			return herr(409, "the account was changed in the meantime, log in again")
		}
		u.Salt, u.Hash, u.Rounds, u.MustChange = fresh.Salt, fresh.Hash, fresh.Rounds, false
		return nil
	})
	if err != nil {
		return err
	}
	endSessionsLocked(who.name, who.session)
	return nil
}

func addToken(user, name string) (token string, err error) {
	name = cleanName(strings.TrimSpace(name))
	if name == "" {
		return "", herr(400, "token name required")
	}
	token = tokenPrefix + rand.Text()
	t := Token{ID: strings.ToLower(rand.Text()[:12]), Name: name, Created: time.Now().UnixMilli(), Hash: tokenHash(token)}
	authMu.Lock()
	defer authMu.Unlock()
	return token, changeUsersLocked(func(list *[]User) error {
		u := findUser(*list, user)
		if u == nil {
			return herr(401, "unauthorized")
		}
		if len(u.Tokens) >= maxTokens {
			return herr(409, "too many tokens, revoke one first")
		}
		u.Tokens = append(u.Tokens, t)
		return nil
	})
}

func removeToken(user, id string) error {
	authMu.Lock()
	defer authMu.Unlock()
	return changeUsersLocked(func(list *[]User) error {
		u := findUser(*list, user)
		if u == nil {
			return herr(401, "unauthorized")
		}
		n := len(u.Tokens)
		u.Tokens = slices.DeleteFunc(u.Tokens, func(t Token) bool { return t.ID == id })
		if len(u.Tokens) == n {
			return herr(404, "token not found")
		}
		return nil
	})
}
