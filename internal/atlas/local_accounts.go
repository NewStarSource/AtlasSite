package atlas

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

const (
	authSourceStarAccount = "star_account"
	authSourceAtlasLocal  = "atlas_local"
	localPasswordRounds   = 600_000
	localRecoveryWindow   = 30 * 24 * time.Hour
)

var localPasswordSlots = make(chan struct{}, 3)

func (app *App) localAccountsRoutes(router chi.Router) {
	router.Get("/register", app.registerPage)
	router.Post("/auth/local/register", app.registerLocalAccount)
	router.Post("/auth/local/login", app.loginLocalAccount)
	router.Post("/auth/local/reauthenticate", app.reauthenticateLocalAccount)
	router.Post("/auth/local/recover", app.recoverLocalAccount)
	router.Post("/auth/local/password", app.changeLocalPassword)
	router.Get("/settings/profile", app.localProfilePage)
	router.Post("/settings/profile", app.updateLocalProfile)
	router.Get("/setup/accounts", app.accountSetupPage)
	router.Post("/setup/accounts", app.saveAccountSetup)
	router.Post("/admin/reset-account-oobe", app.resetAccountSetupOOBE)
}

func (app *App) localAccountsEnabled() (bool, error) {
	var value string
	err := app.db.QueryRow("SELECT value FROM app_settings WHERE key='atlas_accounts_enabled'").Scan(&value)
	return value == "true", err
}

func (app *App) accountSetupComplete() (bool, error) {
	var value string
	err := app.db.QueryRow("SELECT value FROM app_settings WHERE key='accounts_oobe_complete'").Scan(&value)
	return value == "true", err
}

func (app *App) renderLogin(w http.ResponseWriter, r *http.Request) {
	app.renderLoginStatus(w, r, "", "", http.StatusOK)
}

func (app *App) renderLoginStatus(w http.ResponseWriter, r *http.Request, message, username string, status int) {
	body := pageHeading("LOGIN", "登录星图", "", "")
	if message != "" {
		body += `<p class="notice" role="status">` + esc(message) + `</p>`
	}
	body += `<section class="panel local-auth-panel"><h2>星图账号</h2>` + formStart(r, "/auth/local/login") + `<label for="atlas-username">用户名</label><input id="atlas-username" name="username" value="` + esc(username) + `" minlength="3" maxlength="32" autocomplete="username" required><label for="atlas-password">密码</label><input id="atlas-password" name="password" type="password" maxlength="256" autocomplete="current-password" required><button class="btn btn-primary">登录</button></form><p><a href="/register">创建星图账号</a></p></section>`
	app.renderPageStatus(w, r, status, "登录星图", "login", body, "")
}

func (app *App) registerPage(w http.ResponseWriter, r *http.Request) {
	enabled, err := app.localAccountsEnabled()
	if err != nil {
		respond(w, 503, map[string]string{"code": "DEPENDENCY_UNAVAILABLE"})
		return
	}
	if !enabled {
		respond(w, 404, map[string]string{"code": "NOT_FOUND", "message": "Local accounts are not enabled"})
		return
	}
	app.renderRegisterStatus(w, r, "", "", http.StatusOK)
}

func (app *App) renderLocalRecoveryPage(w http.ResponseWriter, r *http.Request, message string, status int) {
	body := pageHeading("ACCOUNT RECOVERY", "恢复星图账号", "", "")
	if message != "" {
		body += `<p class="notice" role="status">` + esc(message) + `</p>`
	}
	body += `<section class="panel local-auth-panel"><p>注销后 30 天内可使用原密码恢复登录。已删除的内容不会恢复。</p>` + formStart(r, "/auth/local/recover") + `<label for="recover-atlas-username">用户名</label><input id="recover-atlas-username" name="username" minlength="3" maxlength="32" autocomplete="username" required><label for="recover-atlas-password">密码</label><input id="recover-atlas-password" name="password" type="password" maxlength="256" autocomplete="current-password" required><button class="btn btn-primary">恢复星图账号</button></form></section>`
	app.renderPageStatus(w, r, status, "恢复星图账号", "settings", body, "")
}

