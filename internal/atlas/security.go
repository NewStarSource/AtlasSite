package atlas

import "net/http"

func (app *App) renderSecurity(w http.ResponseWriter, r *http.Request, i *Identity, degraded bool) {
	app.renderSecurityMessage(w, r, i, degraded, "")
}

func (app *App) renderSecurityMessage(w http.ResponseWriter, r *http.Request, i *Identity, degraded bool, message string) {
	body := pageHeading("ACCOUNT SECURITY", "安全", "", "") + settingsNav("/security")
	if message != "" {
		body += `<p class="notice" role="status">` + esc(message) + `</p>`
	}
	if i.MustChangePassword || r.URL.Query().Get("password_reset") == "1" {
		body += `<p class="notice" role="status">管理员已重置密码，请立即设置新密码。</p>`
	}
	if degraded {
		body += `<div class="notice" role="status">新星账户服务暂时不可用。既有有效会话可继续普通访问，新的登录和敏感操作暂时不可用。</div>`
	}
	if i.AuthSource == authSourceAtlasLocal {
		body += `<section class="panel"><div class="profile-header"><span class="avatar">我</span><div><h2>` + esc(i.Alias) + `</h2><p class="muted">星图独立账号</p></div></div>` + formStart(r, "/auth/logout") + `<button>退出登录</button></form></section><section class="panel local-auth-panel"><h2>更改密码</h2>` + formStart(r, "/auth/local/password") + `<label for="current-password">当前密码</label><input id="current-password" name="current_password" type="password" autocomplete="current-password" required><label for="new-password">新密码</label><input id="new-password" name="new_password" type="password" minlength="12" maxlength="256" autocomplete="new-password" required><label for="confirm-password">确认新密码</label><input id="confirm-password" name="confirm_password" type="password" minlength="12" maxlength="256" autocomplete="new-password" required><button class="btn btn-primary">保存新密码</button></form></section>`
	} else {
		body += `<section class="panel"><div class="profile-header"><span class="avatar">我</span><div><h2>` + esc(i.Alias) + `</h2><p class="muted">新星账号</p></div></div><a class="btn" href="` + esc(app.config.AccountOrigin) + `/security">账户会话</a>` + formStart(r, "/auth/logout") + `<button>退出登录</button></form></section>`
	}
	body += `<section class="panel"><h2>验证身份</h2><p>导出、注销或撤销会话前需验证身份。</p>` + formStart(r, "/auth/reauthenticate") + `<button class="btn btn-primary">验证身份</button></form></section><section class="panel danger-panel"><h2>撤销全部星图会话</h2><p>所有会话将退出。</p>` + formStart(r, "/auth/revoke-all") + `<button class="btn-danger">撤销全部星图会话</button></form></section>`
	app.renderPage(w, r, "安全", "security", body)
}
func (app *App) renderContinue(w http.ResponseWriter, r *http.Request, target string) {
	app.renderPage(w, r, "验证身份", "security", pageHeading("VERIFY IDENTITY", "继续前往新星账户", "", "")+`<section class="panel"><p></p><a class="btn btn-primary" href="`+esc(target)+`">前往账户验证</a></section>`)
}
