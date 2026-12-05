package atlas

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"html/template"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
)

//go:embed site.css
var siteCSS string

//go:embed core.js
var coreJS string

func pageHeading(_ string, title string, _ string, actions string) string {
	return `<header class="page-heading"><h1>` + esc(title) + `</h1><div class="action-row">` + actions + `</div></header>`
}

func emptyState(title, _ string, target, label string) string {
	return `<div class="empty-state"><h2>` + esc(title) + `</h2><a class="btn btn-secondary" href="` + esc(target) + `">` + esc(label) + `</a></div>`
}

// emptyStateMessage is the quieter empty state used inside reading surfaces:
// an icon and one line of copy, without a competing call to action.
func emptyStateMessage(icon, title, description string) string {
	return `<div class="empty-state"><span class="empty-state-icon" aria-hidden="true">` + uiIcon(icon) + `</span><h2>` + esc(title) + `</h2><p>` + esc(description) + `</p></div>`
}

func avatarInitial(name string) string {
	for _, character := range strings.TrimSpace(name) {
		return string(character)
	}
	return ""
}

// The hidden value always expresses the next desired state, including without JavaScript.
func stateForm(r *http.Request, action, name string, active bool, offLabel, onLabel, icon, class string) string {
	label := offLabel
	if active {
		label = onLabel
	}
	content := `<span data-action-label>` + esc(label) + `</span>`
	if icon != "" {
		content = icon
	}
	return strings.Replace(formStart(r, action), `<form `, `<form class="state-form" data-state-form data-state-name="`+esc(name)+`" `, 1) + field(name, strconv.FormatBool(!active)) + `<button type="submit" class="` + esc(class) + `" data-label-off="` + esc(offLabel) + `" data-label-on="` + esc(onLabel) + `" aria-pressed="` + strconv.FormatBool(active) + `" aria-label="` + esc(label) + `" title="` + esc(label) + `">` + content + `</button><span class="state-feedback" role="status" data-state-status></span></form>`
}

func settingsNav(path string) string {
	links := [][2]string{{"/my", "我的"}, {"/settings", "隐私"}, {"/settings/blocks", "屏蔽"}, {"/my/export", "导出"}, {"/security", "安全"}, {"/settings/account", "注销与恢复"}}
	body := `<nav class="settings-tabs" aria-label="个人设置">`
	for _, link := range links {
		class := ""
		if path == link[0] {
			class = ` class="active" aria-current="page"`
		}
		body += `<a href="` + link[0] + `"` + class + `>` + link[1] + `</a>`
	}
	return body + `</nav>`
}

func (app *App) uiRoutes(router *chi.Mux) {
	router.Get("/assets/site.css", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		w.Write([]byte(siteCSS))
	})
	for _, path := range []string{"announcements", "guide", "collections", "about"} {
		router.Get("/c/{slug}/"+path, app.communityPage)
	}
	router.Get("/my", app.myPage)
	router.Post("/new", app.editorPage)
	router.Get("/settings/blocks", app.settingsPage)
	router.Get("/settings/account", app.settingsPage)
}

func caseLabel(value string) string {
	labels := map[string]string{"report": "内容举报", "emergency": "紧急请求", "appeal": "处理申诉", "received": "已受理", "waiting_independent_review": "等待独立复核", "closed": "已结案", "dismissed": "不予限制", "restricted": "内容已限制", "released": "已解除对应限制", "needs-independent-review": "等待独立复核"}
	if label, ok := labels[value]; ok {
		return label
	}
	return value
}

func (app *App) helpPage(w http.ResponseWriter, r *http.Request) {
	body := pageHeading("", "帮助", "", `<a href="/my/cases">我的请求</a>`)
	body += `<div class="link-list"><a href="/help/report">举报内容 <span>→</span></a><a href="/help/emergency">紧急请求 <span>→</span></a><a href="/my/cases">举报与申诉 <span>→</span></a><a href="/my/export">导出数据 <span>→</span></a><a href="/settings/account">注销与恢复 <span>→</span></a></div><details class="panel"><summary>使用与权利说明</summary><p>发布自有文字与图片，并选择许可。私人草稿和未发布图片仅自己可见。</p><p>删除后，原内容及其下游停止展示；受限正文通常保留 30 天，争议材料按案件期限冻结。普通备份最多 12 个月，恢复前重放删除清单。</p><p>紧急请求 24 小时内响应，普通举报和申诉 168 小时内初步处理。处理时间以实际支持公告为准；利益冲突申诉等待独立复核。</p></details>`
	if app.config.SupportURL != "" {
		body += `<p><a href="` + esc(app.config.SupportURL) + `" rel="noopener noreferrer">联系支持</a></p>`
	}
	app.renderPage(w, r, "帮助", "help", body)
}

