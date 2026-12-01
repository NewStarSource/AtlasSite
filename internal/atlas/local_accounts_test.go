package atlas

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAtlasAccountsAreIndependentAndCanFinishAdminOOBE(t *testing.T) {
	config := Config{
		Mode:                 "test",
		Address:              "127.0.0.1:4200",
		Origin:               "http://127.0.0.1:4200",
		Database:             filepath.Join(t.TempDir(), "atlas.db"),
		AtlasAccountsEnabled: true,
	}
	app, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()

	starAccountID := randomID()
	starUserID := randomID()
	if _, err = app.db.Exec("INSERT INTO users(id,account_id,subject_id,alias,status,status_version,issuer,identity_source) VALUES(?,?,?,?, 'active',1,'star-account','star_account')", starUserID, starAccountID, randomID(), "reader"); err != nil {
		t.Fatal(err)
	}

	loginPage := httptest.NewRecorder()
	app.Handler().ServeHTTP(loginPage, httptest.NewRequest(http.MethodGet, config.Origin+"/login", nil))
	if loginPage.Code != http.StatusOK || !strings.Contains(loginPage.Body.String(), "星图账号") || strings.Contains(loginPage.Body.String(), "新星账号") {
		t.Fatal("login page must only show atlas accounts when atlas_accounts_enabled is true")
	}

	register := url.Values{"username": {"reader"}, "password": {"correct horse battery staple"}}
	registerRequest := httptest.NewRequest(http.MethodPost, config.Origin+"/auth/local/register", strings.NewReader(register.Encode()))
	registerRequest.RemoteAddr = "192.0.2.10:41000"
	registerRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	registered := httptest.NewRecorder()
	app.registerLocalAccount(registered, registerRequest)
	if registered.Code != http.StatusSeeOther || registered.Header().Get("Location") != "/onboarding/profile" {
		t.Fatalf("registration response = %d %q", registered.Code, registered.Header().Get("Location"))
	}
	cookies := registered.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != "star_atlas_session" {
		t.Fatal("registration did not create a StarAtlas session")
	}
	var localUserID, localAccountID, passwordHash string
	if err = app.db.QueryRow("SELECT u.id,u.account_id,c.password_hash FROM users u JOIN local_credentials c ON c.user_id=u.id WHERE c.username_key='reader'").Scan(&localUserID, &localAccountID, &passwordHash); err != nil {
		t.Fatal(err)
	}
	if localUserID == starUserID || localAccountID == starAccountID {
		t.Fatal("the local registration linked or reused the StarAccount identity")
	}
	if passwordHash == "correct horse battery staple" || !verifyLocalPassword(passwordHash, "correct horse battery staple") {
		t.Fatal("local password was not stored as a verifiable hash")
	}
	identityRequest := httptest.NewRequest(http.MethodGet, config.Origin+"/", nil)
	identityRequest.AddCookie(cookies[0])
	identity, degraded, err := app.currentIdentity(identityRequest)
	if err != nil || degraded || identity == nil || identity.ID != localUserID || identity.AuthSource != authSourceAtlasLocal {
		t.Fatalf("local session identity = %#v, degraded=%v, err=%v", identity, degraded, err)
	}

	login := url.Values{"username": {"reader"}, "password": {"correct horse battery staple"}}
	loginRequest := httptest.NewRequest(http.MethodPost, config.Origin+"/auth/local/login", strings.NewReader(login.Encode()))
	loginRequest.RemoteAddr = "192.0.2.10:41000"
	loginRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	loggedIn := httptest.NewRecorder()
	app.loginLocalAccount(loggedIn, loginRequest)
	if loggedIn.Code != http.StatusSeeOther {
		t.Fatalf("local login response = %d", loggedIn.Code)
	}

	if err = app.BootstrapAdmin(localUserID); err != nil {
		t.Fatal(err)
	}
	setupRequest := httptest.NewRequest(http.MethodGet, config.Origin+"/onboarding/accounts", nil)
	setupRequest.AddCookie(cookies[0])
	setupPage := httptest.NewRecorder()
	app.Handler().ServeHTTP(setupPage, setupRequest)
	if setupPage.Code != http.StatusOK || !strings.Contains(setupPage.Body.String(), "启用星图独立账户与注册") {
		t.Fatal("an administrator should be able to complete account OOBE")
	}
	setupForm := url.Values{"atlas_accounts_enabled": {"true"}}
	setupPost := httptest.NewRequest(http.MethodPost, config.Origin+"/api/v1/onboarding/accounts", strings.NewReader(setupForm.Encode()))
	setupPost.AddCookie(cookies[0])
	setupPost.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	setupResult := httptest.NewRecorder()
	app.saveOnboardingAccounts(setupResult, setupPost)
	if setupResult.Code != http.StatusSeeOther {
		t.Fatalf("setup save response = %d", setupResult.Code)
	}
	enabled, err := app.localAccountsEnabled()
	if err != nil || !enabled {
		t.Fatalf("local account setting enabled=%v err=%v", enabled, err)
	}
	complete, err := app.accountSetupComplete()
	if err != nil || !complete {
		t.Fatalf("account OOBE complete=%v err=%v", complete, err)
	}

	reauth := url.Values{"password": {"correct horse battery staple"}}
	reauthRequest := httptest.NewRequest(http.MethodPost, config.Origin+"/auth/local/reauthenticate", strings.NewReader(reauth.Encode()))
	reauthRequest.RemoteAddr = "192.0.2.10:41000"
	reauthRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reauthRequest.AddCookie(cookies[0])
	reauthenticated := httptest.NewRecorder()
	app.reauthenticateLocalAccount(reauthenticated, reauthRequest)
	if reauthenticated.Code != http.StatusSeeOther {
		t.Fatalf("local reauthentication response = %d", reauthenticated.Code)
	}
	var reauthenticatedAt int64
	if err = app.db.QueryRow("SELECT reauthenticated_at FROM sessions WHERE token_hash=?", digest(cookies[0].Value)).Scan(&reauthenticatedAt); err != nil || reauthenticatedAt == 0 {
		t.Fatal("local password reauthentication was not recorded")
	}

	newPassword := "a new secure password"
	change := url.Values{"current_password": {"correct horse battery staple"}, "new_password": {newPassword}, "confirm_password": {newPassword}}
	changeRequest := httptest.NewRequest(http.MethodPost, config.Origin+"/auth/local/password", strings.NewReader(change.Encode()))
	changeRequest.RemoteAddr = "192.0.2.10:41000"
	changeRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	changeRequest.AddCookie(cookies[0])
	changed := httptest.NewRecorder()
	app.changeLocalPassword(changed, changeRequest)
	if changed.Code != http.StatusSeeOther || !app.verifyLocalCredentials(localUserID, newPassword) || app.verifyLocalCredentials(localUserID, "correct horse battery staple") {
		t.Fatal("local password change did not replace the credential")
	}

	repeatedSetup := url.Values{"atlas_accounts_enabled": {"false"}}
	repeatedSetupRequest := httptest.NewRequest(http.MethodPost, config.Origin+"/api/v1/onboarding/accounts", strings.NewReader(repeatedSetup.Encode()))
	repeatedSetupRequest.AddCookie(cookies[0])
	repeatedSetupRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	repeatedSetupResult := httptest.NewRecorder()
	app.saveOnboardingAccounts(repeatedSetupResult, repeatedSetupRequest)
	if repeatedSetupResult.Code != http.StatusConflict {
		t.Fatal("completed account OOBE must not be rewritten")
	}
	temporaryPassword, err := app.ResetLocalPassword("reader")
	if err != nil || len(temporaryPassword) < 32 || !app.verifyLocalCredentials(localUserID, temporaryPassword) {
		t.Fatal("operator password reset did not create a temporary credential")
	}
	identity, _, err = app.currentIdentity(identityRequest)
	if err != nil || identity != nil {
		t.Fatal("operator password reset did not revoke the prior session")
	}
	resetLogin := url.Values{"username": {"reader"}, "password": {temporaryPassword}}
	resetLoginRequest := httptest.NewRequest(http.MethodPost, config.Origin+"/auth/local/login", strings.NewReader(resetLogin.Encode()))
	resetLoginRequest.RemoteAddr = "192.0.2.10:41000"
	resetLoginRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resetLoginResult := httptest.NewRecorder()
	app.loginLocalAccount(resetLoginResult, resetLoginRequest)
	if resetLoginResult.Code != http.StatusSeeOther || resetLoginResult.Header().Get("Location") != "/security?password_reset=1" {
		t.Fatal("temporary password login must require a password change")
	}
	resetCookies := resetLoginResult.Result().Cookies()
	if len(resetCookies) != 1 {
		t.Fatal("temporary password login did not create a session")
	}
	blockedRequest := httptest.NewRequest(http.MethodGet, config.Origin+"/my", nil)
	blockedRequest.AddCookie(resetCookies[0])
	blocked := httptest.NewRecorder()
	app.Handler().ServeHTTP(blocked, blockedRequest)
	if blocked.Code != http.StatusSeeOther || blocked.Header().Get("Location") != "/security?password_reset=1" {
		t.Fatal("temporary password session was allowed past the security page")
	}
	resetPageRequest := httptest.NewRequest(http.MethodGet, config.Origin+"/security?password_reset=1", nil)
	resetPageRequest.AddCookie(resetCookies[0])
	resetPage := httptest.NewRecorder()
	app.Handler().ServeHTTP(resetPage, resetPageRequest)
	if resetPage.Code != http.StatusOK || !strings.Contains(resetPage.Body.String(), "管理员已重置密码") {
		t.Fatal("temporary password notice missing from security page")
	}
	newPasswordAfterReset := "another secure password"
	finishReset := url.Values{"current_password": {temporaryPassword}, "new_password": {newPasswordAfterReset}, "confirm_password": {newPasswordAfterReset}}
	finishResetRequest := httptest.NewRequest(http.MethodPost, config.Origin+"/auth/local/password", strings.NewReader(finishReset.Encode()))
	finishResetRequest.RemoteAddr = "192.0.2.10:41000"
	finishResetRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	finishResetRequest.AddCookie(resetCookies[0])
	finishResetResult := httptest.NewRecorder()
	app.changeLocalPassword(finishResetResult, finishResetRequest)
	if finishResetResult.Code != http.StatusSeeOther || !app.verifyLocalCredentials(localUserID, newPasswordAfterReset) {
		t.Fatal("temporary password was not replaceable")
	}
	allowedRequest := httptest.NewRequest(http.MethodGet, config.Origin+"/my", nil)
	allowedRequest.AddCookie(resetCookies[0])
	allowed := httptest.NewRecorder()
	app.Handler().ServeHTTP(allowed, allowedRequest)
	if allowed.Code != http.StatusOK {
		t.Fatal("password change did not restore the local account session")
	}
}

