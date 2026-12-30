package server

import "net/http"

func handleLogin(w http.ResponseWriter, r *http.Request, _ *identity) error {
	in, err := readJSON(r)
	if err != nil {
		return err
	}
	cookie, err := login(r, in.text("username"), in.text("password"), in.text("code"))
	if err == errNeedCode {
		sendJSON(w, 401, map[string]any{"error": err.Error(), "needCode": true})
		return nil
	}
	if err != nil {
		return err
	}
	w.Header().Set("Set-Cookie", cookie)
	return sendOK(w, nil)
}

func handleLogout(w http.ResponseWriter, r *http.Request, _ *identity) error {
	w.Header().Set("Set-Cookie", logout(r))
	return sendOK(w, nil)
}

func handleMe(w http.ResponseWriter, _ *http.Request, who *identity) error {
	return sendPrivate(w, map[string]any{"name": who.name, "mustChange": who.mustChange, "minPassword": minPassword,
		"totp": who.totp, "mustSetUpTotp": who.mustSetUpTOTP}, nil)
}

func handleChangePassword(w http.ResponseWriter, r *http.Request, who *identity) error {
	in, err := readJSON(r)
	if err != nil {
		return err
	}
	return sendOK(w, changePassword(r, who, in.text("current"), in.text("password")))
}

func handleUsers(w http.ResponseWriter, _ *http.Request, _ *identity) error {
	type item struct {
		Name       string `json:"name"`
		Created    int64  `json:"created"`
		MustChange bool   `json:"mustChange"`
		TOTP       bool   `json:"totp"`
	}
	list := []item{}
	authMu.Lock()
	for _, u := range users {
		list = append(list, item{u.Name, u.Created, u.MustChange, u.TOTP != nil})
	}
	required := requireTOTP
	authMu.Unlock()
	return sendPrivate(w, map[string]any{"users": list, "saved": cfg.usersFile != "", "requireTotp": required}, nil)
}

func handleAddUser(w http.ResponseWriter, r *http.Request, who *identity) error {
	in, err := readJSON(r)
	if err != nil {
		return err
	}
	password, err := addUser(who.name, in.text("name"))
	return sendPrivate(w, map[string]string{"password": password}, err)
}

func handleRemoveUser(w http.ResponseWriter, r *http.Request, who *identity) error {
	return sendOK(w, removeUser(who.name, r.URL.Query().Get("name")))
}

func handleResetPassword(w http.ResponseWriter, r *http.Request, who *identity) error {
	password, err := resetPassword(who.name, r.URL.Query().Get("name"))
	return sendPrivate(w, map[string]string{"password": password}, err)
}

func handleResetTOTP(w http.ResponseWriter, r *http.Request, who *identity) error {
	return sendOK(w, resetTOTP(who.name, r.URL.Query().Get("name")))
}

func handleRequireTOTP(w http.ResponseWriter, r *http.Request, who *identity) error {
	in, err := readJSON(r)
	if err != nil {
		return err
	}
	on, isBool := in["on"].(bool)
	if !isBool {
		return herr(400, "on must be true or false")
	}
	return sendOK(w, setRequireTOTP(who.name, on))
}

func handleSetupTOTP(w http.ResponseWriter, r *http.Request, who *identity) error {
	in, err := readJSON(r)
	if err != nil {
		return err
	}
	out, err := setupTOTP(r, who, in.text("password"))
	return sendPrivate(w, out, err)
}

func handleConfirmTOTP(w http.ResponseWriter, r *http.Request, who *identity) error {
	in, err := readJSON(r)
	if err != nil {
		return err
	}
	return sendOK(w, confirmTOTP(who, in.text("code")))
}

func handleDisableTOTP(w http.ResponseWriter, r *http.Request, who *identity) error {
	in, err := readJSON(r)
	if err != nil {
		return err
	}
	return sendOK(w, disableTOTP(r, who, in.text("password")))
}

func handleTokens(w http.ResponseWriter, _ *http.Request, who *identity) error {
	type item struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Created int64  `json:"created"`
	}
	list := []item{}
	authMu.Lock()
	if u := findUser(users, who.name); u != nil {
		for _, t := range u.Tokens {
			list = append(list, item{t.ID, t.Name, t.Created})
		}
	}
	authMu.Unlock()
	return sendPrivate(w, map[string]any{"tokens": list}, nil)
}

func handleAddToken(w http.ResponseWriter, r *http.Request, who *identity) error {
	in, err := readJSON(r)
	if err != nil {
		return err
	}
	token, err := addToken(who.name, in.text("name"))
	return sendPrivate(w, map[string]string{"token": token}, err)
}

func handleRemoveToken(w http.ResponseWriter, r *http.Request, who *identity) error {
	return sendOK(w, removeToken(who.name, r.URL.Query().Get("id")))
}
