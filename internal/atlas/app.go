package atlas

import (
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	_ "modernc.org/sqlite"
)

//go:embed page.html
var pageHTML string

//go:embed 001_init.sql
var schema string

//go:embed 002_identity.sql
var identitySchema string

//go:embed 003_communities.sql
var communitiesSchema string

//go:embed 004_posts.sql
var postsSchema string

//go:embed 005_user_activity.sql
var userActivitySchema string

//go:embed 006_core.sql
var coreSchema string

//go:embed 007_management.sql
var managementSchema string

//go:embed 008_community_tools.sql
var communityToolsSchema string

//go:embed 009_tool_collaborators.sql
var toolCollaboratorsSchema string

//go:embed 010_wiki.sql
var wikiSchema string

//go:embed 011_wiki_review.sql
var wikiReviewSchema string

//go:embed 012_economy_media.sql
var economyMediaSchema string

//go:embed 013_atlas_accounts.sql
var atlasAccountsSchema string

const currentSchema = 13

type Config struct {
	WikiEnabled          bool     `json:"wiki_enabled,omitempty"`
	TrustedProxies       []string `json:"trusted_proxies,omitempty"`
	SupportURL           string   `json:"support_url,omitempty"`
	PostRewardCoins      int64    `json:"post_reward_coins,omitempty"`
	TradeDropBPS         int      `json:"trade_drop_bps,omitempty"`
	AtlasAccountsEnabled bool     `json:"atlas_accounts_enabled,omitempty"`
	Mode                 string   `json:"mode"`
	Address              string   `json:"address"`
	Origin               string   `json:"origin"`
	AccountOrigin        string   `json:"account_origin"`
	Database             string   `json:"database"`
	OIDCSecretFile       string   `json:"oidc_secret_file"`
	CSRFKeyFile          string   `json:"csrf_key_file"`
	VaultDatabase        string   `json:"vault_database"`
	VaultKeyFile         string   `json:"vault_key_file"`
	BackupDirectory      string   `json:"backup_directory"`
	BackupKeyFile        string   `json:"backup_key_file"`
	OpsJournalFile       string   `json:"ops_journal_file"`
	WriteUntil           string   `json:"write_until,omitempty"`
}

func (config Config) Validate() error {
	if err := validateTransport(config.Mode, config.Address, config.Origin, config.TrustedProxies); err != nil {
		return err
	}
	if config.AccountOrigin != "" {
		if err := validateOrigin(config.AccountOrigin, config.secure()); err != nil {
			return err
		}
	}
	if config.OIDCSecretFile != "" && config.AccountOrigin == "" {
		return errors.New("配置 OIDC 时必须设置 account_origin")
	}
	if config.secure() && config.CSRFKeyFile == "" {
		return errors.New("生产必须配置 CSRF 密钥")
	}
	if config.SupportURL != "" && !safeSource(config.SupportURL) {
		return errors.New("support_url 必须使用 HTTP 或 HTTPS")
	}
	if config.Database == "" || strings.ContainsAny(config.Database, "?\x00") {
		return errors.New("database 配置无效")
	}
	if config.OIDCSecretFile != "" && config.CSRFKeyFile == "" {
		return errors.New("配置 OIDC 时必须提供 CSRF 密钥")
	}
	if config.WriteUntil != "" {
		if _, err := time.Parse(time.RFC3339, config.WriteUntil); err != nil {
			return errors.New("write_until 必须为包含时区的 RFC3339 时间")
		}
	}
	if config.PostRewardCoins < 0 || config.PostRewardCoins > 1_000_000 {
		return errors.New("post_reward_coins 配置无效")
	}
	if config.TradeDropBPS < 0 || config.TradeDropBPS > 10_000 {
		return errors.New("trade_drop_bps 配置无效")
	}
	return nil
}

