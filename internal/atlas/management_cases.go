package atlas

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

// caseZone keeps admin timestamps in Beijing time regardless of host timezone.
var caseZone = time.FixedZone("CST", 8*3600)

func caseTime(ts int64) string {
	if ts <= 0 {
		return "—"
	}
	return time.Unix(ts, 0).In(caseZone).Format("2006-01-02 15:04")
}

func caseKindLabel(kind string) string {
	switch kind {
	case "report":
		return "内容举报"
	case "emergency":
		return "紧急请求"
	case "appeal":
		return "处理申诉"
	}
	return kind
}

func caseStateLabel(status, decision string) string {
	switch status {
	case "resolved":
		switch decision {
		case "restricted":
			return "已限制"
		case "dismissed":
			return "不予限制"
		case "released":
			return "已解除限制"
		}
		return "已结案"
	case "waiting_independent_review":
		return "等待独立复核"
	}
	return "已受理"
}

type adminCase struct {
	ID           string
	Kind         string
	Status       string
	ObjectID     string
	Owner        sql.NullString
	Subject      sql.NullString
	OwnerAlias   string
	SubjectAlias string
	Parent       sql.NullString
	Received     int64
	Due          int64
	Closed       int64
	Decision     string
	Reviewer     string
	Conflict     int
}

func (app *App) loadCase(id string) (adminCase, error) {
	var c adminCase
	err := app.db.QueryRow(`SELECT c.id,c.kind,c.status,c.object_id,c.user_id,c.subject_id,c.parent_id,
		c.received_at,c.due_at,COALESCE(c.closed_at,0),c.decision,c.reviewer,c.conflict,
		COALESCE(u.alias,''),COALESCE(s.alias,'')
		FROM cases c
		LEFT JOIN users u ON u.id=c.user_id
		LEFT JOIN users s ON s.id=c.subject_id
		WHERE c.id=?`, id).Scan(&c.ID, &c.Kind, &c.Status, &c.ObjectID, &c.Owner, &c.Subject, &c.Parent,
		&c.Received, &c.Due, &c.Closed, &c.Decision, &c.Reviewer, &c.Conflict, &c.OwnerAlias, &c.SubjectAlias)
	return c, err
}

func (c adminCase) closed() bool { return c.Status == "resolved" }

func (c adminCase) overdue() bool {
	return !c.closed() && c.Due > 0 && c.Due < time.Now().Unix()
}

// teamOnly restricts this console to team accounts; representatives keep the
// existing per-community tools and do not get the case queue.
func (app *App) teamOnly(w http.ResponseWriter, r *http.Request, sensitive bool) (*Identity, string) {
	i, role := app.managementIdentity(w, r, sensitive)
	if i == nil {
		return nil, ""
	}
	if role != "admin" && role != "member" {
		fail(w, errForbidden)
		return nil, ""
	}
	return i, role
}

func (app *App) caseObjectLink(id string) string {
	if id == "" {
		return `<span class="muted">无</span>`
	}
	var postID string
	if err := app.db.QueryRow("SELECT post_id FROM replies WHERE id=?", id).Scan(&postID); err == nil {
		return `<a href="/p/` + pathID(postID) + `#reply-` + pathID(id) + `">回复</a>`
	}
	var n int
	if app.db.QueryRow("SELECT count(*) FROM posts WHERE id=?", id).Scan(&n) == nil && n == 1 {
		return `<a href="/p/` + pathID(id) + `">动态</a>`
	}
	if app.db.QueryRow("SELECT count(*) FROM wiki_pages WHERE id=?", id).Scan(&n) == nil && n == 1 {
		return `<a href="/wiki/` + pathID(id) + `">Wiki 页面</a>`
	}
	return `<span class="muted">对象 ` + esc(id) + `</span>`
}

