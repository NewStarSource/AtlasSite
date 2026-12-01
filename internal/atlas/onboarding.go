package atlas

import (
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
)

func (app *App) onboardingRoutes(router chi.Router) {
	router.Get("/onboarding/accounts", app.onboardingAccountsPage)
	router.Post("/api/v1/onboarding/accounts", app.saveOnboardingAccounts)
	router.Get("/onboarding/profile", app.onboardingProfilePage)
	router.Post("/api/v1/onboarding/profile", app.saveOnboardingProfile)
	router.Get("/onboarding/space", app.onboardingSpacePage)
	router.Post("/api/v1/onboarding/space", app.saveOnboardingSpace)
}

func (app *App) onboardingState(userID string) (int, int, bool, error) {
	var profileCompleted, completed, keepOriginal int
	err := app.db.QueryRow("SELECT onboarding_profile_completed,onboarding_completed,keep_original_images FROM user_settings WHERE user_id=?", userID).Scan(&profileCompleted, &completed, &keepOriginal)
	return profileCompleted, completed, keepOriginal == 1, err
}

func (app *App) onboardingAccountsPage(w http.ResponseWriter, r *http.Request) {
	i := app.requireIdentity(w, r, false)
	if i == nil {
		return
	}

	// Check if user is admin
	role, err := managementAccess(app.db, i.ID)
	if err != nil {
		fail(w, err)
		return
	}

	// Only admin sees account setup on first login
	complete, err := app.accountSetupComplete()
	if err != nil {
		fail(w, err)
		return
	}

	if role != "admin" || complete {
		// Non-admins or already completed: skip to profile
		http.Redirect(w, r, "/onboarding/profile", http.StatusSeeOther)
		return
	}

	enabled, err := app.localAccountsEnabled()
	if err != nil {
		fail(w, err)
		return
	}

	checked := ""
	if enabled {
		checked = " checked"
	}

	body := `<section class="onboarding-step"><progress max="3" value="1" aria-label="首次使用进度"></progress><div class="onboarding-illustration">` + accountOrbitSVG() + `</div><h1>账户系统</h1><p>新星账号与星图账号分别管理，身份彼此独立。</p>` + formStart(r, "/api/v1/onboarding/accounts") + `<label class="check-row"><input type="checkbox" name="atlas_accounts_enabled" value="true"` + checked + `><span>启用星图独立账户与注册</span></label><button class="btn btn-primary">继续</button></form></section>`
	app.renderPage(w, r, "首次使用", "onboarding", body)
}

func (app *App) saveOnboardingAccounts(w http.ResponseWriter, r *http.Request) {
	i := app.requireIdentity(w, r, false)
	if i == nil {
		return
	}

	role, err := managementAccess(app.db, i.ID)
	if err != nil || role != "admin" {
		respond(w, 403, map[string]string{"code": "FORBIDDEN"})
		return
	}

	if r.ParseForm() != nil {
		respond(w, 400, map[string]string{"code": "INPUT_INVALID"})
		return
	}

	value := "false"
	if r.FormValue("atlas_accounts_enabled") == "true" {
		value = "true"
	}

	tx, err := app.db.BeginTx(r.Context(), nil)
	if err != nil {
		fail(w, err)
		return
	}
	defer tx.Rollback()

	var complete string
	if err = tx.QueryRow("SELECT value FROM app_settings WHERE key='accounts_oobe_complete'").Scan(&complete); err != nil {
		fail(w, err)
		return
	}

	if complete == "true" {
		respond(w, 409, map[string]string{"code": "SETUP_ALREADY_COMPLETE"})
		return
	}

	if _, err = tx.Exec("UPDATE app_settings SET value=?,updated_at=? WHERE key='atlas_accounts_enabled'", value, time.Now().Unix()); err != nil {
		fail(w, err)
		return
	}

	if _, err = tx.Exec("UPDATE app_settings SET value='true',updated_at=? WHERE key='accounts_oobe_complete'", time.Now().Unix()); err != nil {
		fail(w, err)
		return
	}

	if err = tx.Commit(); err != nil {
		fail(w, err)
		return
	}

	app.audit("atlas_accounts_oobe_completed")
	http.Redirect(w, r, "/onboarding/profile", http.StatusSeeOther)
}

