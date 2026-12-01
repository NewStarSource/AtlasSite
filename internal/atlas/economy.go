package atlas

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

const spaceQuotaBytes int64 = 1 << 30

var (
	errInsufficientCoins  = errors.New("insufficient coins")
	errAmbiguousRecipient = errors.New("ambiguous recipient")
	errRecipientNotFound  = errors.New("recipient not found")
	errQuotaExceeded      = errors.New("space quota exceeded")
)

type walletTransactionResult struct {
	ID            string
	CollectibleID string
}

type spaceUsage struct {
	UsedBytes  int64 `json:"used_bytes"`
	QuotaBytes int64 `json:"quota_bytes"`
	Percent    int   `json:"percent"`
}

func (app *App) economyRoutes(router chi.Router) {
	router.Get("/account", app.accountPage)
	router.Get("/api/v1/me/space", app.spaceUsageAPI)
	router.Post("/api/v1/p/{id}/tip", app.tipPost)
	router.Post("/api/v1/wallet/transfers", app.transferCoins)
}

func (app *App) getSpaceUsage(userID string) (spaceUsage, error) {
	usage := spaceUsage{QuotaBytes: spaceQuotaBytes}
	err := app.db.QueryRow("SELECT COALESCE(SUM(quota_bytes),0) FROM media WHERE owner_id=? AND removed_at IS NULL", userID).Scan(&usage.UsedBytes)
	if err != nil {
		return spaceUsage{}, err
	}
	usage.Percent = int(usage.UsedBytes * 100 / usage.QuotaBytes)
	return usage, nil
}

func (app *App) spaceUsageAPI(w http.ResponseWriter, r *http.Request) {
	i := app.requireIdentity(w, r, false)
	if i == nil {
		return
	}
	usage, err := app.getSpaceUsage(i.ID)
	if err != nil {
		fail(w, err)
		return
	}
	respond(w, 200, usage)
}

func (app *App) accountPage(w http.ResponseWriter, r *http.Request) {
	i := app.requireIdentity(w, r, false)
	if i == nil {
		return
	}
	var balance int64
	if err := app.db.QueryRow("SELECT balance FROM wallets WHERE user_id=?", i.ID).Scan(&balance); err != nil {
		fail(w, err)
		return
	}
	usage, err := app.getSpaceUsage(i.ID)
	if err != nil {
		fail(w, err)
		return
	}
	body := pageHeading("ACCOUNT", "星图账户", "", "")
	if r.URL.Query().Get("transfer") == "complete" {
		message := "交易完成"
		if dropID := r.URL.Query().Get("drop"); dropID != "" {
			var title string
			if app.db.QueryRow("SELECT title FROM collectibles WHERE id=? AND owner_id=?", dropID, i.ID).Scan(&title) == nil {
				message += " · 获得 " + esc(title)
			}
		}
		body += `<p class="notice" role="status">` + message + `</p>`
	}
	body += `<section class="account-overview"><div><span class="field-help">星币余额</span><strong class="account-balance">` + strconv.FormatInt(balance, 10) + `</strong></div><div><span class="field-help">空间用量</span><strong>` + formatBytes(usage.UsedBytes) + ` / 1 GB · ` + strconv.Itoa(usage.Percent) + `%</strong><progress max="100" value="` + strconv.Itoa(min(usage.Percent, 100)) + `" aria-label="星图空间使用率"></progress></div></section>`
	body += `<section class="panel account-transfer"><h2>星币交易</h2>` + formStart(r, "/api/v1/wallet/transfers") + field("request_id", randomID()) + `<div class="account-field"><label for="transfer-recipient">收款人星图昵称</label><input id="transfer-recipient" name="recipient" required maxlength="64"></div><div class="account-field"><label for="transfer-amount">星币数量</label><input id="transfer-amount" name="amount" type="number" min="1" max="1000000" step="1" required></div><button class="btn btn-primary">转账</button></form></section>`
	body += `<section class="panel"><h2>星币明细</h2>` + app.walletLedger(i.ID) + `</section>`
	body += `<section class="panel"><h2>数字藏品</h2>` + app.collectibleList(i.ID) + `</section>`
	app.renderPage(w, r, "星图账户", "account", body)
}

func formatBytes(value int64) string {
	if value >= 1<<30 {
		return strconv.FormatFloat(float64(value)/(1<<30), 'f', 1, 64) + " GB"
	}
	if value >= 1<<20 {
		return strconv.FormatFloat(float64(value)/(1<<20), 'f', 0, 64) + " MB"
	}
	if value >= 1<<10 {
		return strconv.FormatFloat(float64(value)/(1<<10), 'f', 0, 64) + " KB"
	}
	return strconv.FormatInt(value, 10) + " B"
}