func (app *App) adminCaseList(w http.ResponseWriter, r *http.Request) {
	i, role := app.teamOnly(w, r, false)
	if i == nil {
		return
	}
	showAll := r.URL.Query().Get("state") == "all"
	where := " WHERE c.status<>'resolved'"
	if showAll {
		where = ""
	}
	rows, err := app.db.Query(`SELECT c.id,c.kind,c.status,c.decision,c.due_at,c.conflict,
		COALESCE(u.alias,''),COALESCE(s.alias,'')
		FROM cases c LEFT JOIN users u ON u.id=c.user_id LEFT JOIN users s ON s.id=c.subject_id`+
		where+` ORDER BY CASE c.kind WHEN 'emergency' THEN 0 WHEN 'appeal' THEN 1 ELSE 2 END, c.due_at, c.received_at
		LIMIT ? OFFSET ?`, pageSize+1, pageOffset(r))
	if err != nil {
		fail(w, err)
		return
	}
	type row struct {
		id, kind, status, decision, owner, subject string
		due                                        int64
		conflict                                   int
	}
	var items []row
	for rows.Next() {
		var v row
		if err = rows.Scan(&v.id, &v.kind, &v.status, &v.decision, &v.due, &v.conflict, &v.owner, &v.subject); err != nil {
			rows.Close()
			fail(w, err)
			return
		}
		items = append(items, v)
	}
	rows.Close()

	body := managementHeading(r, i, role)
	body += `<header class="admin-row-heading"><h2>处理队列</h2><a class="btn btn-secondary" href="/admin/log">查看记录</a></header>`
	body += `<nav class="tabs" aria-label="案件筛选"><a class="` + activeTab(!showAll) + `" href="/admin/cases">待处理</a><a class="` + activeTab(showAll) + `" href="/admin/cases?state=all">全部</a></nav>`
	if len(items) == 0 {
		body += `<p class="muted">当前没有待处理的请求。</p>`
	}
	if len(items) > 0 {
		body += `<table><thead><tr><th>案件</th><th>类型</th><th>状态</th><th>截止</th><th>标记</th></tr></thead><tbody>`
		now := time.Now().Unix()
		for _, v := range pageItems(items) {
			mark := ""
			if v.status != "resolved" && v.due > 0 && v.due < now {
				mark += ` <span class="admin-badge">超期</span>`
			}
			if v.conflict == 1 {
				mark += ` <span class="admin-badge">利益冲突</span>`
			}
			body += `<tr><td><a href="/admin/cases/` + pathID(v.id) + `">` + esc(excerpt(v.id, 8)) + `</a></td>` +
				`<td>` + esc(caseKindLabel(v.kind)) + `</td>` +
				`<td>` + esc(caseStateLabel(v.status, v.decision)) + `</td>` +
				`<td>` + esc(caseTime(v.due)) + `</td>` +
				`<td>` + mark + `</td></tr>`
		}
		body += `</tbody></table>`
	}
	app.renderPage(w, r, "处理队列", "admin", body+pagination(r, len(items) > pageSize))
}

func activeTab(on bool) string {
	if on {
		return "active"
	}
	return ""
}