func TestAtlasAccountUsernameAndPasswordValidation(t *testing.T) {
	for _, username := range []string{"abc", "reader_2", "a.test-user"} {
		if normalized, key := normalizeLocalUsername(username); normalized == "" || key == "" {
			t.Fatalf("valid username rejected: %q", username)
		}
	}
	for _, username := range []string{"ab", "-reader", "reader name", "用户abc", "reader/2"} {
		if normalized, _ := normalizeLocalUsername(username); normalized != "" {
			t.Fatalf("invalid username accepted: %q", username)
		}
	}
	if !validLocalPassword("long enough password") || validLocalPassword("short") {
		t.Fatal("local password length rules failed")
	}
	passwordHash, err := hashLocalPassword("long enough password")
	if err != nil || !verifyLocalPassword(passwordHash, "long enough password") || verifyLocalPassword(passwordHash, "another password") {
		t.Fatal("local password hash verification failed")
	}
}

func TestLocalAccountDeactivationAndRecoveryUseOnlyAtlasIdentity(t *testing.T) {
	config := Config{Mode: "test", Address: "127.0.0.1:4200", Origin: "http://127.0.0.1:4200", Database: filepath.Join(t.TempDir(), "atlas.db"), AtlasAccountsEnabled: true}
	app, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()

	password := "long enough password"
	register := url.Values{"username": {"returning"}, "password": {password}}
	registerRequest := httptest.NewRequest(http.MethodPost, config.Origin+"/auth/local/register", strings.NewReader(register.Encode()))
	registerRequest.RemoteAddr = "192.0.2.20:42000"
	registerRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	registered := httptest.NewRecorder()
	app.registerLocalAccount(registered, registerRequest)
	if registered.Code != http.StatusSeeOther {
		t.Fatalf("registration response = %d", registered.Code)
	}
	cookies := registered.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatal("registration did not create a local session")
	}
	var userID string
	if err = app.db.QueryRow("SELECT user_id FROM local_credentials WHERE username_key='returning'").Scan(&userID); err != nil {
		t.Fatal(err)
	}

	reauthForm := url.Values{"password": {password}}
	reauthRequest := httptest.NewRequest(http.MethodPost, config.Origin+"/auth/local/reauthenticate", strings.NewReader(reauthForm.Encode()))
	reauthRequest.RemoteAddr = "192.0.2.20:42000"
	reauthRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reauthRequest.AddCookie(cookies[0])
	reauthResponse := httptest.NewRecorder()
	app.reauthenticateLocalAccount(reauthResponse, reauthRequest)
	if reauthResponse.Code != http.StatusSeeOther {
		t.Fatalf("reauthentication response = %d", reauthResponse.Code)
	}

	deactivateForm := url.Values{"confirm": {"deactivate"}, "retain_content": {"1"}}
	deactivateRequest := httptest.NewRequest(http.MethodPost, config.Origin+"/api/v1/me/deactivate", strings.NewReader(deactivateForm.Encode()))
	deactivateRequest.RemoteAddr = "192.0.2.20:42000"
	deactivateRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	deactivateRequest.AddCookie(cookies[0])
	deactivated := httptest.NewRecorder()
	app.deactivateAtlas(deactivated, deactivateRequest)
	if deactivated.Code != http.StatusSeeOther || deactivated.Header().Get("Location") != "/recover?provider=atlas" {
		t.Fatalf("local deactivation response = %d %q", deactivated.Code, deactivated.Header().Get("Location"))
	}
	var status string
	var deactivatedAt sql.NullInt64
	if err = app.db.QueryRow("SELECT u.status,c.deactivated_at FROM users u JOIN local_credentials c ON c.user_id=u.id WHERE u.id=?", userID).Scan(&status, &deactivatedAt); err != nil || status != "deactivated" || !deactivatedAt.Valid {
		t.Fatalf("local account deactivation state = %q %v %v", status, deactivatedAt, err)
	}

	recoveryForm := url.Values{"username": {"returning"}, "password": {password}}
	recoveryRequest := httptest.NewRequest(http.MethodPost, config.Origin+"/auth/local/recover", strings.NewReader(recoveryForm.Encode()))
	recoveryRequest.RemoteAddr = "192.0.2.20:42000"
	recoveryRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recovered := httptest.NewRecorder()
	app.recoverLocalAccount(recovered, recoveryRequest)
	if recovered.Code != http.StatusSeeOther {
		t.Fatalf("local recovery response = %d", recovered.Code)
	}
	var recoveredCookie *http.Cookie
	for _, cookie := range recovered.Result().Cookies() {
		if cookie.Name == "star_atlas_session" {
			recoveredCookie = cookie
		}
	}
	if recoveredCookie == nil {
		t.Fatal("recovery did not create a new local session")
	}
	identityRequest := httptest.NewRequest(http.MethodGet, config.Origin+"/", nil)
	identityRequest.AddCookie(recoveredCookie)
	identity, degraded, err := app.currentIdentity(identityRequest)
	if err != nil || degraded || identity == nil || identity.ID != userID || identity.AuthSource != authSourceAtlasLocal {
		t.Fatalf("recovered identity = %#v, degraded=%v, err=%v", identity, degraded, err)
	}
}

