package atlas

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

func teamMember(t *testing.T, app *App, c *coreClient, role string) {
	t.Helper()
	_, err := app.db.Exec("INSERT INTO team_members(user_id,role,authority,expires_at,version,updated_at) VALUES(?,?,?,?,1,unixepoch())",
		c.owner, role, "合成授权", time.Now().Add(24*time.Hour).Unix())
	if err != nil {
		t.Fatal(err)
	}
}

func submitCase(t *testing.T, c *coreClient, kind, objectID, detail string) string {
	t.Helper()
	values := url.Values{"kind": {kind}, "detail": {detail}, "request_id": {randomID()}}
	if objectID != "" {
		values.Set("object_id", objectID)
	}
	mustStatus(t, c.call("POST", "/api/v1/cases", values, true), 200)
	var id string
	if err := c.app.db.QueryRow("SELECT id FROM cases WHERE user_id=? ORDER BY received_at DESC LIMIT 1", c.owner).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func insertCase(t *testing.T, app *App, id, kind string, user, subject, object, parent string, conflict int, status, decision, reviewer string, due int64) {
	t.Helper()
	_, err := app.db.Exec(`INSERT INTO cases(id,request_id,user_id,subject_id,kind,object_id,parent_id,status,received_at,due_at,closed_at,decision,reviewer,conflict)
		VALUES(?,?,?,?,?,?,?,?,?,?,NULL,?,?,?)`,
		id, randomID(), nullable(user), nullable(subject), kind, object, nullable(parent), status, time.Now().Unix(), due, decision, reviewer, conflict)
	if err != nil {
		t.Fatal(err)
	}
}

func TestAdminCaseQueueHidesEvidence(t *testing.T) {
	app := coreApp(t)
	admin := coreUser(t, app, "lixx")
	if err := app.BootstrapAdmin("lixx"); err != nil {
		t.Fatal(err)
	}
	member := coreUser(t, app, "团队成员")
	teamMember(t, app, member, "member")
	author := coreUser(t, app, "被举报者")
	reporter := coreUser(t, app, "举报人")

	post := publishFor(t, author, "被举报的内容", "正文")
	const secret = "机密证据-1122"
	id := submitCase(t, reporter, "report", post, secret)

	anon := &coreClient{app: app}
	mustStatus(t, anon.call("GET", "/admin/cases", nil, false), 401)
	mustStatus(t, reporter.call("GET", "/admin/cases", nil, true), 403)
	mustStatus(t, reporter.call("GET", "/admin/cases/"+id, nil, true), 403)

	list := admin.call("GET", "/admin/cases", nil, true)
	mustStatus(t, list, 200)
	page := list.Body.String()
	if !strings.Contains(page, "内容举报") {
		t.Fatal("list missing case kind")
	}
	if strings.Contains(page, secret) {
		t.Fatal("case list leaked report body")
	}

	detail := admin.call("GET", "/admin/cases/"+id, nil, true)
	mustStatus(t, detail, 200)
	body := detail.Body.String()
	if !strings.Contains(body, "案件编号") || !strings.Contains(body, "原始材料不在网页展示") {
		t.Fatal("detail missing required sections")
	}
	if strings.Contains(body, secret) {
		t.Fatal("case detail leaked report body")
	}
	mustStatus(t, member.call("GET", "/admin/cases", nil, true), 200)
}

func TestAdminCaseResolveRestrictsAndIsIdempotent(t *testing.T) {
	app := coreApp(t)
	admin := coreUser(t, app, "lixx")
	if err := app.BootstrapAdmin("lixx"); err != nil {
		t.Fatal(err)
	}
	author := coreUser(t, app, "作者")
	reporter := coreUser(t, app, "举报人")
	post := publishFor(t, author, "待处理内容", "正文")
	id := submitCase(t, reporter, "report", post, "合成证据")

	values := url.Values{"state": {"received"}, "decision": {"restricted"}, "reason": {"合成理由：违反社群规则"}, "confirm": {"reviewed"}}
	mustStatus(t, admin.call("POST", "/admin/cases/"+id+"/resolve", values, true), 303)

	var status, decision, reviewer string
	if err := app.db.QueryRow("SELECT status,decision,reviewer FROM cases WHERE id=?", id).Scan(&status, &decision, &reviewer); err != nil {
		t.Fatal(err)
	}
	if status != "resolved" || decision != "restricted" || reviewer != "lixx" {
		t.Fatalf("case state = %s/%s/%s", status, decision, reviewer)
	}
	var restrictions int
	if err := app.db.QueryRow("SELECT count(*) FROM restrictions WHERE object_id=? AND removed_at IS NULL", post).Scan(&restrictions); err != nil || restrictions != 1 {
		t.Fatalf("restriction missing: %d %v", restrictions, err)
	}
	var audits int
	if err := app.db.QueryRow("SELECT count(*) FROM management_events WHERE object_id=? AND action='case-resolve'", id).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("audit missing: %d %v", audits, err)
	}
	var notified int
	if err := app.db.QueryRow("SELECT count(*) FROM notifications WHERE user_id=? AND kind='case-result'", reporter.owner).Scan(&notified); err != nil || notified != 1 {
		t.Fatalf("notification missing: %d %v", notified, err)
	}
	// The restricted post is gone from public view.
	mustStatus(t, (&coreClient{app: app}).call("GET", "/p/"+post, nil, false), 404)
	// A stale form cannot resolve twice.
	mustStatus(t, admin.call("POST", "/admin/cases/"+id+"/resolve", values, true), 409)
}