func (app *App) adminCaseDetail(w http.ResponseWriter, r *http.Request) {
	i, role := app.teamOnly(w, r, false)
	if i == nil {
		return
	}
	c, err := app.loadCase(chi.URLParam(r, "id"))
	if err != nil {
		fail(w, err)
		return
	}
	body := managementHeading(r, i, role)
	body += `<nav class="breadcrumb"><a href="/admin/cases">处理队列</a><span>/</span><span>` + esc(excerpt(c.ID, 8)) + `</span></nav>`
	body += `<header class="admin-row-heading"><h2>` + esc(caseKindLabel(c.Kind)) + `</h2><span class="admin-badge">` + esc(caseStateLabel(c.Status, c.Decision)) + `</span></header>`
	if c.overdue() {
		body += `<p class="notice">该请求已超过处理期限（` + esc(caseTime(c.Due)) + `），请优先处理。</p>`
	}
	if c.Conflict == 1 {
		body += `<p class="notice">该请求标记为利益冲突：只能移交独立复核，不能直接作出决定。</p>`
	}
	body += `<section class="panel"><h2>请求信息</h2><table class="kv">
<tr><td>案件编号</td><td><code>` + esc(c.ID) + `</code></td></tr>
<tr><td>提交人</td><td>` + esc(orDash(c.OwnerAlias)) + `</td></tr>
<tr><td>涉及对象</td><td>` + app.caseObjectLink(c.ObjectID) + `</td></tr>`
	if c.Subject.Valid {
		body += `<tr><td>涉及用户</td><td>` + esc(orDash(c.SubjectAlias)) + `</td></tr>`
	}
	body += `<tr><td>提交时间</td><td>` + esc(caseTime(c.Received)) + `</td></tr>
<tr><td>处理期限</td><td>` + esc(caseTime(c.Due)) + `</td></tr>`
	if c.Parent.Valid {
		body += `<tr><td>原请求</td><td><a href="/admin/cases/` + pathID(c.Parent.String) + `">` + esc(excerpt(c.Parent.String, 8)) + `</a></td></tr>`
	}
	if c.closed() {
		body += `<tr><td>处理结果</td><td>` + esc(caseStateLabel(c.Status, c.Decision)) + `</td></tr>
<tr><td>处理人</td><td>` + esc(c.Reviewer) + `</td></tr>
<tr><td>结案时间</td><td>` + esc(caseTime(c.Closed)) + `</td></tr>`
	}
	body += `</table><p class="field-help">举报与申诉的原始材料不在网页展示，需要查阅时使用受限的本地命令，并按案件授权与期限管理。</p></section>`

	if !c.closed() {
		body += `<section class="panel"><h2>处理决定</h2>` + formStart(r, "/admin/cases/"+pathID(c.ID)+"/resolve") + field("state", c.Status) + `<label>处理结果<select name="decision">`
		if c.ObjectID != "" {
			body += `<option value="restricted">限制以下内容</option>`
		}
		if c.Conflict == 1 {
			body += `<option value="needs-independent-review" selected>移交独立复核</option>`
		} else {
			if c.Kind == "appeal" && c.Parent.Valid {
				body += `<option value="released">解除原内容的限制</option>`
			}
			body += `<option value="dismissed">不予限制并结案</option>
<option value="needs-independent-review">移交独立复核</option>`
		}
		body += `</select></label><label>处理理由<textarea name="reason" maxlength="300" required placeholder="写明依据与结论，不含敏感原文"></textarea></label>`
		body += `<label class="check-row"><input type="checkbox" name="confirm" value="reviewed" required><span>已核对请求与对象状态，决定将写入记录并通知当事人</span></label>`
		body += `<button class="btn btn-danger">保存处理决定</button></form>`
		if c.Conflict == 1 {
			body += `<p class="field-help">移交后案件保持待处理，由后续建立的独立复核机制接手；本轮不模拟已分案。</p>`
		}
		body += `</section>`
	}

	if events := app.caseTimeline(c.ID); events != "" {
		body += `<section class="panel"><h2>处理记录</h2>` + events + `</section>`
	}
	app.renderPage(w, r, "案件详情", "admin", body)
}

func (app *App) caseTimeline(id string) string {
	rows, err := app.db.Query(`SELECT COALESCE(u.alias,e.actor_id),e.action,e.after_json,e.created_at
		FROM management_events e LEFT JOIN users u ON u.id=e.actor_id
		WHERE e.object_id=? ORDER BY e.created_at DESC LIMIT 20`, id)
	if err != nil {
		return ""
	}
	defer rows.Close()
	body := ""
	for rows.Next() {
		var actor, action, after string
		var at int64
		if rows.Scan(&actor, &action, &after, &at) != nil {
			continue
		}
		detail := ""
		if action == "case-resolve" {
			var payload struct {
				Status   string `json:"status"`
				Decision string `json:"decision"`
				Reason   string `json:"reason"`
			}
			if json.Unmarshal([]byte(after), &payload) == nil {
				detail = caseStateLabel(payload.Status, payload.Decision)
				if payload.Reason != "" {
					detail += " · " + payload.Reason
				}
			}
		}
		body += `<div class="admin-row"><p>` + esc(actor) + ` · ` + esc(caseTime(at)) + `</p><small class="muted">` + esc(detail) + `</small></div>`
	}
	return body
}

func orDash(v string) string {
	if strings.TrimSpace(v) == "" {
		return "—"
	}
	return v
}