func (app *App) recoverLocalAccount(w http.ResponseWriter, r *http.Request) {
	if !app.allowLocalAuthAttempt(w, r, "recover", 8, time.Hour) {
		return
	}
	username, usernameKey := normalizeLocalUsername(r.FormValue("username"))
	if username == "" {
		app.renderLocalRecoveryPage(w, r, "用户名或密码不正确，或恢复期限已过。", http.StatusUnauthorized)
		return
	}
	var userID, passwordHash string
	var deactivatedAt sql.NullInt64
	err := app.db.QueryRow("SELECT c.user_id,c.password_hash,c.deactivated_at FROM local_credentials c JOIN users u ON u.id=c.user_id WHERE c.username_key=? AND u.identity_source='atlas_local' AND u.status='deactivated'", usernameKey).Scan(&userID, &passwordHash, &deactivatedAt)
	deactivationAge := time.Since(time.Unix(deactivatedAt.Int64, 0))
	if err != nil || !deactivatedAt.Valid || deactivationAge < 0 || deactivationAge > localRecoveryWindow || !verifyLocalPassword(passwordHash, r.FormValue("password")) {
		app.renderLocalRecoveryPage(w, r, "用户名或密码不正确，或恢复期限已过。", http.StatusUnauthorized)
		return
	}
	now := time.Now()
	err = app.applyOperation(operation{EventID: randomID(), ObjectID: userID, Action: "restore-user", CreatedAt: now.Unix()})
	if err != nil {
		app.renderLocalRecoveryPage(w, r, "恢复期限已过或账号状态已改变。", http.StatusConflict)
		return
	}
	tx, err := app.db.BeginTx(r.Context(), nil)
	if err != nil {
		respond(w, 503, map[string]string{"code": "DEPENDENCY_UNAVAILABLE"})
		return
	}
	defer tx.Rollback()
	rawSession, expiry, err := app.issueLocalSession(tx, userID, now, r)
	if err != nil {
		respond(w, 503, map[string]string{"code": "DEPENDENCY_UNAVAILABLE"})
		return
	}
	if err = tx.Commit(); err != nil {
		respond(w, 503, map[string]string{"code": "DEPENDENCY_UNAVAILABLE"})
		return
	}
	app.cookie(w, "star_atlas_session", rawSession, int(expiry-now.Unix()))
	app.audit("atlas_local_account_recovered")
	http.Redirect(w, r, app.postLoginPath(userID, "/"), http.StatusSeeOther)
}

func (app *App) localProfilePage(w http.ResponseWriter, r *http.Request) {
	identity := app.requireIdentity(w, r, false)
	if identity == nil {
		return
	}
	if identity.AuthSource != authSourceAtlasLocal {
		http.Redirect(w, r, app.config.AccountOrigin+"/profile", http.StatusSeeOther)
		return
	}
	body := pageHeading("PROFILE", "个人资料", "", "") + settingsNav("/settings") + `<section class="panel local-auth-panel">` + formStart(r, "/settings/profile") + `<label for="atlas-alias">公开昵称</label><input id="atlas-alias" name="alias" value="` + esc(identity.Alias) + `" maxlength="40" required><button class="btn btn-primary">保存资料</button></form></section>`
	app.renderPage(w, r, "个人资料", "settings", body)
}