func (app *App) walletLedger(userID string) string {
	rows, err := app.db.Query(`
		SELECT t.kind,t.object_id,l.amount,t.created_at
		FROM wallet_ledger l JOIN wallet_transactions t ON t.id=l.transaction_id
		WHERE l.user_id=? ORDER BY l.created_at DESC,l.id DESC LIMIT 20`, userID)
	if err != nil {
		return `<p>星币明细暂时不可用。</p>`
	}
	defer rows.Close()
	body := `<div class="ledger-list">`
	count := 0
	for rows.Next() {
		var kind, objectID string
		var amount, created int64
		if rows.Scan(&kind, &objectID, &amount, &created) != nil {
			return `<p>星币明细暂时不可用。</p>`
		}
		count++
		label, target := ledgerLabel(kind, amount), ""
		if kind == "post_tip" && objectID != "" {
			target = `/p/` + pathID(objectID)
		}
		sign := "+"
		if amount < 0 {
			sign = "−"
			amount = -amount
		}
		entry := `<div class="ledger-entry"><div><strong>` + label + `</strong><time class="muted">` + formatTime(time.Unix(created, 0)) + `</time></div><span class="ledger-amount">` + sign + strconv.FormatInt(amount, 10) + ` 星币</span></div>`
		if target != "" {
			entry = `<a class="ledger-entry" href="` + target + `">` + strings.TrimPrefix(strings.TrimSuffix(entry, `</div>`), `<div class="ledger-entry">`) + `</a>`
		}
		body += entry
	}
	if err = rows.Err(); err != nil {
		return `<p>星币明细暂时不可用。</p>`
	}
	if count == 0 {
		return `<p class="muted">暂无记录</p>`
	}
	return body + `</div>`
}

func ledgerLabel(kind string, amount int64) string {
	switch kind {
	case "post_reward":
		return "发帖奖励"
	case "post_tip":
		if amount < 0 {
			return "投给帖子"
		}
		return "帖子收到星币"
	case "transfer":
		if amount < 0 {
			return "星币转出"
		}
		return "收到星币"
	default:
		return "星币变动"
	}
}

func (app *App) collectibleList(userID string) string {
	rows, err := app.db.Query("SELECT title,created_at FROM collectibles WHERE owner_id=? ORDER BY created_at DESC,id DESC LIMIT 30", userID)
	if err != nil {
		return `<p>数字藏品暂时不可用。</p>`
	}
	defer rows.Close()
	body := `<div class="collectible-list">`
	count := 0
	for rows.Next() {
		var title string
		var created int64
		if rows.Scan(&title, &created) != nil {
			return `<p>数字藏品暂时不可用。</p>`
		}
		count++
		body += `<div class="collectible-item"><strong>` + esc(title) + `</strong><time class="muted">` + formatTime(time.Unix(created, 0)) + `</time></div>`
	}
	if err = rows.Err(); err != nil {
		return `<p>数字藏品暂时不可用。</p>`
	}
	if count == 0 {
		return `<p class="muted">暂无藏品</p>`
	}
	return body + `</div>`
}

func (app *App) tipPost(w http.ResponseWriter, r *http.Request) {
	i := app.contentIdentity(w, r)
	if i == nil || !app.rateLimit(w, r, i.ID, 80) {
		return
	}
	if r.ParseForm() != nil {
		fail(w, errInput)
		return
	}
	amount, err := strconv.ParseInt(r.FormValue("amount"), 10, 64)
	requestID := r.FormValue("request_id")
	if err != nil || amount < 1 || amount > 1_000_000 || !uuidRequest(requestID) {
		fail(w, errInput)
		return
	}
	result, err := app.recordPostTip(r.Context(), i.ID, chi.URLParam(r, "id"), amount, requestID)
	if err != nil {
		fail(w, err)
		return
	}
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		respond(w, 200, map[string]any{"transaction_id": result.ID, "amount": amount})
		return
	}
	http.Redirect(w, r, "/p/"+pathID(chi.URLParam(r, "id"))+"?tip=complete#tip-form", http.StatusSeeOther)
}

func (app *App) transferCoins(w http.ResponseWriter, r *http.Request) {
	i := app.contentIdentity(w, r)
	if i == nil || !app.rateLimit(w, r, i.ID, 40) {
		return
	}
	if r.ParseForm() != nil {
		fail(w, errInput)
		return
	}
	amount, err := strconv.ParseInt(r.FormValue("amount"), 10, 64)
	requestID := r.FormValue("request_id")
	if err != nil || amount < 1 || amount > 1_000_000 || !uuidRequest(requestID) {
		fail(w, errInput)
		return
	}
	result, err := app.recordTransfer(r.Context(), i.ID, strings.TrimSpace(r.FormValue("recipient")), amount, requestID)
	if err != nil {
		fail(w, err)
		return
	}
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		respond(w, 200, map[string]any{"transaction_id": result.ID, "collectible_id": result.CollectibleID})
		return
	}
	location := "/account?transfer=complete"
	if result.CollectibleID != "" {
		location += "&drop=" + url.QueryEscape(result.CollectibleID)
	}
	http.Redirect(w, r, location, http.StatusSeeOther)
}