func (app *App) myPage(w http.ResponseWriter, r *http.Request) {
	i := app.requireIdentity(w, r, false)
	if i == nil {
		return
	}
	posts, err := app.listPostsByAuthor(i.ID, 8)
	if err != nil {
		fail(w, err)
		return
	}
	usage, err := app.getSpaceUsage(i.ID)
	if err != nil {
		fail(w, err)
		return
	}
	editProfile := app.config.AccountOrigin + "/profile"
	if i.AuthSource == authSourceAtlasLocal {
		editProfile = "/settings/profile"
	}
	body := `<header class="profile-header"><span class="avatar">` + esc(avatarInitial(i.Alias)) + `</span><div><h1>` + esc(i.Alias) + `</h1><a href="/u/` + pathID(i.ID) + `">公开主页</a></div><a class="btn btn-secondary" href="` + esc(editProfile) + `">编辑资料</a></header><div class="quick-links">`
	for _, link := range [][3]string{
		{"/my/drafts", "草稿", "SELECT count(*) FROM drafts WHERE author_id=? AND updated_at>unixepoch()-2592000"},
		{"/my/bookmarks", "收藏", "SELECT count(*) FROM post_bookmarks WHERE identity_id=?"},
		{"/my/subscriptions", "订阅", "SELECT count(*) FROM subscriptions WHERE user_id=?"},
		{"/my/community-tools", "社群协作", "SELECT count(*)" + liveToolGrantSQL + " AND g.user_id=? AND g.state IN ('pending','accepted')"},
		{"/my/cases", "举报与申诉", "SELECT count(*) FROM cases WHERE user_id=?"}} {
		var count int
		if err := app.db.QueryRow(link[2], i.ID).Scan(&count); err != nil {
			fail(w, err)
			return
		}
		body += `<a class="link-card" href="` + link[0] + `"><strong>` + link[1] + `</strong><span class="card-number">` + strconv.Itoa(count) + `</span></a>`
	}
	body += `</div><nav class="settings-tabs"><a href="/settings">设置</a><a href="/security">安全</a><a href="/my/export">导出</a></nav><div class="section-heading"><h2>我的内容</h2><a href="/new">发布</a></div><div class="feed">` + app.postCards(posts, i.ID, r) + `</div>`
	spaceSummary := `<section class="space-summary"><div><strong>星图空间占用</strong><span>` + strconv.Itoa(usage.Percent) + `% · ` + formatBytes(usage.UsedBytes) + ` / 1 GB</span></div><progress max="100" value="` + strconv.Itoa(min(usage.Percent, 100)) + `" aria-label="星图空间使用率"></progress><a href="/account">星图账户</a></section>`
	body = strings.Replace(body, `</header>`, `</header>`+spaceSummary, 1)
	app.renderPage(w, r, "我的", "my", body)
}

type browserErrorWriter struct {
	http.ResponseWriter
	status   int
	body     bytes.Buffer
	captured bool
}

func (w *browserErrorWriter) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	w.status = status
	w.captured = status >= 400 && strings.Contains(w.Header().Get("Content-Type"), "application/json")
	if !w.captured {
		w.ResponseWriter.WriteHeader(status)
	}
}
func (w *browserErrorWriter) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(200)
	}
	if w.captured {
		return w.body.Write(data)
	}
	return w.ResponseWriter.Write(data)
}

