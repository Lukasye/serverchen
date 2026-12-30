package server

import (
	"errors"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// access says who may use a route.
type access int

const (
	anyone access = iota // no login needed
	member               // a user who is logged in, or an API token
	person               // only a user who is logged in: a leaked token must not get this far
)

type route struct {
	access access
	handle func(w http.ResponseWriter, r *http.Request, who *identity) error
	needAI bool // refused while AI_DIR is not set
}

// routes is the whole admin API, by method and path. docs/api.md describes it.
var routes = map[string]route{
	"GET /":          {access: anyone, handle: uiFile("index.html")},
	"GET /app.js":    {access: anyone, handle: uiFile("app.js")},
	"GET /style.css": {access: anyone, handle: uiFile("style.css")},

	"POST /api/login":  {access: anyone, handle: handleLogin},
	"POST /api/logout": {access: anyone, handle: handleLogout},

	"GET /api/me":                  {access: member, handle: handleMe},
	"POST /api/password":           {access: person, handle: handleChangePassword},
	"GET /api/users":               {access: person, handle: handleUsers},
	"POST /api/users":              {access: person, handle: handleAddUser},
	"DELETE /api/users":            {access: person, handle: handleRemoveUser},
	"POST /api/users/reset":        {access: person, handle: handleResetPassword},
	"POST /api/users/reset-totp":   {access: person, handle: handleResetTOTP},
	"POST /api/users/require-totp": {access: person, handle: handleRequireTOTP},
	"POST /api/totp/setup":         {access: person, handle: handleSetupTOTP},
	"POST /api/totp":               {access: person, handle: handleConfirmTOTP},
	"DELETE /api/totp":             {access: person, handle: handleDisableTOTP},
	"GET /api/tokens":              {access: person, handle: handleTokens},
	"POST /api/tokens":             {access: person, handle: handleAddToken},
	"DELETE /api/tokens":           {access: person, handle: handleRemoveToken},

	"GET /api/info":         {access: member, handle: handleInfo},
	"GET /api/stats":        {access: member, handle: handleStats},
	"GET /api/files":        {access: member, handle: handleList},
	"GET /api/file":         {access: member, handle: handleDownload},
	"PUT /api/file":         {access: member, handle: handleUpload},
	"DELETE /api/file":      {access: member, handle: handleDelete},
	"POST /api/mkdir":       {access: member, handle: handleMakeDir},
	"POST /api/extract":     {access: member, handle: handleExtract},
	"GET /api/zip":          {access: member, handle: handleZip},
	"GET /api/zip-progress": {access: member, handle: handleZipProgress},

	"GET /api/settings":          {access: member, handle: handleSettings},
	"PUT /api/settings":          {access: member, handle: handleChangeSettings},
	"GET /api/versions":          {access: member, handle: handleVersions},
	"POST /api/versions/restore": {access: member, handle: handleRestore},

	"GET /api/ai":          {access: member, handle: handleDraft},
	"GET /api/ai/diff":     {access: member, handle: handleDraftDiff, needAI: true},
	"GET /api/ai/file":     {access: member, handle: handleDraftRead, needAI: true},
	"PUT /api/ai/file":     {access: member, handle: handleDraftWrite, needAI: true},
	"DELETE /api/ai/file":  {access: member, handle: handleDraftDelete, needAI: true},
	"POST /api/ai/reset":   {access: member, handle: handleDraftReset, needAI: true},
	"POST /api/ai/accept":  {access: person, handle: handleDraftAccept, needAI: true},
	"POST /api/ai/preview": {access: person, handle: handleOpenPreview, needAI: true},

	"GET /api/ai/settings":   {access: person, handle: handleAISettings, needAI: true},
	"PUT /api/ai/settings":   {access: person, handle: handleChangeAISettings, needAI: true},
	"GET /api/ai/chat":       {access: person, handle: handleChat, needAI: true},
	"POST /api/ai/chat":      {access: person, handle: handleSendChat, needAI: true},
	"DELETE /api/ai/chat":    {access: person, handle: handleNewChat, needAI: true},
	"POST /api/ai/chat/stop": {access: person, handle: handleStopChat, needAI: true},
}

func adminRoute(w http.ResponseWriter, r *http.Request) error {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")

	if strings.HasPrefix(r.URL.Path, previewPrefix) {
		return previewHandler(w, r)
	}
	if err := refuseCrossOrigin(r); err != nil {
		return err
	}
	key := r.Method + " " + r.URL.Path
	rt, found := routes[key]
	if found && rt.access == anyone {
		return rt.handle(w, r, nil)
	}
	who := authenticate(r)
	if err := who.mayUse(key); err != nil {
		return err
	}
	if !found {
		return herr(404, "not found")
	}
	if rt.access == person && who.session == "" {
		return herr(403, "this works only after logging in, not with a token")
	}
	if rt.needAI && cfg.aiDir == "" {
		return herr(409, "AI editing is not configured (set AI_DIR)")
	}
	return rt.handle(w, r, who)
}

// refuseCrossOrigin protects requests that change something. Cookies are shared across ports of one host, so
// the site on :8080 could otherwise make the browser send authenticated requests to the admin port.
func refuseCrossOrigin(r *http.Request) error {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return nil
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return nil
	}
	if u, err := url.Parse(origin); err != nil || u.Host != r.Host {
		return herr(403, "cross-origin request refused")
	}
	return nil
}

// mayUse refuses strangers, and users who must first finish setting up their account.
func (who *identity) mayUse(key string) error {
	switch {
	case who == nil:
		return herr(401, "unauthorized")
	case key == "GET /api/me":
		return nil
	case who.mustChange && key != "POST /api/password":
		return herr(403, "choose your own password first")
	case who.mustSetUpTOTP && !who.mustChange && key != "POST /api/totp/setup" && key != "POST /api/totp":
		return herr(403, "two-factor login is now required, reload the page to set it up")
	}
	return nil
}

func adminHandler(w http.ResponseWriter, r *http.Request) {
	err := adminRoute(w, r)
	if err == nil {
		return
	}
	if sw, ok := w.(*statusWriter); ok && sw.wrote {
		panic(http.ErrAbortHandler) // too late for an error message: drop the connection, so the client sees a failure
	}
	var he *httpError
	if errors.As(err, &he) {
		sendJSON(w, he.status, map[string]string{"error": he.msg})
		return
	}
	log.Print(err)
	sendJSON(w, 500, map[string]string{"error": "internal error"})
}

func adminServer() *http.Server {
	s := &http.Server{
		Addr:              hostPort(cfg.adminHost, cfg.adminPort),
		Handler:           serve("admin", http.HandlerFunc(adminHandler), nil),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       10 * time.Minute, // large uploads on a slow link
		IdleTimeout:       60 * time.Second,
	}
	s.RegisterOnShutdown(stopChat)
	return s
}