func (app *App) updateLocalProfile(w http.ResponseWriter, r *http.Request) {
	identity := app.requireIdentity(w, r, false)
	if identity == nil {
		return
	}
	if identity.AuthSource != authSourceAtlasLocal || r.ParseForm() != nil {
		respond(w, 400, map[string]string{"code": "INPUT_INVALID"})
		return
	}
	alias := strings.TrimSpace(r.FormValue("alias"))
	if !validOnboardingAlias(alias) {
		body := pageHeading("PROFILE", "个人资料", "", "") + settingsNav("/settings") + `<p class="notice" role="status">昵称最多 40 个字符。</p><section class="panel local-auth-panel">` + formStart(r, "/settings/profile") + `<label for="atlas-alias">公开昵称</label><input id="atlas-alias" name="alias" value="` + esc(alias) + `" maxlength="40" required><button class="btn btn-primary">保存资料</button></form></section>`
		app.renderPageStatus(w, r, 400, "个人资料", "settings", body, "")
		return
	}
	tx, err := app.db.BeginTx(r.Context(), nil)
	if err != nil {
		respond(w, 503, map[string]string{"code": "DEPENDENCY_UNAVAILABLE"})
		return
	}
	defer tx.Rollback()
	if _, err = tx.Exec("UPDATE users SET alias=? WHERE id=? AND identity_source='atlas_local' AND status='active'", alias, identity.ID); err != nil {
		respond(w, 503, map[string]string{"code": "DEPENDENCY_UNAVAILABLE"})
		return
	}
	if _, err = tx.Exec("UPDATE user_settings SET profile_alias_customized=1 WHERE user_id=?", identity.ID); err != nil {
		respond(w, 503, map[string]string{"code": "DEPENDENCY_UNAVAILABLE"})
		return
	}
	if err = tx.Commit(); err != nil {
		respond(w, 503, map[string]string{"code": "DEPENDENCY_UNAVAILABLE"})
		return
	}
	http.Redirect(w, r, "/my", http.StatusSeeOther)
}

func (app *App) renderRegisterStatus(w http.ResponseWriter, r *http.Request, message, username string, status int) {
	body := pageHeading("REGISTER", "创建星图账号", "", "")
	if message != "" {
		body += `<p class="notice" role="status">` + esc(message) + `</p>`
	}
	body += `<section class="panel local-auth-panel">` + formStart(r, "/auth/local/register") + `<label for="atlas-register-username">用户名</label><input id="atlas-register-username" name="username" value="` + esc(username) + `" minlength="3" maxlength="32" autocomplete="username" required><label for="atlas-register-password">密码</label><input id="atlas-register-password" name="password" type="password" minlength="12" maxlength="256" autocomplete="new-password" required><button class="btn btn-primary">注册并继续</button></form></section>`
	app.renderPageStatus(w, r, status, "创建星图账号", "register", body, "")
}

func (app *App) registerLocalAccount(w http.ResponseWriter, r *http.Request) {
	enabled, err := app.localAccountsEnabled()
	if err != nil {
		respond(w, 503, map[string]string{"code": "DEPENDENCY_UNAVAILABLE"})
		return
	}
	if !enabled {
		respond(w, 403, map[string]string{"code": "FORBIDDEN", "message": "Local accounts are not enabled"})
		return
	}
	if !app.allowLocalAuthAttempt(w, r, "register", 8, time.Hour) {
		return
	}
	if r.ParseForm() != nil {
		app.renderRegisterStatus(w, r, "请检查输入内容。", "", http.StatusBadRequest)
		return
	}
	username, usernameKey := normalizeLocalUsername(r.FormValue("username"))
	password := r.FormValue("password")
	if username == "" || !validLocalPassword(password) {
		app.renderRegisterStatus(w, r, "用户名格式无效，密码至少需要 12 个字符。", username, http.StatusBadRequest)
		return
	}
	passwordHash, err := hashLocalPassword(password)
	if err != nil {
		respond(w, 503, map[string]string{"code": "AUTH_BUSY"})
		return
	}
	userID := uuid.NewString()
	accountID := uuid.NewString()
	subjectID := uuid.NewString()
	now := time.Now()
	tx, err := app.db.BeginTx(r.Context(), nil)
	if err != nil {
		respond(w, 503, map[string]string{"code": "DEPENDENCY_UNAVAILABLE"})
		return
	}
	defer tx.Rollback()
	_, err = tx.Exec("INSERT INTO users(id,account_id,subject_id,alias,status,status_version,issuer,identity_source) VALUES(?,?,?,?,'active',1,'atlas-local',?)", userID, accountID, subjectID, username, authSourceAtlasLocal)
	if err == nil {
		_, err = tx.Exec("INSERT INTO local_credentials(user_id,username,username_key,password_hash,created_at,updated_at) VALUES(?,?,?,?,?,?)", userID, username, usernameKey, passwordHash, now.Unix(), now.Unix())
	}
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			app.renderRegisterStatus(w, r, "这个用户名已被使用。", username, http.StatusConflict)
			return
		}
		respond(w, 503, map[string]string{"code": "DEPENDENCY_UNAVAILABLE"})
		return
	}
	rawSession, expiry, err := app.issueLocalSession(tx, userID, now, r)
	if err != nil {
		respond(w, 503, map[string]string{"code": "DEPENDENCY_UNAVAILABLE"})
		return
	}
	if err = tx.Commit(); err != nil {
		respond(w, 503, map[string]string{"code": "DEPENDENCY_UNAVAILABLE"})
		return
	}
	app.cookie(w, "star_atlas_session", rawSession, int(expiry-now.Unix()))
	app.audit("atlas_local_account_registered")
	http.Redirect(w, r, "/onboarding/profile", http.StatusSeeOther)
}

