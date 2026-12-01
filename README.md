# StarAtlas 星图

Go + chi + SQLite 社群与内容服务。星图可使用本地账户，也可独立接入相邻的 StarAccount OIDC。两套身份不自动关联。星图本地账户的凭据哈希仅存于星图数据库。当前代码的数据库版本为 **13**，账户数据库版本为 **6**。生产采用单台 Ubuntu 24.04、本机 TLS 反向代理与独立服务用户部署；十一月本地开发改动尚未部署，服务器实际版本需另行核对。

## 本地启动

使用 Go **1.27.3 或更新的修复版本**；模块最低 Go 1.26.10，推荐工具链由 go.mod 指定。只有启用新星账号登录时才需要并列放置两个仓库。

```powershell
# StarAccount 目录
 go run ./cmd/staraccount init-dev
 go run ./cmd/staraccount init-oidc
 go run ./cmd/staraccount generate-invite
 go run ./cmd/staraccount
# AtlasSite 的另一终端
 go run ./cmd/staratlas init-dev
 go run ./cmd/staratlas init-oidc
 go run ./cmd/staratlas
```

打开 http://127.0.0.1:4200 创建星图账号。开发配置默认启用星图账号注册；管理员账号通过 `admin-bootstrap` 本地命令初始化，之后首次登录会进入账户 OOBE。新星账号登录仍可通过 OIDC 使用，注册需要一次性邀请码，恢复码应立即离线保存。忘记星图账号密码时，运维可运行 `local-password-reset <username>` 并安全交付输出的一次性临时密码。不要混用 localhost 与 127.0.0.1。初始化不会覆盖已有配置与密钥，开发数据位于忽略的 `.local/`。

## 检查和发布构建

```powershell
pwsh -File scripts/check_core.ps1
node scripts/test_ui_actions.cjs
# 新输出目录；依次执行两端 test/vet/漏洞扫描、构建、双服务 HTTP 与 JS 回归
python scripts/check_release.py --output .local/release-unique
```

Linux CI 可加 `--race`。release 目录包含 Linux amd64 程序、manifest.json、部署模板、运维脚本与 `licenses/`；`projects/AtlasSite`、`projects/StarAccount` 保留两端文档、月度记录和示例的相邻目录关系，首页提供阅读入口。manifest 记录两个仓库的 commit、工具链、二进制、许可和文档摘要。构建会拒绝未提交的工作区，并在验证结束时再次核对提交；只部署已审阅的干净版本。文档仅收录版本管理中的文件，包内链接缺失或越界会阻止交付。双服务工作流 `.github/workflows/release.yml` 要求填写两个精确 commit 和账户仓库；私有账户仓库使用只读 `ACCOUNT_READ_TOKEN`。两端本地均已配置 GitHub 远端，但远端是否包含本次提交及发布 CI 的实际结果需另行核验。

2026-10-24 本地验收通过两端 test/vet、Go 1.27.3 下 govulncheck（可达漏洞 0）、双服务 HTTP/JS 回归、真实 Chrome 1440px/390px 注册与找回流程，以及 Ubuntu 24.04 子系统中采用临时可信 CA 的生产 HTTPS/OIDC 联调。Windows 未运行 race，服务器原生 Linux race、双服务完整联调及真实域名 Chrome 桌面/手机验收也已通过。站点现已部署至 https://atlas.runnewstar.xyz 和 https://account.runnewstar.xyz，服务器地址 38.246.251.26，SSH 12721，已验证整机重启后恢复。外部通知与异机恢复仍待接入实际目的地，当前仅有本机加密备份。

## 身份与访问规则

- [身份约定](docs/identity-contract.md)：本地账户、OIDC、数据边界、撤销与降级行为。

首页、社群动态、个人内容、收藏、搜索和通知支持分页。全站继续保持 noindex，遵循 SA3 的站外索引限制；私密内容仍需服务端权限检查。

管理面板的社群资料页可进入公告、指引和合集维护。支持有效代表及团队人员编辑，包含草稿、发布、撤下、公告置顶、排序及修改记录。合集只引用本社群原帖，撤回或隐藏原帖后停止展示。整理者需团队登记既有正式成员资格核验结论，由代表按工具和期限邀请，本人从“我的 → 社群协作”主动接受。协作不授予人员管理或原帖编辑权，资格登记不创建正式成员或投票资格。

Wiki 内部原型使用独立的 `wiki_enabled` 开关，默认关闭。支持发现页共同编辑，以及社群、已公开作品两类条目的私有提交和人工审核发布，含公开来源、脚注、版本差异、多层讨论、建议修改与风险清理。内容不进入普通动态；待审修订不能替换公开版本。开启范围、迁移和验证方式见 [Wiki 内部原型说明](docs/WIKI_PROTOTYPE.md)。

## 月度记录

原创代码采用 [GPLv3](LICENSE)，代码与用户内容的边界及第三方声明见 [NOTICE](NOTICE.md)。发布前的运行核对见[内部运行验收清单](docs/INTERNAL_OPERATIONS_2026-11.md)。

2026 年 11 月暂不公测，继续内部使用、功能试做与运行验证。此安排不自动改变服务器的访问控制配置。

- [2026.10 发行笔记](docs/RELEASE_NOTES_2026-10.md)
- [2026.11 发行计划](docs/RELEASE_PLAN_2026-11.md)
- [2026.11 开发记录](docs/DEVELOPMENT_2026-11.md)