func TestLocalAccountRecoveryExpiresAfterThirtyDays(t *testing.T) {
	config := Config{Mode: "test", Address: "127.0.0.1:4200", Origin: "http://127.0.0.1:4200", Database: filepath.Join(t.TempDir(), "atlas.db")}
	app, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	passwordHash, err := hashLocalPassword("long enough password")
	if err != nil {
		t.Fatal(err)
	}
	userID := randomID()
	if _, err = app.db.Exec("INSERT INTO users(id,account_id,subject_id,alias,status,status_version,issuer,identity_source) VALUES(?,?,?,'stale','deactivated',1,'atlas-local','atlas_local')", userID, randomID(), randomID()); err != nil {
		t.Fatal(err)
	}
	cutoff := time.Now().Add(-localRecoveryWindow - time.Second).Unix()
	if _, err = app.db.Exec("INSERT INTO local_credentials(user_id,username,username_key,password_hash,deactivated_at,created_at,updated_at) VALUES(?,?,?,?,?,?,?)", userID, "stale", "stale", passwordHash, cutoff, cutoff, cutoff); err != nil {
		t.Fatal(err)
	}
	form := url.Values{"username": {"stale"}, "password": {"long enough password"}}
	request := httptest.NewRequest(http.MethodPost, config.Origin+"/auth/local/recover", strings.NewReader(form.Encode()))
	request.RemoteAddr = "192.0.2.30:43000"
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	app.recoverLocalAccount(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("expired local recovery response = %d", response.Code)
	}
	var status string
	if err = app.db.QueryRow("SELECT status FROM users WHERE id=?", userID).Scan(&status); err != nil || status != "deactivated" {
		t.Fatal("expired recovery reactivated the account", status, err)
	}
}