func (app *App) loginLocalAccount(w http.ResponseWriter, r *http.Request) {
	enabled, err := app.localAccountsEnabled()
	if err != nil {
		respond(w, 503, map[string]string{"code": "DEPENDENCY_UNAVAILABLE"})
		return
	}
	if !enabled {
		respond(w, 403, map[string]string{"code": "FORBIDDEN", "message": "Local accounts are not enabled"})
		return
	}
	if r.ParseForm() != nil {
		app.renderLoginStatus(w, r, "用户名或密码不正确。", "", http.StatusUnauthorized)
		return
	}
	username, usernameKey := normalizeLocalUsername(r.FormValue("username"))
	if username == "" {
		app.renderLoginStatus(w, r, "用户名或密码不正确。", "", http.StatusUnauthorized)
		return
	}
	if !app.allowLocalAuthAttempt(w, r, "login:"+usernameKey, 12, time.Minute) {
		return
	}
	password := r.FormValue("password")
	var userID, passwordHash string
	var mustChangePassword int
	err = app.db.QueryRow("SELECT c.user_id,c.password_hash,c.password_reset_required FROM local_credentials c JOIN users u ON u.id=c.user_id WHERE c.username_key=? AND u.status='active'", usernameKey).Scan(&userID, &passwordHash, &mustChangePassword)
	if err != nil || !verifyLocalPassword(passwordHash, password) {
		app.audit("atlas_local_login_rejected")
		app.renderLoginStatus(w, r, "用户名或密码不正确。", username, http.StatusUnauthorized)
		return
	}
	now := time.Now()
	tx, err := app.db.BeginTx(r.Context(), nil)
	if err != nil {
		respond(w, 503, map[string]string{"code": "DEPENDENCY_UNAVAILABLE"})
		return
	}
	defer tx.Rollback()
	rawSession, expiry, err := app.issueLocalSession(tx, userID, now, r)
	if err != nil {
		respond(w, 503, map[string]string{"code": "DEPENDENCY_UNAVAILABLE"})
		return
	}
	if err = tx.Commit(); err != nil {
		respond(w, 503, map[string]string{"code": "DEPENDENCY_UNAVAILABLE"})
		return
	}
	app.cookie(w, "star_atlas_session", rawSession, int(expiry-now.Unix()))
	app.audit("atlas_local_login_succeeded")
	location := app.postLoginPath(userID, "/")
	if mustChangePassword == 1 {
		location = "/security?password_reset=1"
	}
	http.Redirect(w, r, location, http.StatusSeeOther)
}

