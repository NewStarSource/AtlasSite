package atlas

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func testWalletBalance(t *testing.T, app *App, userID string) int64 {
	t.Helper()
	var balance int64
	if err := app.db.QueryRow("SELECT balance FROM wallets WHERE user_id=?", userID).Scan(&balance); err != nil {
		t.Fatal(err)
	}
	return balance
}

func TestPostRewardTipAndTransferAreIdempotent(t *testing.T) {
	app := coreApp(t)
	author := coreUser(t, app, "作者")
	supporter := coreUser(t, app, "支持者")
	publishFor(t, supporter, "支持者的动态", "用于获得投币星币")
	postRequest := randomID()
	post, err := app.publish("", author.owner, "一条动态", "动态正文", "reserved", postRequest)
	if err != nil {
		t.Fatal(err)
	}
	duplicate, err := app.publish("", author.owner, "一条动态", "动态正文", "reserved", postRequest)
	if err != nil || duplicate.ID != post.ID {
		t.Fatal("duplicate publication changed the post", err)
	}
	if got := testWalletBalance(t, app, author.owner); got != app.config.PostRewardCoins {
		t.Fatalf("post reward balance=%d want=%d", got, app.config.PostRewardCoins)
	}
	var rewards int
	if err = app.db.QueryRow("SELECT count(*) FROM wallet_transactions WHERE kind='post_reward' AND object_id=?", post.ID).Scan(&rewards); err != nil || rewards != 1 {
		t.Fatal("post reward was not exactly once", err, rewards)
	}

	tipID := randomID()
	tip := url.Values{"amount": {"4"}, "request_id": {tipID}}
	mustStatus(t, supporter.call("POST", "/api/v1/p/"+post.ID+"/tip", tip, true), 303)
	mustStatus(t, supporter.call("POST", "/api/v1/p/"+post.ID+"/tip", tip, true), 303)
	if got := testWalletBalance(t, app, supporter.owner); got != app.config.PostRewardCoins-4 {
		t.Fatalf("tipper balance=%d", got)
	}
	if got := testWalletBalance(t, app, author.owner); got != app.config.PostRewardCoins+4 {
		t.Fatalf("author balance=%d", got)
	}
	mustStatus(t, author.call("POST", "/api/v1/p/"+post.ID+"/tip", url.Values{"amount": {"1"}, "request_id": {randomID()}}, true), 400)
	mustStatus(t, supporter.call("POST", "/api/v1/p/"+post.ID+"/tip", url.Values{"amount": {"999"}, "request_id": {randomID()}}, true), 409)

	app.config.TradeDropBPS = 10_000
	transferID := randomID()
	transfer := url.Values{"recipient": {"作者"}, "amount": {"3"}, "request_id": {transferID}}
	first := supporter.call("POST", "/api/v1/wallet/transfers", transfer, true)
	mustStatus(t, first, 303)
	second := supporter.call("POST", "/api/v1/wallet/transfers", url.Values{"recipient": {"renamed"}, "amount": {"3"}, "request_id": {transferID}}, true)
	mustStatus(t, second, 303)
	if first.Header().Get("Location") != second.Header().Get("Location") || !strings.Contains(first.Header().Get("Location"), "drop=") {
		t.Fatal("transfer retry changed its collectible result", first.Header().Get("Location"), second.Header().Get("Location"))
	}
	if got := testWalletBalance(t, app, supporter.owner); got != app.config.PostRewardCoins-7 {
		t.Fatalf("transfer initiator balance=%d", got)
	}
	if got := testWalletBalance(t, app, author.owner); got != app.config.PostRewardCoins+7 {
		t.Fatalf("transfer recipient balance=%d", got)
	}
	var collectibleOwner string
	if err = app.db.QueryRow("SELECT owner_id FROM collectibles WHERE transaction_id=(SELECT id FROM wallet_transactions WHERE initiator_id=? AND request_id=?)", supporter.owner, transferID).Scan(&collectibleOwner); err != nil || collectibleOwner != supporter.owner {
		t.Fatal("trade drop not assigned to initiator", err, collectibleOwner)
	}
	coreUser(t, app, "作者")
	mustStatus(t, supporter.call("POST", "/api/v1/wallet/transfers", url.Values{"recipient": {"作者"}, "amount": {"1"}, "request_id": {randomID()}}, true), 409)
}

