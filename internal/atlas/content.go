package atlas

import (
	"bytes"
	"database/sql"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/gorilla/csrf"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	gmtext "github.com/yuin/goldmark/text"
)

type draftBody struct{ Title, Content, Community, License string }

var markdown = goldmark.New(goldmark.WithExtensions(extension.Table, extension.Strikethrough, extension.Footnote))

func renderMarkdown(value string) string {
	return renderMarkdownImages(value, true)
}

func renderProfileMarkdown(value string) string {
	return renderMarkdownImages(value, false)
}

func renderMarkdownImages(value string, allowMedia bool) string {
	source := []byte(value)
	doc := markdown.Parser().Parse(gmtext.NewReader(source))
	ast.Walk(doc, func(n ast.Node, enter bool) (ast.WalkStatus, error) {
		if enter {
			if image, ok := n.(*ast.Image); ok && (!allowMedia || !strings.HasPrefix(string(image.Destination), "/media/")) {
				n.Parent().RemoveChild(n.Parent(), n)
				return ast.WalkSkipChildren, nil
			}
		}
		return ast.WalkContinue, nil
	})
	var buf bytes.Buffer
	if markdown.Renderer().Render(&buf, source, doc) != nil {
		return esc(value)
	}
	return buf.String()
}

func markdownExcerpt(value string, limit int) string {
	source := []byte(value)
	doc := markdown.Parser().Parse(gmtext.NewReader(source))
	var text strings.Builder
	_ = ast.Walk(doc, func(n ast.Node, enter bool) (ast.WalkStatus, error) {
		if _, image := n.(*ast.Image); image {
			return ast.WalkSkipChildren, nil
		}
		if enter {
			switch node := n.(type) {
			case *ast.Text:
				text.Write(node.Segment.Value(source))
				if node.SoftLineBreak() || node.HardLineBreak() {
					text.WriteByte(' ')
				}
			case *ast.String:
				text.Write(node.Value)
			}
		} else if n.Type() == ast.TypeBlock {
			text.WriteByte(' ')
		}
		return ast.WalkContinue, nil
	})
	return excerpt(strings.Join(strings.Fields(text.String()), " "), limit)
}
func mediaIDs(value string) ([]string, error) {
	source := []byte(value)
	doc := markdown.Parser().Parse(gmtext.NewReader(source))
	ids := []string{}
	err := ast.Walk(doc, func(n ast.Node, enter bool) (ast.WalkStatus, error) {
		if enter {
			if image, ok := n.(*ast.Image); ok {
				dest := string(image.Destination)
				id := strings.TrimPrefix(dest, "/media/")
				if !strings.HasPrefix(dest, "/media/") || !uuidRequest(id) {
					return ast.WalkStop, errInput
				}
				ids = append(ids, id)
			}
		}
		return ast.WalkContinue, nil
	})
	if len(ids) > 4 {
		return nil, errInput
	}
	return ids, err
}
func (app *App) registerPostRoutes(router *chi.Mux) {
	router.Get("/p/{id}", app.postPage)
	router.Get("/c/{slug}/new", app.editorPage)
	router.Post("/api/v1/c/{slug}/posts", app.publishPost)
	router.Post("/api/v1/p/{id}/replies", app.publishReply)
}
func (app *App) contentRoutes(router *chi.Mux) {
	router.Get("/new", app.editorPage)
	router.Get("/p/{id}/edit", app.editorPage)
	router.Post("/api/v1/posts", app.publishPost)
	router.Post("/api/v1/p/{id}/edit", app.editPost)
	router.Post("/api/v1/p/{id}/delete", app.deletePost)
	router.Post("/api/v1/p/{id}/association", app.associatePost)
	router.Post("/api/v1/replies/{id}/edit", app.editReply)
	router.Post("/api/v1/replies/{id}/delete", app.deleteReply)
	router.Get("/replies/{id}/edit", app.replyEditor)
	router.Get("/my/drafts", app.draftsPage)
	router.Get("/drafts/{id}", app.draftPage)
	router.Post("/api/v1/drafts/{id}", app.saveDraftHTTP)
	router.Post("/api/v1/drafts/{id}/delete", app.deleteDraft)
}
func (app *App) postPage(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	i, _, _ := app.currentIdentity(r)
	viewer := ""
	if i != nil {
		viewer = i.ID
	}
	if !app.postVisible(id, viewer) {
		fail(w, sql.ErrNoRows)
		return
	}
	p, err := app.getPost(id)
	if err != nil {
		fail(w, err)
		return
	}
	var version int
	var license string
	app.db.QueryRow("SELECT version_number,license FROM posts WHERE id=?", id).Scan(&version, &license)
	// Resolve the visible discussion once so the header count, the empty
	// state and the list all describe the same set of replies.
	type replyView struct {
		Reply *Reply
		Depth int
		Name  string
	}
	replies, err := app.listReplies(id)
	if err != nil {
		fail(w, err)
		return
	}
	views := make([]replyView, 0, len(replies))
	depths := map[string]int{}
	for _, reply := range replies {
		if !app.replyVisible(reply.ID, viewer) {
			continue
		}
		depth := 0
		if reply.ParentID.Valid {
			depth = min(depths[reply.ParentID.String]+1, 3)
		}
		depths[reply.ID] = depth
		name := reply.AuthorName
		var status string
		app.db.QueryRow("SELECT status FROM users WHERE id=?", reply.AuthorID).Scan(&status)
		if status == "deactivated" || status == "deleted" {
			name += "（已注销）"
		}
		views = append(views, replyView{Reply: reply, Depth: depth, Name: name})
	}

	var likeCount int
	app.db.QueryRow("SELECT count(*) FROM post_likes WHERE post_id=?", id).Scan(&likeCount)

	breadcrumb := `<nav class="breadcrumb" aria-label="面包屑"><a href="/">首页动态</a><span aria-hidden="true">/</span>`
	if p.CommunityID != "" {
		breadcrumb += `<a href="/c/` + pathID(p.CommunitySlug) + `">` + esc(p.CommunityName) + `</a><span aria-hidden="true">/</span>`
	}
	breadcrumb += `<span aria-current="page">讨论详情</span></nav>`

	heading := `<h1 class="sr-only">` + esc(p.DisplayTitle()) + `</h1>`
	if strings.TrimSpace(p.Title) != "" {
		heading = `<h1 class="post-title">` + esc(p.Title) + `</h1>`
	}

	initial := avatarInitial(p.AuthorName)
	if initial == "" {
		initial = "·"
	}
	byline := `<header class="post-head"><a class="post-avatar" href="/u/` + pathID(p.AuthorID) + `" aria-hidden="true" tabindex="-1">` + esc(initial) + `</a><div class="post-byline"><span class="post-author">` + publicAuthor(*p) + `</span><div class="post-submeta"><time datetime="` + p.CreatedAt.UTC().Format(time.RFC3339) + `" title="` + esc(p.CreatedAt.Format("2006-01-02 15:04:05 -07:00")) + `">` + formatTime(p.CreatedAt) + `</time>`
	if p.CommunityID != "" {
		byline += `<span class="meta-dot" aria-hidden="true">·</span><a class="post-community" href="/c/` + pathID(p.CommunitySlug) + `">` + esc(p.CommunityName) + `</a>`
	}
	byline += `</div></div></header>`

	actions := `<div class="post-actions">`
	if i != nil {
		marked, _ := app.isBookmarked(i.ID, id)
		var liked int
		app.db.QueryRow("SELECT count(*) FROM post_likes WHERE user_id=? AND post_id=?", i.ID, id).Scan(&liked)
		actions += stateForm(r, "/api/v1/p/"+pathID(id)+"/like", "liked", liked > 0, "点赞", "取消点赞", uiIcon("like")+`<span data-action-count>`+strconv.Itoa(likeCount)+`</span>`, "action-btn")
		actions += stateForm(r, "/api/v1/p/"+pathID(id)+"/bookmark", "bookmarked", marked, "收藏", "取消收藏", uiIcon("bookmark")+`<span data-action-count>`+strconv.Itoa(p.BookmarkCount)+`</span>`, "action-btn")
	} else {
		actions += `<a class="action-btn" href="/login" aria-label="登录后点赞">` + uiIcon("like") + `<span>` + strconv.Itoa(likeCount) + `</span></a>`
		actions += `<a class="action-btn" href="/login" aria-label="登录后收藏">` + uiIcon("bookmark") + `<span>` + strconv.Itoa(p.BookmarkCount) + `</span></a>`
	}
	actions += `</div>`

	content := breadcrumb + `<article class="post-article">` + byline + heading + `<div class="post-content prose">` + renderMarkdown(p.Content) + `</div><div class="post-license"><span>内容许可 ` + esc(licenseLabel(license)) + `</span><span class="meta-dot" aria-hidden="true">·</span><span>最后修改 <time datetime="` + p.UpdatedAt.UTC().Format(time.RFC3339) + `">` + formatTime(p.UpdatedAt) + `</time></span></div><footer class="post-actions-bar">` + actions + `</footer></article>`

	if i != nil && i.ID != p.AuthorID {
		var balance int64
		if err := app.db.QueryRow("SELECT balance FROM wallets WHERE user_id=?", i.ID).Scan(&balance); err != nil {
			fail(w, err)
			return
		}
		content += `<section class="post-tip" id="tip-form"><h2>赞赏作者</h2><p>可用 ` + strconv.FormatInt(balance, 10) + ` 星币</p>` + formStart(r, "/api/v1/p/"+pathID(id)+"/tip") + field("request_id", randomID()) + `<label class="sr-only" for="tip-amount">星币数量</label><input id="tip-amount" name="amount" type="number" min="1" max="1000000" step="1" required placeholder="请输入数量"><button class="btn btn-primary">转给作者</button></form></section>`
	}

	content += `<section class="post-discussion" aria-labelledby="discussion-title"><header class="discussion-head"><h2 id="discussion-title">讨论<span class="discussion-count">` + strconv.Itoa(len(views)) + `</span></h2></header>`
	if len(views) == 0 {
		content += emptyStateMessage("message", "还没有讨论", "来留下第一条想法吧。")
	} else {
		content += `<div class="reply-list">`
		for _, view := range views {
			reply := view.Reply
			content += `<article class="reply-item reply-depth-` + strconv.Itoa(view.Depth) + `" id="reply-` + esc(reply.ID) + `"><header class="reply-header"><span class="avatar avatar-small" aria-hidden="true">` + esc(avatarInitial(view.Name)) + `</span><div class="reply-byline"><strong>` + esc(view.Name) + `</strong><time datetime="` + reply.CreatedAt.UTC().Format(time.RFC3339) + `">` + formatTime(reply.CreatedAt) + `</time></div></header>`
			if reply.ParentID.Valid {
				content += `<a class="reply-parent" href="#reply-` + pathID(reply.ParentID.String) + `">↳ 查看被回复的内容</a>`
			}
			content += `<div class="reply-body prose">` + renderMarkdown(reply.Content) + `</div>`
			if i != nil {
				content += `<div class="reply-actions"><a class="reply-action" href="/p/` + pathID(id) + `?reply_to=` + pathID(reply.ID) + `#reply-composer" data-reply-id="` + esc(reply.ID) + `" data-reply-name="` + esc(view.Name) + `">` + uiIcon("reply") + `回复</a><a class="reply-action" href="/help/report?object_id=` + pathID(reply.ID) + `">举报</a>`
				if i.ID == reply.AuthorID {
					content += `<a class="reply-action" href="/replies/` + pathID(reply.ID) + `/edit">编辑</a>`
				}
				content += `</div>`
			}
			content += `</article>`
		}
		content += `</div>`
	}

	if i != nil {
		parent := r.URL.Query().Get("reply_to")
		name := ""
		if parent != "" {
			reply, e := app.getReply(parent)
			if e != nil || reply.PostID != id || !app.replyVisible(parent, viewer) {
				fail(w, errInput)
				return
			}
			name = reply.AuthorName
		}
		target := ` hidden`
		if parent != "" {
			target = ""
		}
		content += `<section class="reply-composer" id="reply-composer"><div class="reply-composer-head"><h2>参与讨论</h2><p>友善、具体，让对话继续下去。</p></div>` + enhancedForm(r, "/api/v1/p/"+pathID(id)+"/replies") + field("request_id", randomID()) + field("parent_id", parent) + `<div class="reply-target" data-reply-target` + target + `><span data-reply-label>回复 ` + esc(name) + `</span><button type="button" data-reply-cancel>取消</button></div><label class="sr-only" for="reply-content">回复内容</label><textarea id="reply-content" class="reply-textarea" name="content" maxlength="20000" required placeholder="分享你的想法…"></textarea><p role="alert" data-form-error hidden></p><div class="reply-composer-footer"><span class="field-help">支持 Markdown</span><button class="btn btn-primary">发表回复</button></div></form></section>`
	} else {
		content += `<section class="reply-composer reply-composer-guest" id="reply-composer"><div class="reply-guest"><span class="reply-guest-icon" aria-hidden="true">` + uiIcon("message") + `</span><div><h2>参与讨论</h2><p>登录后即可参与讨论、收藏和点赞。</p></div><a class="btn btn-primary" href="/login">登录</a></div></section>`
	}
	content += `</section>`

	more := `<nav class="overlay-links" aria-label="动态操作"><a href="/help/report?object_id=` + pathID(id) + `">举报</a>`
	if i != nil && i.ID == p.AuthorID {
		more += `<a href="/p/` + pathID(id) + `/edit">编辑动态</a>`
	}
	more += `</nav>`
	if i != nil && i.ID == p.AuthorID {
		more += `<section class="overlay-section">` + app.associationForm(r, p, version) + `</section><details class="overlay-section"><summary>删除内容</summary>` + formStart(r, "/api/v1/p/"+pathID(id)+"/delete") + versionField(version) + `<p class="field-help">删除后，正文、回复和相关图片停止展示。</p><button class="btn-danger">删除内容</button></form></details>`
	}
	app.renderPageWithMore(w, r, p.DisplayTitle(), "post", content, more)
}
func enhancedForm(r *http.Request, action string) string {
	return strings.Replace(formStart(r, action), `<form `, `<form data-content-form `, 1)
}
func (app *App) editorContent(r *http.Request, action, id string, version int, d draftBody) string {
	title, button := "发布内容", "发布"
	if strings.Contains(action, "/edit") {
		title, button = "编辑内容", "保存修改"
	}
	body := pageHeading("", title, "", `<a href="/my/drafts">草稿</a>`) + `<section class="editor-surface">` + enhancedForm(r, action) + field("request_id", randomID()) + field("draft_id", id) + versionField(version)
	body += `<div class="editor-modes" role="tablist" aria-label="编辑模式"><button class="mode-btn active" type="button" data-editor-mode="edit" aria-pressed="true">编辑</button><button class="mode-btn" type="button" data-editor-mode="preview" aria-pressed="false">预览</button></div><div class="editor-container"><div class="editor-panel" data-edit-panel><div class="form-group"><label for="post-title" class="form-label">标题 <small class="muted">可选</small></label><input id="post-title" class="form-input" name="title" value="` + esc(d.Title) + `" maxlength="200" placeholder="给动态起个标题"></div><div class="form-group"><label for="post-content" class="form-label">正文</label><div class="editor-tools"><button type="button" data-insert="bold" aria-label="插入粗体">粗体</button><button type="button" data-insert="heading">标题</button><button type="button" data-insert="link">链接</button></div><textarea id="post-content" class="form-textarea" name="content" maxlength="50000" placeholder="写下你的想法、创作或观察…" required>` + esc(d.Content) + `</textarea></div></div><div class="editor-panel preview-panel" data-preview-panel hidden><div class="preview-content prose preview-output" data-preview-output aria-live="polite"></div></div></div><div class="metadata-grid"><div class="form-group"><label for="post-community">关联社群</label>` + app.communitySelect("post-community", d.Community) + `</div><div class="form-group"><label for="post-license">内容许可</label>` + licenseSelect("post-license", d.License) + `</div></div><div class="editor-actions"><p class="draft-status" role="status" data-draft-status>`
	if id != "" {
		body += `自动保存`
	} else {
		body += `未保存`
	}
	body += `</p><div class="action-row"><p role="alert" data-form-error hidden></p>`
	if id != "" {
		body += `<button class="btn btn-secondary" type="submit" formnovalidate formaction="/api/v1/drafts/` + pathID(id) + `">保存草稿</button>`
	}
	body += `<button class="btn btn-primary">` + button
	if version == 0 {
		body += ` · +` + strconv.FormatInt(app.config.PostRewardCoins, 10) + ` 星币`
	}
	body += `</button></div></div></form>` + app.uploadPanel(r) + `</section>`
	return body
}