func TestAdminCaseConflictAndAppealRules(t *testing.T) {
	app := coreApp(t)
	admin := coreUser(t, app, "lixx")
	if err := app.BootstrapAdmin("lixx"); err != nil {
		t.Fatal(err)
	}
	reporter := coreUser(t, app, "举报人")
	other := coreUser(t, app, "另一人")

	conflictID := randomID()
	insertCase(t, app, conflictID, "report", reporter.owner, "", "", "", 1, "received", "", "", time.Now().Add(time.Hour).Unix())
	dismiss := url.Values{"state": {"received"}, "decision": {"dismissed"}, "reason": {"合成理由"}, "confirm": {"reviewed"}}
	mustStatus(t, admin.call("POST", "/admin/cases/"+conflictID+"/resolve", dismiss, true), 403)
	transfer := url.Values{"state": {"received"}, "decision": {"needs-independent-review"}, "reason": {"利益冲突，移交复核"}, "confirm": {"reviewed"}}
	mustStatus(t, admin.call("POST", "/admin/cases/"+conflictID+"/resolve", transfer, true), 303)
	var status string
	var closed []byte
	if err := app.db.QueryRow("SELECT status,closed_at FROM cases WHERE id=?", conflictID).Scan(&status, &closed); err != nil {
		t.Fatal(err)
	}
	if status != "waiting_independent_review" || closed != nil {
		t.Fatalf("transfer state = %s closed=%v", status, closed)
	}

	selfID := randomID()
	insertCase(t, app, selfID, "report", admin.owner, "", "", "", 0, "received", "", "", time.Now().Add(time.Hour).Unix())
	mustStatus(t, admin.call("POST", "/admin/cases/"+selfID+"/resolve", dismiss, true), 403)

	parentID := randomID()
	parentPost := publishFor(t, other, "原被限制内容", "正文")
	insertCase(t, app, parentID, "report", reporter.owner, other.owner, parentPost, "", 0, "resolved", "restricted", "someone", time.Now().Add(-time.Hour).Unix())
	appealID := randomID()
	insertCase(t, app, appealID, "appeal", reporter.owner, "", "", parentID, 0, "received", "", "", time.Now().Add(time.Hour).Unix())
	release := url.Values{"state": {"received"}, "decision": {"released"}, "reason": {"合成理由：限制有误"}, "confirm": {"reviewed"}}
	mustStatus(t, admin.call("POST", "/admin/cases/"+appealID+"/resolve", release, true), 303)

	parent2 := randomID()
	insertCase(t, app, parent2, "report", reporter.owner, other.owner, parentPost, "", 0, "resolved", "restricted", "lixx", time.Now().Add(-time.Hour).Unix())
	appeal2 := randomID()
	insertCase(t, app, appeal2, "appeal", reporter.owner, "", "", parent2, 0, "received", "", "", time.Now().Add(time.Hour).Unix())
	mustStatus(t, admin.call("POST", "/admin/cases/"+appeal2+"/resolve", release, true), 403)
}

func TestAdminCaseListFiltersAndOverdue(t *testing.T) {
	app := coreApp(t)
	admin := coreUser(t, app, "lixx")
	if err := app.BootstrapAdmin("lixx"); err != nil {
		t.Fatal(err)
	}
	reporter := coreUser(t, app, "举报人")

	overdue := randomID()
	insertCase(t, app, overdue, "emergency", reporter.owner, "", "", "", 0, "received", "", "", time.Now().Add(-2*time.Hour).Unix())
	resolved := randomID()
	insertCase(t, app, resolved, "report", reporter.owner, "", "", "", 0, "resolved", "dismissed", "lixx", time.Now().Add(time.Hour).Unix())

	open := admin.call("GET", "/admin/cases", nil, true)
	if !strings.Contains(open.Body.String(), "超期") {
		t.Fatal("overdue marker missing")
	}
	if strings.Contains(open.Body.String(), resolved[:8]) {
		t.Fatal("resolved case should be hidden from the open queue")
	}
	all := admin.call("GET", "/admin/cases?state=all", nil, true)
	mustStatus(t, all, 200)
	if !strings.Contains(all.Body.String(), resolved[:8]) {
		t.Fatal("resolved case missing from the full list")
	}
}