func (app *App) issueLocalSession(tx *sql.Tx, userID string, now time.Time, request *http.Request) (string, int64, error) {
	if current, err := request.Cookie("star_atlas_session"); err == nil {
		if _, err = tx.Exec("UPDATE sessions SET revoked_at=? WHERE token_hash=? AND revoked_at IS NULL", now.Unix(), digest(current.Value)); err != nil {
			return "", 0, err
		}
	}
	rawSession := token()
	expiry := now.Add(7 * 24 * time.Hour).Unix()
	_, err := tx.Exec("INSERT INTO sessions(id,token_hash,user_id,account_session_id,created_at,expires_at,auth_time,reauthenticated_at) VALUES(?,?,?,'',?,?,?,0)", uuid.NewString(), digest(rawSession), userID, now.Unix(), expiry, now.Unix())
	if err != nil {
		return "", 0, err
	}
	return rawSession, expiry, nil
}

func (app *App) allowLocalAuthAttempt(w http.ResponseWriter, r *http.Request, operation string, limit int, window time.Duration) bool {
	if err := r.ParseForm(); err != nil {
		respond(w, 400, map[string]string{"code": "INPUT_INVALID"})
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	keys := []string{digest("atlas-local:" + operation + ":" + host)}
	if strings.HasPrefix(operation, "login:") || operation == "recover" {
		keys = append(keys, digest("atlas-local:login:"+host))
	}
	now := time.Now()
	for _, key := range keys {
		var count int
		err = app.db.QueryRowContext(r.Context(), "INSERT INTO auth_limits(key,count,reset_at) VALUES(?,1,?) ON CONFLICT(key) DO UPDATE SET count=CASE WHEN reset_at<=? THEN 1 ELSE count+1 END,reset_at=CASE WHEN reset_at<=? THEN excluded.reset_at ELSE reset_at END RETURNING count", key, now.Add(window).Unix(), now.Unix(), now.Unix()).Scan(&count)
		if err != nil {
			respond(w, 503, map[string]string{"code": "DEPENDENCY_UNAVAILABLE"})
			return false
		}
		if count > limit {
			respond(w, 429, map[string]string{"code": "RATE_LIMITED"})
			return false
		}
	}
	return true
}

func normalizeLocalUsername(value string) (string, string) {
	value = strings.TrimSpace(strings.ToLower(value))
	if len(value) < 3 || len(value) > 32 || !isASCIILetterOrDigit(value[0]) {
		return "", ""
	}
	for _, character := range value {
		if !isASCIILetterOrDigit(byte(character)) && character != '.' && character != '_' && character != '-' {
			return "", ""
		}
	}
	return value, value
}

func isASCIILetterOrDigit(value byte) bool {
	return value >= 'a' && value <= 'z' || value >= '0' && value <= '9'
}

func validLocalPassword(value string) bool {
	length := utf8.RuneCountInString(value)
	return utf8.ValidString(value) && length >= 12 && length <= 256 && len(value) <= 1024
}

func hashLocalPassword(password string) (string, error) {
	select {
	case localPasswordSlots <- struct{}{}:
		defer func() { <-localPasswordSlots }()
	default:
		return "", errors.New("password hashing is busy")
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	derived, err := pbkdf2.Key(sha256.New, password, salt, localPasswordRounds, 32)
	if err != nil {
		return "", err
	}
	return "pbkdf2-sha256$" + strconv.Itoa(localPasswordRounds) + "$" + base64.RawStdEncoding.EncodeToString(salt) + "$" + base64.RawStdEncoding.EncodeToString(derived), nil
}

func verifyLocalPassword(encoded, password string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" {
		return false
	}
	iterations, err := strconv.Atoi(parts[1])
	if err != nil || iterations < 100_000 || iterations > 1_000_000 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil || len(salt) != 16 {
		return false
	}
	expected, err := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil || len(expected) != 32 {
		return false
	}
	select {
	case localPasswordSlots <- struct{}{}:
		defer func() { <-localPasswordSlots }()
	default:
		return false
	}
	actual, err := pbkdf2.Key(sha256.New, password, salt, iterations, len(expected))
	return err == nil && subtle.ConstantTimeCompare(actual, expected) == 1
}

func (app *App) accountSetupPage(w http.ResponseWriter, r *http.Request) {
	// Legacy route - redirect to new OOBE flow
	http.Redirect(w, r, "/onboarding/accounts?review=1", http.StatusSeeOther)
}

func accountOrbitSVG() string {
	return `<svg viewBox="0 0 280 180" role="img" aria-label="新星账号与星图账号彼此独立"><circle cx="84" cy="88" r="42" fill="#eaf1ff" stroke="#1a4be0" stroke-width="2"/><circle cx="84" cy="72" r="12" fill="#1a4be0"/><path d="M60 115c4-17 13-25 24-25s20 8 24 25" fill="#b7c9e7" stroke="#1a4be0" stroke-width="2"/><circle cx="196" cy="88" r="42" fill="#eef6ed" stroke="#23804a" stroke-width="2"/><circle cx="196" cy="72" r="12" fill="#23804a"/><path d="M172 115c4-17 13-25 24-25s20 8 24 25" fill="#bbdbc1" stroke="#23804a" stroke-width="2"/><path d="M140 54v68" stroke="#747987" stroke-width="2" stroke-dasharray="4 5"/></svg>`
}

func (app *App) requireAccountAdmin(w http.ResponseWriter, r *http.Request) bool {
	identity, degraded, err := app.currentIdentity(r)
	if err != nil || degraded {
		respond(w, 503, map[string]string{"code": "IDENTITY_UNAVAILABLE"})
		return false
	}
	if identity == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return false
	}
	role, err := managementAccess(app.db, identity.ID)
	if err != nil {
		respond(w, 503, map[string]string{"code": "DEPENDENCY_UNAVAILABLE"})
		return false
	}
	if role != "admin" {
		respond(w, 403, map[string]string{"code": "FORBIDDEN"})
		return false
	}
	return true
}