func (config Config) withEconomyDefaults() Config {
	if config.PostRewardCoins == 0 {
		config.PostRewardCoins = 10
	}
	if config.TradeDropBPS == 0 {
		config.TradeDropBPS = 100
	}
	return config
}
func LoadConfig(filename string) (Config, error) {
	var config Config
	content, err := os.ReadFile(filename)
	if err != nil {
		return config, errors.New("缺少配置，先运行 init-dev")
	}
	if err = json.Unmarshal(content, &config); err != nil {
		return config, errors.New("配置 JSON 无效")
	}
	return config, config.Validate()
}
func InitDevelopment() error {
	if err := os.MkdirAll(".local", 0700); err != nil {
		return err
	}
	config := Config{Mode: "development", Address: "127.0.0.1:4200", Origin: "http://127.0.0.1:4200", AccountOrigin: "http://127.0.0.1:4100", Database: ".local/development.db", PostRewardCoins: 10, TradeDropBPS: 100, AtlasAccountsEnabled: true}
	content, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return err
	}
	file, err := os.OpenFile(".local/development.json", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = file.Write(content)
	closeErr := file.Close()
	if err != nil {
		return err
	}
	return closeErr
}

type App struct {
	db                *sql.DB
	config            Config
	page              *template.Template
	secret            string
	csrfKey           []byte
	httpClient        *http.Client
	syncMu            sync.Mutex
	vault             *sql.DB
	vaultKey          []byte
	opsMu             sync.Mutex
	jobsMu            sync.Mutex
	lastCleanup       int64
	lastBackup        int64
	lastBackupAttempt int64
}