func (app *App) communitySelect(id, selected string) string {
	body := `<select class="form-select" id="` + esc(id) + `" name="community"><option value="">独立发布 · 不关联社群</option>`
	rows, err := app.db.Query("SELECT slug,name FROM communities WHERE status IN ('active','uncategorized') ORDER BY name,id")
	if err != nil {
		return body + `</select>`
	}
	defer rows.Close()
	for rows.Next() {
		var slug, name string
		rows.Scan(&slug, &name)
		sel := ""
		if slug == selected {
			sel = ` selected`
		}
		body += `<option value="` + esc(slug) + `"` + sel + `>` + esc(name) + `</option>`
	}
	return body + `</select>`
}
func licenseSelect(id, current string) string {
	body := `<select class="form-select" id="` + esc(id) + `" name="license">`
	for _, option := range [][2]string{{"reserved", "保留全部权利"}, {"CC BY 4.0", "CC BY 4.0 · 署名"}, {"CC BY-SA 4.0", "CC BY-SA 4.0 · 署名、相同方式共享"}} {
		selected := ""
		if option[0] == current {
			selected = ` selected`
		}
		body += `<option value="` + option[0] + `"` + selected + `>` + option[1] + `</option>`
	}
	return body + `</select>`
}
func (app *App) uploadPanel(r *http.Request) string {
	keepOriginal := false
	if identity, _, _ := app.currentIdentity(r); identity != nil {
		_ = app.db.QueryRow("SELECT keep_original_images FROM user_settings WHERE user_id=?", identity.ID).Scan(&keepOriginal)
	}
	checked := ""
	if keepOriginal {
		checked = ` checked`
	}
	return `<div class="editor-image-tools"><form method="post" action="/api/v1/media" enctype="multipart/form-data" data-upload-form>` + stringCSRF(r) + `<label class="image-upload" for="post-image">添加图片<input id="post-image" type="file" name="image" accept="image/jpeg,image/png" required></label><div class="upload-controls"><div><label for="image-license">图片许可</label>` + licenseSelect("image-license", "reserved") + `</div><label class="check-row"><input type="checkbox" name="keep_original" value="1"` + checked + `><span>保留原图</span></label><button class="btn btn-secondary">上传</button></div><p class="field-help">JPEG / PNG · 单张不超过 8 MiB</p><p data-upload-status role="status" class="field-help"></p><div class="upload-preview" data-upload-preview></div></form></div>`
}