func TestProductionConfigSupportsAtlasAccountsWithoutOIDC(t *testing.T) {
	config := Config{
		Mode:                 "production",
		Address:              "127.0.0.1:4200",
		Origin:               "https://atlas.example",
		TrustedProxies:       []string{"127.0.0.1/32"},
		Database:             filepath.Join(t.TempDir(), "atlas.db"),
		CSRFKeyFile:          filepath.Join(t.TempDir(), "csrf.key"),
		AtlasAccountsEnabled: true,
	}
	if err := config.Validate(); err != nil {
		t.Fatalf("local-account-only production config rejected: %v", err)
	}
}

func TestResetAccountOOBE(t *testing.T) {
	config := Config{
		Mode:                 "test",
		Address:              "127.0.0.1:4200",
		Origin:               "http://127.0.0.1:4200",
		Database:             filepath.Join(t.TempDir(), "atlas.db"),
		AtlasAccountsEnabled: true,
	}
	app, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()

	adminID := randomID()
	if _, err = app.db.Exec("INSERT INTO users(id,account_id,subject_id,alias,status,status_version,issuer,identity_source) VALUES(?,?,?,?, 'active',1,'atlas-local','atlas_local')", adminID, randomID(), randomID(), "admin"); err != nil {
		t.Fatal(err)
	}
	if err = app.BootstrapAdmin(adminID); err != nil {
		t.Fatal(err)
	}

	// Complete OOBE first
	if _, err = app.db.Exec("UPDATE app_settings SET value='true' WHERE key='accounts_oobe_complete'"); err != nil {
		t.Fatal(err)
	}
	complete, err := app.accountSetupComplete()
	if err != nil || !complete {
		t.Fatalf("OOBE should be complete: complete=%v err=%v", complete, err)
	}

	// Reset OOBE
	resetForm := url.Values{"confirm": {"reset-account-oobe"}}
	resetRequest := httptest.NewRequest(http.MethodPost, config.Origin+"/admin/reset-account-oobe", strings.NewReader(resetForm.Encode()))
	resetRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resetRequest.RemoteAddr = "192.0.2.50:45000"

	// Create session for admin
	session := token()
	sessionExpiry := time.Now().Add(24 * time.Hour).Unix()
	if _, err = app.db.Exec("INSERT INTO sessions(id,token_hash,user_id,account_session_id,created_at,expires_at,auth_time,reauthenticated_at) VALUES(?,?,?,'',?,?,?,?)",
		randomID(), digest(session), adminID, time.Now().Unix(), sessionExpiry, time.Now().Unix(), time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	resetRequest.AddCookie(&http.Cookie{Name: "star_atlas_session", Value: session})

	resetResult := httptest.NewRecorder()
	app.resetAccountSetupOOBE(resetResult, resetRequest)

	if resetResult.Code != http.StatusSeeOther || resetResult.Header().Get("Location") != "/onboarding/accounts" {
		t.Fatalf("reset OOBE response = %d %q", resetResult.Code, resetResult.Header().Get("Location"))
	}

	complete, err = app.accountSetupComplete()
	if err != nil || complete {
		t.Fatalf("OOBE should be reset: complete=%v err=%v", complete, err)
	}
}