func New(config Config) (*App, error) {
	config = config.withEconomyDefaults()
	if err := config.Validate(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(config.Database), 0700); err != nil {
		return nil, err
	}
	database, err := sql.Open("sqlite", config.Database+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(2000)&_pragma=synchronous(FULL)&_pragma=journal_mode(WAL)&_pragma=secure_delete(ON)")
	if err != nil {
		return nil, err
	}
	database.SetMaxOpenConns(1)
	transaction, err := database.Begin()
	if err != nil {
		database.Close()
		return nil, err
	}
	if _, err = transaction.Exec(schema); err != nil {
		transaction.Rollback()
		database.Close()
		return nil, err
	}
	var version int
	if err = transaction.QueryRow("SELECT max(version) FROM schema_migrations").Scan(&version); err != nil || version < 1 || version > currentSchema {
		transaction.Rollback()
		database.Close()
		return nil, errors.New("unsupported schema version")
	}
	if version == 1 {
		if _, err = transaction.Exec(identitySchema); err != nil {
			transaction.Rollback()
			database.Close()
			return nil, err
		}
	}
	if version < 3 {
		if _, err = transaction.Exec(communitiesSchema); err != nil {
			transaction.Rollback()
			database.Close()
			return nil, err
		}
	}
	if version < 4 {
		if _, err = transaction.Exec(postsSchema); err != nil {
			transaction.Rollback()
			database.Close()
			return nil, err
		}
	}
	if version < 5 {
		if _, err = transaction.Exec(userActivitySchema); err != nil {
			transaction.Rollback()
			database.Close()
			return nil, err
		}
	}
	if version < 6 {
		if _, err = transaction.Exec(coreSchema); err != nil {
			transaction.Rollback()
			database.Close()
			return nil, err
		}
	}
	if version < 7 {
		if _, err = transaction.Exec(managementSchema); err != nil {
			transaction.Rollback()
			database.Close()
			return nil, err
		}
	}
	if version < 8 {
		if _, err = transaction.Exec(communityToolsSchema); err != nil {
			transaction.Rollback()
			database.Close()
			return nil, err
		}
	}
	if version < 9 {
		if _, err = transaction.Exec(toolCollaboratorsSchema); err != nil {
			transaction.Rollback()
			database.Close()
			return nil, err
		}
	}
	if version < 10 {
		if _, err = transaction.Exec(wikiSchema); err != nil {
			transaction.Rollback()
			database.Close()
			return nil, err
		}
	}
	if version < 11 {
		if _, err = transaction.Exec(wikiReviewSchema); err != nil {
			transaction.Rollback()
			database.Close()
			return nil, err
		}
	}
	if version < 12 {
		if _, err = transaction.Exec(economyMediaSchema); err != nil {
			transaction.Rollback()
			database.Close()
			return nil, err
		}
	}
	if version < 13 {
		if _, err = transaction.Exec(atlasAccountsSchema); err != nil {
			transaction.Rollback()
			database.Close()
			return nil, err
		}
	}
	accountsEnabled := "false"
	if config.AtlasAccountsEnabled {
		accountsEnabled = "true"
	}
	if _, err = transaction.Exec("INSERT OR IGNORE INTO app_settings(key,value) VALUES('atlas_accounts_enabled',?)", accountsEnabled); err != nil {
		transaction.Rollback()
		database.Close()
		return nil, err
	}
	if _, err = transaction.Exec("INSERT OR IGNORE INTO app_settings(key,value) VALUES('accounts_oobe_complete','false')"); err != nil {
		transaction.Rollback()
		database.Close()
		return nil, err
	}
	if err = transaction.Commit(); err != nil {
		database.Close()
		return nil, err
	}
	var foreignKeys, synchronous, busy int
	var journal string
	for query, target := range map[string]any{"PRAGMA foreign_keys": &foreignKeys, "PRAGMA synchronous": &synchronous, "PRAGMA busy_timeout": &busy, "PRAGMA journal_mode": &journal} {
		if err = database.QueryRow(query).Scan(target); err != nil {
			database.Close()
			return nil, err
		}
	}
	if foreignKeys != 1 || synchronous != 2 || busy != 2000 || journal != "wal" {
		database.Close()
		return nil, errors.New("sqlite safety settings unavailable")
	}
	if err = restrictPath(config.Database, false); err != nil {
		database.Close()
		return nil, err
	}
	page, err := template.New("page").Parse(pageHTML)
	if err != nil {
		database.Close()
		return nil, err
	}
	app := &App{db: database, config: config, page: page, httpClient: &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(request *http.Request, via []*http.Request) error { return http.ErrUseLastResponse }}}
	if config.OIDCSecretFile != "" {
		secret, secretErr := os.ReadFile(config.OIDCSecretFile)
		if secretErr != nil || len(secret) != 43 {
			database.Close()
			return nil, errors.New("OIDC 密钥不可用")
		}
		if err = restrictPath(config.OIDCSecretFile, false); err != nil {
			database.Close()
			return nil, err
		}
		app.secret = string(secret)
	}
	if config.CSRFKeyFile != "" {
		key, keyErr := os.ReadFile(config.CSRFKeyFile)
		if keyErr != nil || len(key) != 32 {
			database.Close()
			return nil, errors.New("CSRF 密钥不可用")
		}
		if err = restrictPath(config.CSRFKeyFile, false); err != nil {
			database.Close()
			return nil, err
		}
		app.csrfKey = key
	}
	if len(app.csrfKey) == 0 {
		app.csrfKey, err = restrictedKey(config.Database + ".csrf.key")
		if err != nil {
			app.Close()
			return nil, err
		}
	}
	if config.secure() && app.secret == "" {
		enabled, settingErr := app.localAccountsEnabled()
		if settingErr != nil || !enabled {
			app.Close()
			return nil, errors.New("生产需启用星图独立账户或配置新星 OIDC")
		}
	}
	if err := app.initVault(); err != nil {
		app.Close()
		return nil, err
	}
	if err := app.reconcileJournal(); err != nil {
		app.Close()
		return nil, err
	}
	return app, nil
}
func (app *App) Close() error {
	if app.vault != nil {
		app.vault.Close()
	}
	return app.db.Close()
}
func respond(writer http.ResponseWriter, status int, value any) {
	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(value)
}
func (app *App) Handler() http.Handler { return app.transport(app.baseHandler()) }
func (app *App) baseHandler() http.Handler {
	router := chi.NewRouter()
	router.Get("/", app.homePage)
	router.Get("/search", app.searchPage)
	router.Get("/config", func(w http.ResponseWriter, r *http.Request) {
		app.renderPage(w, r, "配置清单", "config", `<h1>服务说明</h1><p>星图账号与新星账号由各自系统管理，不会自动关联。图片经星图鉴权，草稿及敏感材料独立加密保存。</p>`)
	})
	router.Get("/health", func(writer http.ResponseWriter, request *http.Request) {
		if err := app.db.PingContext(request.Context()); err != nil {
			respond(writer, 503, map[string]string{"code": "DEPENDENCY_UNAVAILABLE"})
			return
		}
		enabled, err := app.localAccountsEnabled()
		if err != nil {
			respond(writer, 503, map[string]string{"code": "DEPENDENCY_UNAVAILABLE"})
			return
		}
		respond(writer, 200, map[string]any{"ok": true, "service": "star-atlas", "mode": app.config.Mode, "oidc_configured": app.secret != "", "atlas_accounts_enabled": enabled, "real_users": app.config.secure()})
	})
	router.Get("/api/v1/config", func(writer http.ResponseWriter, request *http.Request) {
		enabled, err := app.localAccountsEnabled()
		if err != nil {
			respond(writer, 503, map[string]string{"code": "DEPENDENCY_UNAVAILABLE"})
			return
		}
		owners := []string{}
		if app.secret != "" {
			owners = append(owners, "star-account")
		}
		if enabled {
			owners = append(owners, "star-atlas")
		}
		passwordOwner := "none"
		if len(owners) == 1 {
			passwordOwner = owners[0]
		} else if len(owners) > 1 {
			passwordOwner = "separate-systems"
		}
		respond(writer, 200, map[string]any{"service": "star-atlas", "password_owner": passwordOwner, "password_owners": owners, "atlas_accounts_enabled": enabled, "account_origin": app.config.AccountOrigin, "oidc_configured": app.secret != "", "real_users": app.config.secure()})
	})
	router.Get("/api/v1/session", func(writer http.ResponseWriter, request *http.Request) {
		identity, degraded, err := app.currentIdentity(request)
		if err != nil {
			respond(writer, 503, map[string]string{"code": "DEPENDENCY_UNAVAILABLE"})
			return
		}
		respond(writer, 200, map[string]any{"authenticated": identity != nil, "user": identity, "identity_service_unavailable": degraded})
	})
	for _, route := range []string{"/api/v1/dev/session"} {
		router.HandleFunc(route, func(writer http.ResponseWriter, request *http.Request) {
			respond(writer, 503, map[string]string{"code": "AUTH_NOT_CONFIGURED", "message": "星图单点登录尚未接入，请稍后再试"})
		})
	}
	app.uiRoutes(router)
	app.localAccountsRoutes(router)
	app.onboardingRoutes(router)
	app.identityRoutes(router)
	app.communityRoutes(router)
	app.postsRoutes(router)
	app.userRoutes(router)
	app.contentRoutes(router)
	app.rightsRoutes(router)
	app.mediaRoutes(router)
	app.economyRoutes(router)
	app.notificationRoutes(router)
	app.subscriptionRoutes(router)
	app.operationsRoutes(router)
	app.managementRoutes(router)
	app.wikiRoutes(router)
	router.Get("/robots.txt", func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "text/plain; charset=utf-8")
		io.WriteString(writer, "User-agent: *\nDisallow: /\n")
	})
	router.NotFound(func(writer http.ResponseWriter, request *http.Request) {
		respond(writer, 404, map[string]string{"code": "NOT_FOUND"})
	})
	protected := app.protect(router)
	protected = app.passwordResetGate(protected)
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Cache-Control", "no-store")
		writer.Header().Set("X-Robots-Tag", "noindex, nofollow")
		writer.Header().Set("Referrer-Policy", "strict-origin")
		writer.Header().Set("X-Content-Type-Options", "nosniff")
		writer.Header().Set("X-Frame-Options", "DENY")
		writer.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'self' 'unsafe-inline'; script-src 'self'; connect-src 'self'; img-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
		if request.Host != app.config.publicHost() {
			respond(writer, 400, map[string]string{"code": "HOST_INVALID"})
			return
		}
		limit := int64(384 * 1024)
		if request.URL.Path == "/api/v1/media" {
			limit = (8 * 1024 * 1024) + (128 * 1024)
		}
		request.Body = http.MaxBytesReader(writer, request.Body, limit)
		app.browserErrors(app.maintenanceGate(protected)).ServeHTTP(writer, request)
	})
}
func Server(config Config, handler http.Handler) *http.Server {
	return &http.Server{Addr: config.Address, Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 75 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16384}
}