// HTML navigations get actionable pages; API clients keep their status and JSON contract.
func (app *App) browserErrors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Accept"), "text/html") || strings.HasPrefix(r.URL.Path, "/media/") || strings.HasPrefix(r.URL.Path, "/assets/") {
			next.ServeHTTP(w, r)
			return
		}
		capture := &browserErrorWriter{ResponseWriter: w}
		next.ServeHTTP(capture, r)
		if !capture.captured {
			return
		}
		var data struct{ Code, Message string }
		_ = json.Unmarshal(capture.body.Bytes(), &data)
		title, message := "服务暂时不可用", "请稍后重试。"
		switch capture.status {
		case 400:
			title, message = "请检查提交的信息", "内容可能超过长度限制，或有必填项未完成。请返回检查后再提交。"
		case 401:
			title, message = "请先登录", "登录星图后，即可继续使用个人内容与账户功能。"
		case 403:
			title, message = "没有访问权限", "请检查身份或重新登录。"
		case 404:
			title, message = "页面未找到", "页面不存在，或内容已不可见。"
		case 409:
			title, message = "内容已在另一处更新", "为避免覆盖新内容，请保留当前文字，重新打开编辑页后再修改。"
		case 429:
			title, message = "操作稍频繁", "请稍等一会儿再试，当前已保存的内容不会受影响。"
		}
		switch data.Code {
		case "COINS_INSUFFICIENT":
			title, message = "星币余额不足", ""
		case "RECIPIENT_NOT_FOUND":
			title, message = "找不到收款人", "请检查星图昵称。"
		case "RECIPIENT_AMBIGUOUS":
			title, message = "昵称不唯一", "请使用只有一个星图账户的昵称。"
		case "SPACE_QUOTA_EXCEEDED":
			title, message = "空间配额不足", "取消保留原图，或先清理已保存的原图。"
		}
		if data.Message != "" {
			message = data.Message
		}

		body := `<section class="error-container"><div class="error-code">` + strconv.Itoa(capture.status) + `</div><h1>` + esc(title) + `</h1><p>` + esc(message) + `</p><div class="action-row"><a class="btn btn-primary" href="/">回到首页</a><a class="btn btn-secondary" href="/help">帮助</a>`
		if capture.status == 401 {
			body += `<a class="btn" href="/login">登录</a>`
		}
		if data.Code == "REAUTH_REQUIRED" {
			body += `<a class="btn" href="/security">验证身份</a>`
		}
		if data.Code == "TOOL_SCOPE_REQUIRED" {
			body += `<a class="btn" href="/my/community-tools">查看协作状态</a>`
		}
		body += `</div></section>`

		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(capture.status)
		_ = app.page.Execute(w, struct {
			Title, Page string
			Identity    *Identity
			Content     template.HTML
			More        template.HTML
			WikiEnabled bool
		}{title, "notice", nil, template.HTML(body), "", app.config.WikiEnabled})
	})
}

func licenseLabel(value string) string {
	if value == "reserved" {
		return "保留全部权利"
	}
	return value
}

func uiIcon(name string) string {
	paths := map[string]string{
		"search":   `<circle cx="11" cy="11" r="8"/><path d="m21 21-4.3-4.3"/>`,
		"reply":    `<path d="M21 11.5a8.38 8.38 0 0 1-.9 3.8 8.5 8.5 0 0 1-7.6 4.7 8.38 8.38 0 0 1-3.8-.9L3 21l1.9-5.7a8.38 8.38 0 0 1-.9-3.8 8.5 8.5 0 0 1 4.7-7.6 8.38 8.38 0 0 1 3.8-.9h.5a8.48 8.48 0 0 1 8 8v.5z"/>`,
		"bookmark": `<path d="m19 21-7-4-7 4V5a2 2 0 0 1 2-2h10a2 2 0 0 1 2 2z"/>`,
		"like":     `<path d="M7 10v12M15 5.88 14 10h5.83a2 2 0 0 1 1.92 2.56l-2.33 8A2 2 0 0 1 17.5 22H3a2 2 0 0 1-2-2v-8a2 2 0 0 1 2-2h2.76a2 2 0 0 0 1.79-1.11L9 3a3.28 3.28 0 0 1 6 2.88Z"/>`,
		"message":  `<path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z"/><path d="M8 9h8M8 13h5"/>`,
		"coin":     `<circle cx="12" cy="12" r="9"/><path d="M15 8.5c-.7-.7-1.6-1-3-1-1.7 0-2.8.8-2.8 2s1 1.8 2.8 2.2 2.8 1 2.8 2.2-1.1 2.1-2.8 2.1c-1.3 0-2.4-.4-3.2-1.2M12 5.5v13"/>`,
		"more":     `<circle cx="12" cy="12" r="1"/><circle cx="19" cy="12" r="1"/><circle cx="5" cy="12" r="1"/>`}
	return `<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">` + paths[name] + `</svg>`
}