func (app *App) recordPostTip(ctx context.Context, senderID, postID string, amount int64, requestID string) (walletTransactionResult, error) {
	tx, err := app.db.BeginTx(ctx, nil)
	if err != nil {
		return walletTransactionResult{}, err
	}
	defer tx.Rollback()
	if existing, found, findErr := findExistingTransaction(tx, senderID, "post_tip", amount, postID, requestID); findErr != nil {
		return walletTransactionResult{}, findErr
	} else if found {
		return existing, nil
	}
	var authorID string
	if err = tx.QueryRow("SELECT p.author_id FROM posts p WHERE p.id=? AND "+visiblePostSQL, postID).Scan(&authorID); err != nil {
		return walletTransactionResult{}, err
	}
	if authorID == senderID {
		return walletTransactionResult{}, errInput
	}
	result, err := app.applyWalletTransaction(tx, senderID, authorID, "post_tip", amount, postID, requestID, false)
	if err != nil {
		return walletTransactionResult{}, err
	}
	if err = tx.Commit(); err != nil {
		return walletTransactionResult{}, err
	}
	return result, nil
}

func (app *App) recordTransfer(ctx context.Context, senderID, recipientAlias string, amount int64, requestID string) (walletTransactionResult, error) {
	if recipientAlias == "" || !checkText(recipientAlias, 64) {
		return walletTransactionResult{}, errInput
	}
	tx, err := app.db.BeginTx(ctx, nil)
	if err != nil {
		return walletTransactionResult{}, err
	}
	defer tx.Rollback()
	if existing, found, findErr := findExistingTransaction(tx, senderID, "transfer", amount, "", requestID); findErr != nil {
		return walletTransactionResult{}, findErr
	} else if found {
		return existing, nil
	}
	rows, err := tx.Query("SELECT id FROM users WHERE alias=? AND status='active' ORDER BY id LIMIT 2", recipientAlias)
	if err != nil {
		return walletTransactionResult{}, err
	}
	var recipients []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return walletTransactionResult{}, err
		}
		recipients = append(recipients, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return walletTransactionResult{}, err
	}
	if len(recipients) == 0 {
		return walletTransactionResult{}, errRecipientNotFound
	}
	if len(recipients) != 1 {
		return walletTransactionResult{}, errAmbiguousRecipient
	}
	if recipients[0] == senderID {
		return walletTransactionResult{}, errInput
	}
	result, err := app.applyWalletTransaction(tx, senderID, recipients[0], "transfer", amount, "", requestID, true)
	if err != nil {
		return walletTransactionResult{}, err
	}
	if err = tx.Commit(); err != nil {
		return walletTransactionResult{}, err
	}
	return result, nil
}

func (app *App) awardPost(tx *sql.Tx, authorID, postID string, createdAt int64) error {
	_, err := app.applyWalletTransaction(tx, authorID, authorID, "post_reward", app.config.PostRewardCoins, postID, "post:"+postID, false)
	return err
}

func findExistingTransaction(tx *sql.Tx, initiatorID, kind string, amount int64, objectID, requestID string) (walletTransactionResult, bool, error) {
	var result walletTransactionResult
	var storedKind, storedObject string
	var storedAmount int64
	err := tx.QueryRow("SELECT id,kind,amount,object_id FROM wallet_transactions WHERE initiator_id=? AND request_id=?", initiatorID, requestID).Scan(&result.ID, &storedKind, &storedAmount, &storedObject)
	if err == sql.ErrNoRows {
		return walletTransactionResult{}, false, nil
	}
	if err != nil {
		return walletTransactionResult{}, false, err
	}
	if storedKind != kind || storedAmount != amount || storedObject != objectID {
		return walletTransactionResult{}, false, errConflict
	}
	_ = tx.QueryRow("SELECT id FROM collectibles WHERE transaction_id=?", result.ID).Scan(&result.CollectibleID)
	return result, true, nil
}