func (app *App) adminCaseResolve(w http.ResponseWriter, r *http.Request) {
	i, role := app.teamOnly(w, r, true)
	if i == nil {
		return
	}
	_ = role
	id := chi.URLParam(r, "id")
	if r.ParseForm() != nil {
		fail(w, errInput)
		return
	}
	decision := r.FormValue("decision")
	reason := strings.TrimSpace(r.FormValue("reason"))
	state := r.FormValue("state")
	if r.FormValue("confirm") != "reviewed" || reason == "" || !checkText(reason, 300) {
		fail(w, errInput)
		return
	}
	switch decision {
	case "restricted", "dismissed", "released", "needs-independent-review":
	default:
		fail(w, errInput)
		return
	}

	c, err := app.loadCase(id)
	if err != nil {
		fail(w, err)
		return
	}
	if c.closed() || c.Status != state {
		fail(w, errConflict)
		return
	}
	// Nobody decides a case they filed, or one about themselves.
	if (c.Owner.Valid && c.Owner.String == i.ID) || (c.Subject.Valid && c.Subject.String == i.ID) {
		fail(w, errForbidden)
		return
	}
	if c.Conflict == 1 && decision != "needs-independent-review" {
		fail(w, errForbidden)
		return
	}
	if decision == "restricted" && c.ObjectID == "" {
		fail(w, errInput)
		return
	}
	if decision == "released" && (c.Kind != "appeal" || !c.Parent.Valid) {
		fail(w, errForbidden)
		return
	}
	if c.Kind == "appeal" && c.Parent.Valid {
		var previous string
		// reviewer is stored as the operator's alias, so compare like with like.
		if app.db.QueryRow("SELECT reviewer FROM cases WHERE id=?", c.Parent.String).Scan(&previous) != nil || previous == "" || previous == i.Alias || previous == i.ID {
			fail(w, errForbidden)
			return
		}
	}

	// Object-level effects first, as the local command does; the event id keeps
	// repeated attempts from stacking restrictions.
	if decision == "restricted" {
		if err = app.applyOperation(operation{EventID: id, ObjectID: c.ObjectID, Action: "restrict", CreatedAt: time.Now().Unix()}); err != nil {
			fail(w, err)
			return
		}
	}
	if decision == "released" {
		if err = app.applyOperation(operation{EventID: randomID(), ObjectID: c.Parent.String, Action: "release-restriction", CreatedAt: time.Now().Unix()}); err != nil {
			fail(w, err)
			return
		}
	}

	newState := "resolved"
	if decision == "needs-independent-review" {
		newState = "waiting_independent_review"
	}
	var closed any = time.Now().Unix()
	if newState == "waiting_independent_review" {
		closed = nil
	}

	tx, err := app.db.Begin()
	if err != nil {
		fail(w, err)
		return
	}
	defer tx.Rollback()
	res, err := tx.Exec("UPDATE cases SET status=?,decision=?,reviewer=?,closed_at=? WHERE id=? AND status=?",
		newState, decision, i.Alias, closed, id, state)
	if err != nil {
		fail(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n != 1 {
		fail(w, errConflict)
		return
	}
	before := map[string]any{"status": c.Status, "decision": c.Decision}
	after := map[string]any{"status": newState, "decision": decision, "reason": reason}
	if err = managementEvent(tx, i.ID, "case-resolve", id, before, after); err != nil {
		fail(w, err)
		return
	}
	if c.Owner.Valid {
		if _, err = tx.Exec("INSERT OR IGNORE INTO notifications VALUES(?,?,?,?,?,?,NULL)", randomID(), c.Owner.String, "case-result", id, "", time.Now().Unix()); err != nil {
			fail(w, err)
			return
		}
	}
	if c.Subject.Valid && c.Subject.String != c.Owner.String {
		if _, err = tx.Exec("INSERT OR IGNORE INTO notifications VALUES(?,?,?,?,?,?,NULL)", randomID(), c.Subject.String, "case-result", id, "", time.Now().Unix()); err != nil {
			fail(w, err)
			return
		}
	}
	if closed != nil {
		if _, err = app.vault.Exec("UPDATE objects SET expires_at=? WHERE id=? AND kind='case'", time.Now().Add(30*24*time.Hour).Unix(), "case:"+id); err != nil {
			fail(w, err)
			return
		}
	}
	if newState == "resolved" {
		if _, err = tx.Exec("UPDATE jobs SET status='done' WHERE business_key=?", "case:"+id); err != nil {
			fail(w, err)
			return
		}
	}
	if err = tx.Commit(); err != nil {
		fail(w, err)
		return
	}
	http.Redirect(w, r, "/admin/cases/"+pathID(id)+"?saved=1", 303)
}