func (app *App) saveAccountSetup(w http.ResponseWriter, r *http.Request) {
	// Legacy route - redirect to new OOBE API
	http.Redirect(w, r, "/api/v1/onboarding/accounts", http.StatusSeeOther)
}

func (app *App) resetAccountSetupOOBE(w http.ResponseWriter, r *http.Request) {
	if !app.requireAccountAdmin(w, r) {
		return
	}
	if r.ParseForm() != nil {
		respond(w, 400, map[string]string{"code": "INPUT_INVALID"})
		return
	}
	confirm := r.FormValue("confirm")
	if confirm != "reset-account-oobe" {
		respond(w, 400, map[string]string{"code": "INPUT_INVALID", "message": "Confirmation value mismatch"})
		return
	}
	tx, err := app.db.BeginTx(r.Context(), nil)
	if err != nil {
		respond(w, 503, map[string]string{"code": "DEPENDENCY_UNAVAILABLE"})
		return
	}
	defer tx.Rollback()
	if _, err = tx.Exec("UPDATE app_settings SET value='false',updated_at=? WHERE key='accounts_oobe_complete'", time.Now().Unix()); err != nil {
		respond(w, 503, map[string]string{"code": "DEPENDENCY_UNAVAILABLE"})
		return
	}
	if err = tx.Commit(); err != nil {
		respond(w, 503, map[string]string{"code": "DEPENDENCY_UNAVAILABLE"})
		return
	}
	app.audit("atlas_accounts_oobe_reset")
	http.Redirect(w, r, "/onboarding/accounts", http.StatusSeeOther)
}

func (app *App) postLoginPath(userID, fallback string) string {
	role, err := managementAccess(app.db, userID)
	if err == nil && role == "admin" {
		complete, settingErr := app.accountSetupComplete()
		if settingErr == nil && !complete {
			return "/onboarding/accounts"
		}
	}

	// Check regular user onboarding
	var onboardingCompleted int
	if err := app.db.QueryRow("SELECT onboarding_completed FROM user_settings WHERE user_id=?", userID).Scan(&onboardingCompleted); err == nil && onboardingCompleted == 0 {
		return "/onboarding/profile"
	}

	return fallback
}