func (app *App) onboardingProfilePage(w http.ResponseWriter, r *http.Request) {
	i := app.requireIdentity(w, r, false)
	if i == nil {
		return
	}
	profileCompleted, completed, _, err := app.onboardingState(i.ID)
	if err != nil {
		fail(w, err)
		return
	}
	if completed == 1 {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if profileCompleted == 1 {
		http.Redirect(w, r, "/onboarding/space", http.StatusSeeOther)
		return
	}
	body := `<section class="onboarding-step"><progress max="3" value="2" aria-label="首次使用进度"></progress><div class="onboarding-illustration">` + profileOrbitSVG() + `</div><h1>设置你的星图昵称</h1>` + formStart(r, "/api/v1/onboarding/profile") + `<label for="onboarding-alias">昵称</label><input id="onboarding-alias" name="alias" value="` + esc(i.Alias) + `" maxlength="40" required autocomplete="nickname"><button class="btn btn-primary">继续</button></form></section>`
	app.renderPage(w, r, "首次使用", "onboarding", body)
}

func (app *App) saveOnboardingProfile(w http.ResponseWriter, r *http.Request) {
	i := app.requireIdentity(w, r, false)
	if i == nil {
		return
	}
	if r.ParseForm() != nil {
		fail(w, errInput)
		return
	}
	alias := strings.TrimSpace(r.FormValue("alias"))
	if !validOnboardingAlias(alias) {
		fail(w, errInput)
		return
	}
	tx, err := app.db.BeginTx(r.Context(), nil)
	if err != nil {
		fail(w, err)
		return
	}
	defer tx.Rollback()
	result, err := tx.Exec("UPDATE users SET alias=? WHERE id=? AND status='active'", alias, i.ID)
	if err != nil {
		fail(w, err)
		return
	}
	changed, _ := result.RowsAffected()
	if changed != 1 {
		fail(w, errForbidden)
		return
	}
	if _, err = tx.Exec("UPDATE user_settings SET onboarding_profile_completed=1,profile_alias_customized=1 WHERE user_id=?", i.ID); err != nil {
		fail(w, err)
		return
	}
	if err = tx.Commit(); err != nil {
		fail(w, err)
		return
	}
	http.Redirect(w, r, "/onboarding/space", http.StatusSeeOther)
}

func validOnboardingAlias(value string) bool {
	length := utf8.RuneCountInString(value)
	if length < 1 || length > 40 {
		return false
	}
	for _, character := range value {
		if unicode.IsControl(character) {
			return false
		}
	}
	return true
}

func (app *App) onboardingSpacePage(w http.ResponseWriter, r *http.Request) {
	i := app.requireIdentity(w, r, false)
	if i == nil {
		return
	}
	profileCompleted, completed, keepOriginal, err := app.onboardingState(i.ID)
	if err != nil {
		fail(w, err)
		return
	}
	if completed == 1 {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if profileCompleted != 1 {
		http.Redirect(w, r, "/onboarding/profile", http.StatusSeeOther)
		return
	}
	usage, err := app.getSpaceUsage(i.ID)
	if err != nil {
		fail(w, err)
		return
	}
	checked := ""
	if keepOriginal {
		checked = ` checked`
	}
	body := `<section class="onboarding-step"><progress max="3" value="3" aria-label="首次使用进度"></progress><div class="onboarding-illustration">` + spaceOrbitSVG() + `</div><h1>个人空间</h1><div class="onboarding-quota"><strong>1 GB</strong><span>` + formatBytes(usage.UsedBytes) + ` 已使用</span></div><p>图片默认压缩为 WebP，压缩图不计入配额。</p>` + formStart(r, "/api/v1/onboarding/space") + `<label class="check-row"><input type="checkbox" name="keep_original_images" value="1"` + checked + `><span>默认保留原图并计入配额</span></label><button class="btn btn-primary">进入星图</button></form></section>`
	app.renderPage(w, r, "个人空间", "onboarding", body)
}

func (app *App) saveOnboardingSpace(w http.ResponseWriter, r *http.Request) {
	i := app.requireIdentity(w, r, false)
	if i == nil {
		return
	}
	if r.ParseForm() != nil {
		fail(w, errInput)
		return
	}
	profileCompleted, completed, _, err := app.onboardingState(i.ID)
	if err != nil {
		fail(w, err)
		return
	}
	if completed == 1 {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if profileCompleted != 1 {
		http.Redirect(w, r, "/onboarding/profile", http.StatusSeeOther)
		return
	}
	keepOriginal := 0
	if r.FormValue("keep_original_images") == "1" {
		keepOriginal = 1
	}
	if _, err = app.db.Exec("UPDATE user_settings SET keep_original_images=?,onboarding_completed=1 WHERE user_id=?", keepOriginal, i.ID); err != nil {
		fail(w, err)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func profileOrbitSVG() string {
	return `<svg viewBox="0 0 280 180" role="img" aria-label="星图个人资料插画"><rect x="42" y="24" width="196" height="132" rx="12" fill="#f4f4f4" stroke="#d7d9df"/><circle cx="98" cy="82" r="27" fill="#dce9ff" stroke="#1a4be0" stroke-width="2"/><path d="M53 137c5-22 22-34 45-34s40 12 45 34" fill="#b7c9e7" stroke="#1a4be0" stroke-width="2"/><path d="M176 62h40M176 82h30M176 102h36" stroke="#767b85" stroke-width="4" stroke-linecap="round"/><circle cx="217" cy="132" r="5" fill="#d36b4f"/><path d="M217 119v-10M204 132h-10" stroke="#1a4be0" stroke-width="2" stroke-linecap="round"/></svg>`
}

func spaceOrbitSVG() string {
	return `<svg viewBox="0 0 280 180" role="img" aria-label="WebP 图片与个人空间插画"><rect x="28" y="35" width="100" height="82" rx="8" fill="#eef3fb" stroke="#9aa7ba" stroke-width="2"/><circle cx="54" cy="58" r="8" fill="#d36b4f"/><path d="m34 104 27-27 19 17 15-13 28 25" fill="none" stroke="#1a4be0" stroke-width="3" stroke-linejoin="round"/><path d="M141 76h37m-10-10 10 10-10 10" fill="none" stroke="#1f8a4c" stroke-width="3" stroke-linecap="round" stroke-linejoin="round"/><rect x="191" y="45" width="60" height="63" rx="8" fill="#e6f4eb" stroke="#1f8a4c" stroke-width="2"/><path d="M204 68h34M204 81h26M204 94h30" stroke="#1f8a4c" stroke-width="3" stroke-linecap="round"/><rect x="54" y="137" width="172" height="8" rx="4" fill="#e4e5e9"/><rect x="54" y="137" width="55" height="8" rx="4" fill="#1a4be0"/></svg>`
}