func TestFirstUseOnboardingUpdatesProfileAndImagePreference(t *testing.T) {
	app := coreApp(t)
	user := coreUser(t, app, "旧昵称")
	if _, err := app.db.Exec("UPDATE user_settings SET onboarding_profile_completed=0,onboarding_completed=0,keep_original_images=0 WHERE user_id=?", user.owner); err != nil {
		t.Fatal(err)
	}
	home := user.call("GET", "/", nil, true)
	mustStatus(t, home, 303)
	if home.Header().Get("Location") != "/onboarding/profile" {
		t.Fatal("new user did not enter onboarding", home.Header().Get("Location"))
	}
	profile := user.call("GET", "/onboarding/profile", nil, true)
	mustStatus(t, profile, 200)
	if !strings.Contains(profile.Body.String(), "个人资料插画") {
		t.Fatal("profile SVG missing")
	}
	mustStatus(t, user.call("POST", "/api/v1/onboarding/profile", url.Values{"alias": {"星图新用户"}}, true), 303)
	var alias string
	if err := app.db.QueryRow("SELECT alias FROM users WHERE id=?", user.owner).Scan(&alias); err != nil || alias != "星图新用户" {
		t.Fatal("onboarding profile was not saved", err, alias)
	}
	space := user.call("GET", "/onboarding/space", nil, true)
	mustStatus(t, space, 200)
	if !strings.Contains(space.Body.String(), "1 GB") || !strings.Contains(space.Body.String(), "WebP") {
		t.Fatal("space onboarding details missing")
	}
	mustStatus(t, user.call("POST", "/api/v1/onboarding/space", url.Values{"keep_original_images": {"1"}}, true), 303)
	var profileCompleted, completed, keepOriginal int
	if err := app.db.QueryRow("SELECT onboarding_profile_completed,onboarding_completed,keep_original_images FROM user_settings WHERE user_id=?", user.owner).Scan(&profileCompleted, &completed, &keepOriginal); err != nil || profileCompleted != 1 || completed != 1 || keepOriginal != 1 {
		t.Fatal("onboarding settings incomplete", err, profileCompleted, completed, keepOriginal)
	}
	mustStatus(t, user.call("GET", "/", nil, true), 200)
}

func TestMediaWebPAndPrivateOriginalQuota(t *testing.T) {
	app := coreApp(t)
	author, other := coreUser(t, app, "图片作者"), coreUser(t, app, "访客")
	imageData := gradientPNG(t)
	mediaID := uploadTestImage(t, app, author, imageData, false)
	response := author.call("GET", "/media/"+mediaID, nil, true)
	mustStatus(t, response, 200)
	if response.Header().Get("Content-Type") != "image/webp" {
		t.Fatal("display image was not converted to WebP", response.Header().Get("Content-Type"))
	}
	var encodedBytes int64
	if err := app.db.QueryRow("SELECT length(body)-28 FROM media WHERE id=?", mediaID).Scan(&encodedBytes); err != nil || encodedBytes >= int64(len(imageData)) {
		t.Fatal("WebP derivative was not smaller than the source", err, encodedBytes, len(imageData))
	}
	if usage, err := app.getSpaceUsage(author.owner); err != nil || usage.UsedBytes != 0 {
		t.Fatal("compressed image counted against quota", err, usage)
	}

	originalID := uploadTestImage(t, app, author, imageData, true)
	original := author.call("GET", "/media/"+originalID+"/original", nil, true)
	mustStatus(t, original, 200)
	if original.Header().Get("Content-Type") != "image/png" || !bytes.Equal(original.Body.Bytes(), imageData) {
		t.Fatal("retained original could not be downloaded")
	}
	mustStatus(t, other.call("GET", "/media/"+originalID+"/original", nil, true), 404)
	if usage, err := app.getSpaceUsage(author.owner); err != nil || usage.UsedBytes != int64(len(imageData)) {
		t.Fatal("original quota bytes incorrect", err, usage)
	}
	if _, err := app.db.Exec("UPDATE media SET quota_bytes=? WHERE id=?", spaceQuotaBytes, mediaID); err != nil {
		t.Fatal(err)
	}
	denied := uploadTestImage(t, app, author, imageData, true)
	if denied != "" {
		t.Fatal("over-quota upload was stored", denied)
	}
}

func uploadTestImage(t *testing.T, app *App, user *coreClient, data []byte, keepOriginal bool) string {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	file, err := writer.CreateFormFile("image", "sample.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = file.Write(data); err != nil {
		t.Fatal(err)
	}
	if err = writer.WriteField("license", "reserved"); err != nil {
		t.Fatal(err)
	}
	if keepOriginal {
		if err = writer.WriteField("keep_original", "1"); err != nil {
			t.Fatal(err)
		}
	}
	if err = writer.Close(); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest("POST", app.config.Origin+"/api/v1/media", &body)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Origin", app.config.Origin)
	request.Header.Set("X-CSRF-Token", user.csrf)
	for _, cookie := range user.cookies {
		request.AddCookie(cookie)
	}
	response := httptest.NewRecorder()
	app.Handler().ServeHTTP(response, request)
	if response.Code != 201 {
		if keepOriginal && response.Code == 413 {
			return ""
		}
		t.Fatalf("image upload status=%d body=%s", response.Code, response.Body.String())
	}
	var result struct {
		ID string `json:"id"`
	}
	if err = json.Unmarshal(response.Body.Bytes(), &result); err != nil || result.ID == "" {
		t.Fatal("upload response missing media id", err)
	}
	return result.ID
}

func gradientPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 256, 256))
	for y := 0; y < 256; y++ {
		for x := 0; x < 256; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: uint8((x + y) / 2), A: 255})
		}
	}
	var data bytes.Buffer
	if err := png.Encode(&data, img); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}