func (app *App) renderLocalReauthentication(w http.ResponseWriter, r *http.Request, message string) {
	body := pageHeading("VERIFY IDENTITY", "验证星图账号", "", "")
	if message != "" {
		body += `<p class="notice" role="status">` + esc(message) + `</p>`
	}
	body += `<section class="panel local-auth-panel">` + formStart(r, "/auth/local/reauthenticate") + `<label for="atlas-reauth-password">密码</label><input id="atlas-reauth-password" name="password" type="password" autocomplete="current-password" required><button class="btn btn-primary">继续</button></form></section>`
	app.renderPage(w, r, "验证身份", "security", body)
}

func (app *App) reauthenticateLocalAccount(w http.ResponseWriter, r *http.Request) {
	identity, degraded, err := app.currentIdentity(r)
	if err != nil || degraded {
		respond(w, 503, map[string]string{"code": "IDENTITY_UNAVAILABLE"})
		return
	}
	if identity == nil || identity.AuthSource != authSourceAtlasLocal {
		respond(w, 401, map[string]string{"code": "SESSION_REQUIRED"})
		return
	}
	if !app.allowLocalAuthAttempt(w, r, "reauth:"+identity.ID, 8, time.Minute) {
		return
	}
	if !app.verifyLocalCredentials(identity.ID, r.FormValue("password")) {
		app.renderLocalReauthentication(w, r, "密码不正确。")
		return
	}
	current, err := r.Cookie("star_atlas_session")
	if err != nil {
		respond(w, 401, map[string]string{"code": "SESSION_REQUIRED"})
		return
	}
	now := time.Now().Unix()
	if _, err = app.db.ExecContext(r.Context(), "UPDATE sessions SET auth_time=?,reauthenticated_at=? WHERE token_hash=? AND user_id=? AND revoked_at IS NULL AND expires_at>?", now, now, digest(current.Value), identity.ID, now); err != nil {
		respond(w, 503, map[string]string{"code": "DEPENDENCY_UNAVAILABLE"})
		return
	}
	app.audit("atlas_local_reauthenticated")
	http.Redirect(w, r, "/security", http.StatusSeeOther)
}

func (app *App) changeLocalPassword(w http.ResponseWriter, r *http.Request) {
	identity, degraded, err := app.currentIdentity(r)
	if err != nil || degraded {
		respond(w, 503, map[string]string{"code": "IDENTITY_UNAVAILABLE"})
		return
	}
	if identity == nil || identity.AuthSource != authSourceAtlasLocal {
		respond(w, 403, map[string]string{"code": "FORBIDDEN"})
		return
	}
	if !app.allowLocalAuthAttempt(w, r, "password-change:"+identity.ID, 5, time.Hour) {
		return
	}
	newPassword := r.FormValue("new_password")
	if !app.verifyLocalCredentials(identity.ID, r.FormValue("current_password")) || !validLocalPassword(newPassword) || newPassword != r.FormValue("confirm_password") {
		app.renderSecurityMessage(w, r, identity, false, "请检查当前密码和新密码。")
		return
	}
	passwordHash, err := hashLocalPassword(newPassword)
	if err != nil {
		respond(w, 503, map[string]string{"code": "AUTH_BUSY"})
		return
	}
	current, err := r.Cookie("star_atlas_session")
	if err != nil {
		respond(w, 401, map[string]string{"code": "SESSION_REQUIRED"})
		return
	}
	now := time.Now().Unix()
	tx, err := app.db.BeginTx(r.Context(), nil)
	if err != nil {
		respond(w, 503, map[string]string{"code": "DEPENDENCY_UNAVAILABLE"})
		return
	}
	defer tx.Rollback()
	if _, err = tx.Exec("UPDATE local_credentials SET password_hash=?,password_reset_required=0,updated_at=? WHERE user_id=?", passwordHash, now, identity.ID); err != nil {
		respond(w, 503, map[string]string{"code": "DEPENDENCY_UNAVAILABLE"})
		return
	}
	if _, err = tx.Exec("UPDATE sessions SET revoked_at=? WHERE user_id=? AND token_hash<>? AND revoked_at IS NULL", now, identity.ID, digest(current.Value)); err != nil {
		respond(w, 503, map[string]string{"code": "DEPENDENCY_UNAVAILABLE"})
		return
	}
	if _, err = tx.Exec("UPDATE sessions SET auth_time=?,reauthenticated_at=? WHERE token_hash=? AND user_id=? AND revoked_at IS NULL", now, now, digest(current.Value), identity.ID); err != nil {
		respond(w, 503, map[string]string{"code": "DEPENDENCY_UNAVAILABLE"})
		return
	}
	if err = tx.Commit(); err != nil {
		respond(w, 503, map[string]string{"code": "DEPENDENCY_UNAVAILABLE"})
		return
	}
	app.audit("atlas_local_password_changed")
	http.Redirect(w, r, app.postLoginPath(identity.ID, "/security"), http.StatusSeeOther)
}