func (app *App) editorPage(w http.ResponseWriter, r *http.Request) {
	i := app.requireIdentity(w, r, false)
	if i == nil {
		return
	}
	id := chi.URLParam(r, "id")
	d := draftBody{Community: chi.URLParam(r, "slug"), License: "reserved"}
	if r.Method == "POST" {
		if r.ParseForm() != nil || !checkText(r.FormValue("content"), 50000) {
			fail(w, errInput)
			return
		}
		d.Content = r.FormValue("content")
	}

	action := "/api/v1/posts"
	version := 0
	if id != "" {
		p, err := app.getPost(id)
		if err != nil {
			fail(w, err)
			return
		}
		if p.AuthorID != i.ID || !app.postVisible(id, i.ID) {
			fail(w, errForbidden)
			return
		}
		d.Title, d.Content = p.Title, p.Content
		app.db.QueryRow("SELECT version_number,license FROM posts WHERE id=?", id).Scan(&version, &d.License)
		if p.CommunityID != "" {
			app.db.QueryRow("SELECT slug FROM communities WHERE id=?", p.CommunityID).Scan(&d.Community)
		}
		action = "/api/v1/p/" + pathID(id) + "/edit"
		id = ""
	}
	if version == 0 {
		id = randomID()
	}
	body := app.editorContent(r, action, id, version, d)
	title := "发布动态"
	if version > 0 {
		title = "编辑动态"
	}
	app.renderPage(w, r, title, "editor", body)
}
func stringCSRF(r *http.Request) string { return string(csrf.TemplateField(r)) }
func (app *App) communityID(slug string) (string, error) {
	if slug == "" {
		return "", nil
	}
	var id string
	err := app.db.QueryRow("SELECT id FROM communities WHERE slug=? AND status IN ('active','uncategorized')", slug).Scan(&id)
	return id, err
}
func (app *App) publishPost(w http.ResponseWriter, r *http.Request) {
	i := app.contentIdentity(w, r)
	if i == nil || !app.rateLimit(w, r, i.ID, 60) {
		return
	}
	if r.ParseForm() != nil {
		fail(w, errInput)
		return
	}
	slug := r.FormValue("community")
	if v := chi.URLParam(r, "slug"); v != "" {
		slug = v
	}
	community, err := app.communityID(slug)
	if err != nil {
		fail(w, err)
		return
	}
	title, content, license, key := strings.TrimSpace(r.FormValue("title")), strings.TrimSpace(r.FormValue("content")), r.FormValue("license"), r.FormValue("request_id")
	p, err := app.publish(community, i.ID, title, content, license, key)
	if err != nil {
		fail(w, err)
		return
	}
	if draft := r.FormValue("draft_id"); draft != "" {
		app.db.Exec("DELETE FROM drafts WHERE id=? AND author_id=?", draft, i.ID)
		app.vault.Exec("DELETE FROM objects WHERE owner_id=? AND kind='draft' AND id LIKE ?", i.ID, draft+":%")
	}
	http.Redirect(w, r, "/p/"+pathID(p.ID), 303)
}
func (app *App) publish(community, owner, title, content, license, key string) (*Post, error) {
	app.opsMu.Lock()
	defer app.opsMu.Unlock()

	if content == "" || !checkText(title, 200) || !checkText(content, 50000) || !validLicense(license) || !uuidRequest(key) {
		return nil, errInput
	}
	images, err := mediaIDs(content)
	if err != nil {
		return nil, err
	}
	tx, err := app.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var existing string
	err = tx.QueryRow("SELECT id FROM posts WHERE author_id=? AND request_id=?", owner, key).Scan(&existing)
	if err == nil {
		var t, c, l string
		tx.QueryRow("SELECT title,content,license FROM posts WHERE id=?", existing).Scan(&t, &c, &l)
		if t != title || c != content || l != license {
			return nil, errConflict
		}
		tx.Rollback()
		return app.getPost(existing)
	}
	if err != sql.ErrNoRows {
		return nil, err
	}
	if err = checkAuthorCommunity(tx, owner, community); err != nil {
		return nil, err
	}
	id, now := randomID(), time.Now().Unix()
	_, err = tx.Exec("INSERT INTO posts(id,community_id,author_id,title,content,status,created_at,updated_at,license,request_id) VALUES(?,?,?,?,?,'published',?,?,?,?)", id, nullable(community), owner, title, content, now, now, license, key)
	if err != nil {
		return nil, err
	}
	if err = attachImages(tx, images, owner, id); err != nil {
		return nil, err
	}
	if err = notifySubscribers(tx, id, owner, now); err != nil {
		return nil, err
	}
	if err = app.awardPost(tx, owner, id, now); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return app.getPost(id)
}
func checkAuthorCommunity(tx *sql.Tx, owner, community string) error {
	var n int
	if err := tx.QueryRow("SELECT count(*) FROM users WHERE id=? AND status='active'", owner).Scan(&n); err != nil {
		return err
	}
	if n != 1 {
		return errForbidden
	}
	if community != "" {
		if err := tx.QueryRow("SELECT count(*) FROM communities WHERE id=? AND status IN ('active','uncategorized')", community).Scan(&n); err != nil {
			return err
		}
		if n != 1 {
			return errForbidden
		}
	}
	return nil
}
func attachImages(tx *sql.Tx, images []string, owner, post string) error {
	for _, id := range images {
		result, err := tx.Exec("UPDATE media SET post_id=? WHERE id=? AND owner_id=? AND removed_at IS NULL AND ((post_id IS NULL AND created_at>?) OR post_id=?)", post, id, owner, time.Now().Add(-24*time.Hour).Unix(), post)
		if err != nil {
			return err
		}
		n, _ := result.RowsAffected()
		if n != 1 {
			return errForbidden
		}
	}
	return nil
}
func (app *App) editPost(w http.ResponseWriter, r *http.Request) {
	i := app.contentIdentity(w, r)
	if i == nil {
		return
	}
	app.opsMu.Lock()
	defer app.opsMu.Unlock()
	if r.ParseForm() != nil {
		fail(w, errInput)
		return
	}
	id := chi.URLParam(r, "id")
	p, err := app.getPost(id)
	if err != nil {
		fail(w, err)
		return
	}
	if p.AuthorID != i.ID || !app.postVisible(id, i.ID) {
		fail(w, errForbidden)
		return
	}
	title, content, license := strings.TrimSpace(r.FormValue("title")), strings.TrimSpace(r.FormValue("content")), r.FormValue("license")
	if content == "" || !checkText(title, 200) || !checkText(content, 50000) || !validLicense(license) {
		fail(w, errInput)
		return
	}
	community, err := app.communityID(r.FormValue("community"))
	if err != nil {
		fail(w, err)
		return
	}
	images, err := mediaIDs(content)
	if err != nil {
		fail(w, err)
		return
	}
	if err = app.privatePut("version:"+randomID(), i.ID, "revision:"+p.ID, p, time.Now().Add(30*24*time.Hour).Unix()); err != nil {
		fail(w, err)
		return
	}
	tx, err := app.db.Begin()
	if err != nil {
		fail(w, err)
		return
	}
	defer tx.Rollback()
	if err = checkAuthorCommunity(tx, i.ID, community); err != nil {
		fail(w, err)
		return
	}
	result, err := tx.Exec("UPDATE posts SET title=?,content=?,community_id=?,license=?,version_number=version_number+1,updated_at=? WHERE id=? AND author_id=? AND version_number=? AND status='published' AND NOT EXISTS(SELECT 1 FROM restrictions WHERE object_id=posts.id AND removed_at IS NULL)", title, content, nullable(community), license, time.Now().Unix(), id, i.ID, integer(r.FormValue("version")))
	if err == nil {
		n, _ := result.RowsAffected()
		if n != 1 {
			err = errConflict
		}
	}
	if err == nil {
		err = attachImages(tx, images, i.ID, id)
	}
	if err == nil {
		_, err = tx.Exec("DELETE FROM post_topics WHERE post_id=? AND topic_id NOT IN (SELECT id FROM topics WHERE community_id=?)", id, nullable(community))
	}
	if err == nil {
		oldImages, _ := mediaIDs(p.Content)
		keep := map[string]bool{}
		for _, id := range images {
			keep[id] = true
		}
		for _, image := range oldImages {
			if !keep[image] {
				op := operation{EventID: randomID(), ObjectID: image, OwnerID: i.ID, Action: "delete-media", CreatedAt: time.Now().Unix()}
				if err = app.appendOperation(op); err != nil {
					break
				}
				if err = applyOperationSQL(tx, op); err != nil {
					break
				}
			}
		}
		if err == nil && p.CommunityID != community {
			op := operation{EventID: randomID(), ObjectID: p.ID, OwnerID: i.ID, Action: "association-state", VersionNumber: integer(r.FormValue("version")) + 1, CommunityID: community, CreatedAt: time.Now().Unix()}
			if err = app.appendOperation(op); err == nil {
				err = applyOperationSQL(tx, op)
			}
		}
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		fail(w, err)
		return
	}
	http.Redirect(w, r, "/p/"+pathID(id), 303)
}
func (app *App) deletePost(w http.ResponseWriter, r *http.Request) {
	i := app.contentIdentity(w, r)
	if i == nil {
		return
	}
	if r.ParseForm() != nil {
		fail(w, errInput)
		return
	}
	id := chi.URLParam(r, "id")
	var owner string
	var v int
	err := app.db.QueryRow("SELECT author_id,version_number FROM posts WHERE id=?", id).Scan(&owner, &v)
	if err != nil {
		fail(w, err)
		return
	}
	if owner != i.ID {
		fail(w, errForbidden)
		return
	}
	if v != integer(r.FormValue("version")) {
		fail(w, errConflict)
		return
	}
	if err = app.applyOperation(operation{EventID: randomID(), ObjectID: id, Action: "delete-post", CreatedAt: time.Now().Unix()}, v); err != nil {
		fail(w, err)
		return
	}
	http.Redirect(w, r, "/", 303)
}
func (app *App) associatePost(w http.ResponseWriter, r *http.Request) {
	i := app.contentIdentity(w, r)
	if i == nil {
		return
	}
	if r.ParseForm() != nil {
		fail(w, errInput)
		return
	}
	id := chi.URLParam(r, "id")
	p, err := app.getPost(id)
	if err != nil {
		fail(w, err)
		return
	}
	if p.AuthorID != i.ID || !app.postVisible(id, i.ID) {
		fail(w, errForbidden)
		return
	}
	community, err := app.communityID(r.FormValue("community"))
	if err != nil {
		fail(w, err)
		return
	}
	topics := r.Form["topic_ids"]
	if len(topics) > 10 {
		fail(w, errInput)
		return
	}
	for _, topic := range topics {
		var n int
		if app.db.QueryRow("SELECT count(*) FROM topics WHERE id=? AND community_id=? AND status='active'", topic, community).Scan(&n) != nil || n != 1 {
			fail(w, errInput)
			return
		}
	}
	err = app.applyOperation(operation{EventID: randomID(), ObjectID: id, OwnerID: i.ID, Action: "association", CommunityID: community, TopicIDs: topics, CreatedAt: time.Now().Unix()}, integer(r.FormValue("version")))
	if err != nil {
		fail(w, err)
		return
	}
	http.Redirect(w, r, "/p/"+pathID(id), 303)
}
func (app *App) publishReply(w http.ResponseWriter, r *http.Request) {
	i := app.contentIdentity(w, r)
	if i == nil || !app.rateLimit(w, r, i.ID, 100) {
		return
	}
	if r.ParseForm() != nil {
		fail(w, errInput)
		return
	}
	id := chi.URLParam(r, "id")
	if !app.postVisible(id, i.ID) {
		fail(w, sql.ErrNoRows)
		return
	}
	_, err := app.saveReply(id, i.ID, strings.TrimSpace(r.FormValue("content")), r.FormValue("parent_id"), r.FormValue("request_id"))
	if err != nil {
		fail(w, err)
		return
	}
	http.Redirect(w, r, "/p/"+pathID(id), 303)
}
func (app *App) saveReply(postID, owner, content, parent, key string) (*Reply, error) {
	app.opsMu.Lock()
	defer app.opsMu.Unlock()

	if content == "" || !checkText(content, 20000) || !uuidRequest(key) {
		return nil, errInput
	}
	if !app.postVisible(postID, owner) {
		return nil, errForbidden
	}
	if parent != "" && !app.replyVisible(parent, owner) {
		return nil, errForbidden
	}
	tx, err := app.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err = checkAuthorCommunity(tx, owner, ""); err != nil {
		return nil, err
	}
	var existing string
	err = tx.QueryRow("SELECT id FROM replies WHERE author_id=? AND request_id=?", owner, key).Scan(&existing)
	if err == nil {
		var p, c string
		var par sql.NullString
		tx.QueryRow("SELECT post_id,content,parent_id FROM replies WHERE id=?", existing).Scan(&p, &c, &par)
		if p != postID || c != content || par.String != parent {
			return nil, errConflict
		}
		tx.Rollback()
		return app.getReply(existing)
	}
	if err != sql.ErrNoRows {
		return nil, err
	}
	level := 0
	var postOwner string
	if err = tx.QueryRow("SELECT author_id FROM posts p WHERE id=? AND "+visiblePostSQL, postID).Scan(&postOwner); err != nil {
		return nil, err
	}
	if parent != "" {
		var parentOwner string
		if err = tx.QueryRow("SELECT author_id,level FROM replies WHERE id=? AND post_id=? AND status='published'", parent, postID).Scan(&parentOwner, &level); err != nil {
			return nil, errForbidden
		}
		if level >= 20 {
			return nil, errInput
		}
		level++
		var blocked int
		tx.QueryRow("SELECT count(*) FROM blocks WHERE (owner_id=? AND target_id=?) OR (owner_id=? AND target_id=?)", owner, parentOwner, parentOwner, owner).Scan(&blocked)
		if blocked > 0 {
			return nil, errForbidden
		}
	}
	id, now := randomID(), time.Now().Unix()
	_, err = tx.Exec("INSERT INTO replies(id,post_id,parent_id,author_id,content,level,status,created_at,updated_at,request_id) VALUES(?,?,?,?,?,?,'published',?,?,?)", id, postID, nullable(parent), owner, content, level, now, now, key)
	if err != nil {
		return nil, err
	}
	_, err = tx.Exec("UPDATE posts SET reply_count=reply_count+1 WHERE id=?", postID)
	if err != nil {
		return nil, err
	}
	recipients, err := tx.Query("SELECT id FROM users u JOIN user_settings s ON s.user_id=u.id WHERE u.status='active' AND s.reply_notifications=1 AND u.id<>? AND (u.id=? OR EXISTS(SELECT 1 FROM replies WHERE post_id=? AND author_id=u.id AND status='published')) AND NOT EXISTS(SELECT 1 FROM blocks WHERE (owner_id=u.id AND target_id=?) OR (owner_id=? AND target_id=u.id))", owner, postOwner, postID, owner, owner)
	if err != nil {
		return nil, err
	}
	var recipientIDs []string
	for recipients.Next() {
		var id string
		if err = recipients.Scan(&id); err != nil {
			recipients.Close()
			return nil, err
		}
		recipientIDs = append(recipientIDs, id)
	}
	recipients.Close()
	for _, recipient := range recipientIDs {
		if _, err = tx.Exec("INSERT OR IGNORE INTO notifications VALUES(?,?,?,?,?,?,NULL)", randomID(), recipient, "reply", id, postID, now); err != nil {
			return nil, err
		}
	}
	_, err = tx.Exec("INSERT OR IGNORE INTO jobs(id,business_key,kind,object_id,available_at,created_at) VALUES(?,?,'reply',?,?,?)", randomID(), "reply:"+id, id, now, now)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return app.getReply(id)
}
func (app *App) replyEditor(w http.ResponseWriter, r *http.Request) {
	i := app.requireIdentity(w, r, false)
	if i == nil {
		return
	}
	id := chi.URLParam(r, "id")
	reply, err := app.getReply(id)
	if err != nil {
		fail(w, err)
		return
	}
	if reply.AuthorID != i.ID || !app.replyVisible(id, i.ID) {
		fail(w, errForbidden)
		return
	}
	var version int
	app.db.QueryRow("SELECT version_number FROM replies WHERE id=?", id).Scan(&version)
	app.renderPage(w, r, "编辑回复", "editor", pageHeading("EDIT REPLY", "编辑回复", "修改自己的表达，保存后会更新原讨论中的回复。", `<a class="btn" href="/p/`+pathID(reply.PostID)+`#reply-`+pathID(id)+`">返回讨论</a>`)+`<section class="panel">`+formStart(r, "/api/v1/replies/"+pathID(id)+"/edit")+versionField(version)+`<label for="reply-content">回复正文</label><textarea id="reply-content" name="content" maxlength="20000" required>`+esc(reply.Content)+`</textarea><button class="btn-primary">保存回复</button></form></section><details class="panel"><summary>删除这条回复</summary><p>删除后，这条回复及其下级回复停止公开展示。</p>`+formStart(r, "/api/v1/replies/"+pathID(id)+"/delete")+versionField(version)+`<button class="btn-danger">删除回复及下游展示</button></form></details>`)
}
func (app *App) editReply(w http.ResponseWriter, r *http.Request) {
	i := app.contentIdentity(w, r)
	if i == nil {
		return
	}
	app.opsMu.Lock()
	defer app.opsMu.Unlock()
	if r.ParseForm() != nil {
		fail(w, errInput)
		return
	}
	id := chi.URLParam(r, "id")
	reply, err := app.getReply(id)
	if err != nil {
		fail(w, err)
		return
	}
	if reply.AuthorID != i.ID || !app.replyVisible(id, i.ID) {
		fail(w, errForbidden)
		return
	}
	content := strings.TrimSpace(r.FormValue("content"))
	if content == "" || !checkText(content, 20000) {
		fail(w, errInput)
		return
	}
	if err = app.privatePut("version:"+randomID(), i.ID, "revision:"+reply.ID, reply, time.Now().Add(30*24*time.Hour).Unix()); err != nil {
		fail(w, err)
		return
	}
	result, err := app.db.Exec("UPDATE replies SET content=?,version_number=version_number+1,updated_at=? WHERE id=? AND author_id=? AND version_number=? AND status='published' AND NOT EXISTS(SELECT 1 FROM restrictions WHERE object_id=replies.id AND removed_at IS NULL) AND EXISTS(SELECT 1 FROM users WHERE id=replies.author_id AND status='active')", content, time.Now().Unix(), id, i.ID, integer(r.FormValue("version")))
	if err == nil {
		n, _ := result.RowsAffected()
		if n != 1 {
			err = errConflict
		}
	}
	if err != nil {
		fail(w, err)
		return
	}
	http.Redirect(w, r, "/p/"+pathID(reply.PostID), 303)
}
func (app *App) deleteReply(w http.ResponseWriter, r *http.Request) {
	i := app.contentIdentity(w, r)
	if i == nil {
		return
	}
	if r.ParseForm() != nil {
		fail(w, errInput)
		return
	}
	id := chi.URLParam(r, "id")
	reply, err := app.getReply(id)
	if err != nil {
		fail(w, err)
		return
	}
	if reply.AuthorID != i.ID {
		fail(w, errForbidden)
		return
	}
	var v int
	app.db.QueryRow("SELECT version_number FROM replies WHERE id=?", id).Scan(&v)
	if v != integer(r.FormValue("version")) {
		fail(w, errConflict)
		return
	}
	err = app.applyOperation(operation{EventID: randomID(), ObjectID: id, Action: "delete-reply", CreatedAt: time.Now().Unix()}, v)
	if err != nil {
		fail(w, err)
		return
	}
	http.Redirect(w, r, "/p/"+pathID(reply.PostID), 303)
}
func (app *App) replyVisible(id, viewer string) bool {
	var postID string
	var n int
	err := app.db.QueryRow(`WITH RECURSIVE chain(id,parent_id,status,author_id) AS (
        SELECT id,parent_id,status,author_id FROM replies WHERE id=? UNION ALL SELECT r.id,r.parent_id,r.status,r.author_id FROM replies r JOIN chain c ON r.id=c.parent_id)
        SELECT count(*) FROM chain WHERE status<>'published'
        OR EXISTS(SELECT 1 FROM restrictions WHERE object_id=chain.id AND removed_at IS NULL)
        OR EXISTS(SELECT 1 FROM blocks WHERE (owner_id=? AND target_id=chain.author_id) OR (target_id=? AND owner_id=chain.author_id))
        OR NOT EXISTS(SELECT 1 FROM users u JOIN user_settings s ON s.user_id=u.id WHERE u.id=chain.author_id AND (u.status='active' OR (u.status IN ('deactivated','deleted') AND (s.retain_content=1 OR EXISTS(SELECT 1 FROM retained_objects ro WHERE ro.user_id=u.id AND ro.object_id=chain.id)))))`, id, viewer, viewer).Scan(&n)
	if err != nil || n > 0 {
		return false
	}
	if app.db.QueryRow("SELECT post_id FROM replies WHERE id=?", id).Scan(&postID) != nil {
		return false
	}
	return app.postVisible(postID, viewer)
}
func (app *App) draftsPage(w http.ResponseWriter, r *http.Request) {
	i := app.requireIdentity(w, r, false)
	if i == nil {
		return
	}
	rows, err := app.db.Query("SELECT id FROM drafts WHERE author_id=? AND updated_at>? ORDER BY updated_at DESC,id", i.ID, time.Now().Add(-30*24*time.Hour).Unix())
	if err != nil {
		fail(w, err)
		return
	}
	var ids []string
	for rows.Next() {
		var id string
		rows.Scan(&id)
		ids = append(ids, id)
	}
	rows.Close()
	body := pageHeading("DRAFTS", "私人草稿", "只有自己可见，最后保存 30 天后清理。", `<a class="btn btn-primary" href="/new">＋ 新建动态</a>`)
	for _, id := range ids {
		var object string
		var updated int64
		if err := app.db.QueryRow("SELECT object_id,updated_at FROM drafts WHERE id=? AND author_id=?", id, i.ID).Scan(&object, &updated); err != nil {
			fail(w, err)
			return
		}
		var draft draftBody
		if err := app.privateGet(object, i.ID, "draft", &draft); err != nil {
			fail(w, err)
			return
		}
		title := draft.Title
		if title == "" {
			title = "未命名草稿"
		}
		body += `<article class="panel"><h2><a href="/drafts/` + pathID(id) + `">` + esc(title) + `</a></h2><p>` + esc(markdownExcerpt(draft.Content, 100)) + `</p><p class="field-help">最后保存 ` + formatTime(time.Unix(updated, 0)) + `</p><div class="action-row"><a class="btn" href="/drafts/` + pathID(id) + `">继续编辑</a>` + formStart(r, "/api/v1/drafts/"+pathID(id)+"/delete") + `<button class="btn-danger">删除草稿</button></form></div></article>`
	}
	if len(ids) == 0 {
		body += emptyState("还没有私人草稿", "打开编辑器，写下内容后即可保存草稿。", "/new", "发布内容")
	}
	app.renderPage(w, r, "私人草稿", "drafts", body)
}
func (app *App) draftPage(w http.ResponseWriter, r *http.Request) {
	i := app.requireIdentity(w, r, false)
	if i == nil {
		return
	}
	id := chi.URLParam(r, "id")
	var v int
	var object string
	err := app.db.QueryRow("SELECT version_number,object_id FROM drafts WHERE id=? AND author_id=? AND updated_at>?", id, i.ID, time.Now().Add(-30*24*time.Hour).Unix()).Scan(&v, &object)
	var d draftBody
	if err == nil {
		err = app.privateGet(object, i.ID, "draft", &d)
	}
	if err != nil {
		fail(w, err)
		return
	}
	app.renderPage(w, r, "私人草稿", "editor", app.editorContent(r, "/api/v1/posts", id, v, d))
}
func (app *App) saveDraftHTTP(w http.ResponseWriter, r *http.Request) {
	i := app.contentIdentity(w, r)
	if i == nil {
		return
	}
	if r.ParseForm() != nil {
		fail(w, errInput)
		return
	}
	id := chi.URLParam(r, "id")
	d := draftBody{r.FormValue("title"), r.FormValue("content"), r.FormValue("community"), r.FormValue("license")}
	if !uuidRequest(id) || !checkText(d.Title, 200) || !checkText(d.Content, 50000) || !validLicense(d.License) {
		fail(w, errInput)
		return
	}
	object := id + ":" + randomID()
	if err := app.privatePut(object, i.ID, "draft", d, time.Now().Add(30*24*time.Hour).Unix()); err != nil {
		fail(w, err)
		return
	}
	v := integer(r.FormValue("version"))
	var res sql.Result
	var err error
	if v == 0 {
		res, err = app.db.Exec("INSERT INTO drafts(id,author_id,updated_at,object_id) VALUES(?,?,?,?) ON CONFLICT(id) DO NOTHING", id, i.ID, time.Now().Unix(), object)
	} else {
		res, err = app.db.Exec("UPDATE drafts SET object_id=?,version_number=version_number+1,updated_at=? WHERE id=? AND author_id=? AND version_number=?", object, time.Now().Unix(), id, i.ID, v)
	}
	if err == nil {
		n, _ := res.RowsAffected()
		if n != 1 {
			err = errConflict
		}
	}
	if err != nil {
		app.vault.Exec("DELETE FROM objects WHERE id=?", object)
		fail(w, err)
		return
	}
	if r.Header.Get("Accept") == "application/json" {
		respond(w, 200, map[string]any{"id": id, "version": v + 1, "message": "私人草稿已保存"})
	} else {
		http.Redirect(w, r, "/drafts/"+pathID(id), 303)
	}
}
func (app *App) deleteDraft(w http.ResponseWriter, r *http.Request) {
	i := app.requireIdentity(w, r, false)
	if i == nil {
		return
	}
	id := chi.URLParam(r, "id")
	res, err := app.db.Exec("DELETE FROM drafts WHERE id=? AND author_id=?", id, i.ID)
	if err != nil {
		fail(w, err)
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		fail(w, sql.ErrNoRows)
		return
	}
	app.vault.Exec("DELETE FROM objects WHERE owner_id=? AND kind='draft' AND id LIKE ?", i.ID, id+":%")
	http.Redirect(w, r, "/my/drafts", 303)
}