func (app *App) applyWalletTransaction(tx *sql.Tx, initiatorID, recipientID, kind string, amount int64, objectID, requestID string, checkDrop bool) (walletTransactionResult, error) {
	var existingID, existingRecipient, existingKind, existingObject string
	var existingAmount int64
	err := tx.QueryRow("SELECT id,recipient_id,kind,amount,object_id FROM wallet_transactions WHERE initiator_id=? AND request_id=?", initiatorID, requestID).Scan(&existingID, &existingRecipient, &existingKind, &existingAmount, &existingObject)
	if err == nil {
		if existingRecipient != recipientID || existingKind != kind || existingAmount != amount || existingObject != objectID {
			return walletTransactionResult{}, errConflict
		}
		var collectibleID string
		_ = tx.QueryRow("SELECT id FROM collectibles WHERE transaction_id=?", existingID).Scan(&collectibleID)
		return walletTransactionResult{ID: existingID, CollectibleID: collectibleID}, nil
	}
	if err != sql.ErrNoRows {
		return walletTransactionResult{}, err
	}
	if amount <= 0 || initiatorID == "" || recipientID == "" || requestID == "" {
		return walletTransactionResult{}, errInput
	}
	if initiatorID == recipientID && kind != "post_reward" {
		return walletTransactionResult{}, errInput
	}
	for _, userID := range []string{initiatorID, recipientID} {
		var status string
		if err = tx.QueryRow("SELECT status FROM users WHERE id=?", userID).Scan(&status); err != nil {
			return walletTransactionResult{}, err
		}
		if status != "active" {
			return walletTransactionResult{}, errForbidden
		}
		if _, err = tx.Exec("INSERT OR IGNORE INTO wallets(user_id,balance,updated_at) VALUES(?,0,?)", userID, time.Now().Unix()); err != nil {
			return walletTransactionResult{}, err
		}
	}
	transactionID := randomID()
	createdAt := time.Now().Unix()
	if _, err = tx.Exec("INSERT INTO wallet_transactions(id,initiator_id,recipient_id,kind,amount,object_id,request_id,created_at) VALUES(?,?,?,?,?,?,?,?)", transactionID, initiatorID, recipientID, kind, amount, objectID, requestID, createdAt); err != nil {
		return walletTransactionResult{}, err
	}
	if initiatorID == recipientID {
		if _, err = tx.Exec("UPDATE wallets SET balance=balance+?,updated_at=? WHERE user_id=?", amount, createdAt, initiatorID); err != nil {
			return walletTransactionResult{}, err
		}
		if _, err = tx.Exec("INSERT INTO wallet_ledger(id,transaction_id,user_id,amount,created_at) VALUES(?,?,?,?,?)", randomID(), transactionID, initiatorID, amount, createdAt); err != nil {
			return walletTransactionResult{}, err
		}
	} else {
		result, updateErr := tx.Exec("UPDATE wallets SET balance=balance-?,updated_at=? WHERE user_id=? AND balance>=?", amount, createdAt, initiatorID, amount)
		if updateErr != nil {
			return walletTransactionResult{}, updateErr
		}
		changed, _ := result.RowsAffected()
		if changed != 1 {
			return walletTransactionResult{}, errInsufficientCoins
		}
		if _, err = tx.Exec("UPDATE wallets SET balance=balance+?,updated_at=? WHERE user_id=?", amount, createdAt, recipientID); err != nil {
			return walletTransactionResult{}, err
		}
		if _, err = tx.Exec("INSERT INTO wallet_ledger(id,transaction_id,user_id,amount,created_at) VALUES(?,?,?,?,?),(?,?,?,?,?)", randomID(), transactionID, initiatorID, -amount, createdAt, randomID(), transactionID, recipientID, amount, createdAt); err != nil {
			return walletTransactionResult{}, err
		}
	}
	if kind == "post_tip" {
		if _, err = tx.Exec("INSERT OR IGNORE INTO notifications(id,user_id,kind,object_id,post_id,created_at) VALUES(?,?,'coin_tip',?,?,?)", randomID(), recipientID, transactionID, objectID, createdAt); err != nil {
			return walletTransactionResult{}, err
		}
	}
	result := walletTransactionResult{ID: transactionID}
	if checkDrop && app.config.TradeDropBPS > 0 {
		roll, randomErr := rand.Int(rand.Reader, big.NewInt(10_000))
		if randomErr != nil {
			return walletTransactionResult{}, randomErr
		}
		if int(roll.Int64()) < app.config.TradeDropBPS {
			result.CollectibleID = randomID()
			title := "星图碎片 #" + strings.ToUpper(strings.ReplaceAll(result.CollectibleID[:6], "-", ""))
			if _, err = tx.Exec("INSERT INTO collectibles(id,owner_id,transaction_id,title,created_at) VALUES(?,?,?,?,?)", result.CollectibleID, initiatorID, transactionID, title, createdAt); err != nil {
				return walletTransactionResult{}, err
			}
		}
	}
	return result, nil
}