func (app *App) verifyLocalCredentials(userID, password string) bool {
	var passwordHash string
	if app.db.QueryRow("SELECT password_hash FROM local_credentials WHERE user_id=?", userID).Scan(&passwordHash) != nil {
		return false
	}
	return verifyLocalPassword(passwordHash, password)
}

func (app *App) ResetLocalPassword(username string) (string, error) {
	_, usernameKey := normalizeLocalUsername(username)
	if usernameKey == "" {
		return "", errInput
	}
	var userID string
	if err := app.db.QueryRow("SELECT c.user_id FROM local_credentials c JOIN users u ON u.id=c.user_id WHERE c.username_key=? AND u.status='active' AND u.identity_source='atlas_local'", usernameKey).Scan(&userID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", errInput
		}
		return "", err
	}
	temporaryPassword := token()
	passwordHash, err := hashLocalPassword(temporaryPassword)
	if err != nil {
		return "", err
	}
	tx, err := app.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	if _, err = tx.Exec("UPDATE local_credentials SET password_hash=?,password_reset_required=1,updated_at=? WHERE user_id=?", passwordHash, now, userID); err != nil {
		return "", err
	}
	if _, err = tx.Exec("UPDATE sessions SET revoked_at=? WHERE user_id=? AND revoked_at IS NULL", now, userID); err != nil {
		return "", err
	}
	if err = tx.Commit(); err != nil {
		return "", err
	}
	app.audit("atlas_local_password_reset")
	return temporaryPassword, nil
}

func (app *App) passwordResetGate(next http.Handler) http.Handler {
	allowedPaths := map[string]bool{
		"/security":            true,
		"/auth/logout":         true,
		"/auth/local/password": true,
		"/api/v1/session":      true,
		"/api/v1/config":       true,
		"/api/v1/csrf":         true,
		"/health":              true,
		"/robots.txt":          true,
		"/assets/site.css":     true,
		"/assets/core.js":      true,
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if allowedPaths[r.URL.Path] {
			next.ServeHTTP(w, r)
			return
		}
		current, err := r.Cookie("star_atlas_session")
		if err == nil {
			var required int
			err = app.db.QueryRowContext(r.Context(), "SELECT c.password_reset_required FROM sessions s JOIN users u ON u.id=s.user_id JOIN local_credentials c ON c.user_id=u.id WHERE s.token_hash=? AND s.revoked_at IS NULL AND s.expires_at>? AND u.status='active' AND u.identity_source='atlas_local'", digest(current.Value), time.Now().Unix()).Scan(&required)
			if err == nil && required == 1 {
				if r.Method == http.MethodGet || r.Method == http.MethodHead {
					http.Redirect(w, r, "/security?password_reset=1", http.StatusSeeOther)
				} else {
					respond(w, http.StatusForbidden, map[string]string{"code": "PASSWORD_CHANGE_REQUIRED", "message": "请先更改临时密码。"})
				}
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
