# 星图与账户身份约定

星图可单独运行自己的账户系统，也可选接入独立部署的 StarAccount。两者拥有不同的星图用户记录、登录凭据和会话，不按用户名、邮箱或昵称关联。StarAccount 的用户映射保留账户 origin、account ID 与 subject；星图本地账户使用 `atlas_local` 身份来源，登录名与 PBKDF2-HMAC-SHA256 密码哈希存放在星图数据库。StarAccount 不读取或管理星图本地凭据。

本地账户注册由管理员在首次配置 OOBE 开启。开发环境默认打开注册便于本地运行；生产仅在数据库已启用本地账户或配置了 StarAccount OIDC 时启动。没有外部 OIDC 的实例先由运维人员创建用户，再运行本地 `admin-bootstrap` 初始化管理员。用户可在安全页使用当前密码更改本地密码；忘记密码时，运维可运行 `local-password-reset <username>`，该命令撤销现有星图会话并输出一次性临时密码，用户登录后必须先更改。星图本地账户注销与新星账号分开处理，注销后 30 天内可使用原密码恢复身份和会话；已删除内容不会恢复。

## OIDC

- 客户端固定为 `star-atlas`，Authorization Code + PKCE S256，只支持 openid/atlas_identity。
- issuer 为账户公开 origin，redirect URI 精确为星图 origin + `/auth/callback`；发现得到的授权/token/JWKS 地址必须属于配置账户 origin。
- state、nonce、PKCE verifier、浏览器流程 Cookie 共同绑定流程；code 单次交换、五分钟过期。账户 RSA RS256 签名密钥至少 2048 位，客户端秘密与签名私钥分离。
- 生产只允许 HTTPS issuer/回调，关闭 OIDC DevMode/WithAllowInsecure。开发和测试仅允许回环 HTTP。
- ID token 验证签名、issuer、audience、nonce、时间、at_hash、稳定 subject、账户状态和验证标志。`email_verified` 为兼容的账户验证标志；邀请码注册并未验证真实邮箱，不应把该 claim 当成已核实邮箱。返回身份不含密码或真实邮箱。
- access token 为短期 opaque token，仅保存哈希；没有 refresh-token grant。星图会话与账户 session ID 关联。

## 会话与撤销

两类星图会话均有效七天；敏感操作需要五分钟内重新认证。新星会话通过账户服务复核；星图本地会话由星图数据库独立校验。原始会话和一次性 token 不入库，只保存哈希。星图本地账户只保存带随机盐的 PBKDF2 密码哈希。生产相关 Cookie 为 Secure/HttpOnly/SameSite=Lax。开发显式使用非 Secure 回环 Cookie。

星图仅为 StarAccount 身份拉取经过客户端认证的状态/撤销事件，并在已登录请求时同步。账户撤销、停用、注销在正常联通时传播到对应的新星用户记录，不触碰 `atlas_local` 用户。账户不可达时，新星身份的既有有效会话可继续普通读取；新登录、写入与敏感操作暂停。星图本地账户不依赖 OIDC 服务可用性。

StarAccount 密码重置会撤销账户会话，进而使相关星图会话失效。恢复码仅单次、最长一年有效，密码验证后替换会使旧码失效。找回不能解除 suspended/deactivated/deleted。恢复已注销的新星账户限 30 天且要求原密码；删除的内容不复活。星图本地账户的会话和凭据不参与 StarAccount 的密码重置或恢复。

## HTTP 边界

两端的 Origin 必须精确匹配公开配置；写请求要求 CSRF。账户允许跨站的安全 GET/HEAD 顶层导航，拒绝跨站写入和跨站资源请求。OIDC 仍要求 state/nonce/PKCE 与流程 Cookie，允许导航不会放开写权限。

生产监听回环，由可信本机代理提供唯一客户端 IP 和 https 协议声明；不接受任意 X-Forwarded-For 链或任意 Forwarded Host。认证和协议限流使用经校验的客户端地址。具体配置见部署手册。

## 内部接口

- `GET /internal/identity/events?after=<sequence>`：有序状态与会话撤销事件，不公开恢复码或凭据变更细节。
- `GET /internal/identity/session?account_id=...&sid=...`：当前会话与身份状态。
- `GET /internal/identity/profile?account_id=...`：公开资料，简介由星图按安全 Markdown 规则重新渲染。
- `POST /internal/identity/deactivate`：由经过重新认证的星图注销操作调用。

内部接口要求客户端 Basic 认证，秘密不得输出。生产调用仍经正式 HTTPS 入口，不提供可伪造身份的开发 session API。

## 恢复与数据版本

账户 schema 6，星图当前代码 schema 13。普通账户备份清除恢复码、会话与授权/邮件 token，支持读取 schema 5/6 账户备份；星图支持 schema 6 至 13 的普通备份。最新独立签名清单不可随主库回滚。回放凭据变更会禁用旧密码并进入 recovery_pending；旧恢复码不能复活。该状态仅可由独立核验后的本地受控命令签发短期码恢复。

星图恢复后清除团队、代表、整理者授权及工具协作资格登记，需重新核验和授权。整理者权限绑定工具类型、期限、代表授权版本及资格核验版本，邀请和重新邀请均需本人接受。账户或社群转为不可用时撤销对应协作，恢复正常状态不会自动恢复旧协作权限。

备份之后发生过修改的社群工具会撤下旧快照版本，写入恢复复核记录，不能自动重新发布旧公告或旧指引。合集版本仅保存原帖 ID 与顺序，读取时仍检查原帖的当前可见性。

Wiki 原型默认关闭。开启后，写入要求身份服务可用，正式条目提交在人工审核前仅提交者与团队可读，公开读路径只使用已获准发布版本。页面隐藏或删除后，当前正文、历史、差异、列表、建议和讨论均按页面状态停止展示。旧普通备份清理受限 Wiki 正文、来源、建议及讨论；恢复较旧的 Wiki 发布或采纳时先隐藏，避免自动重新公开旧事实，撤回和退回决定继续回放。Wiki 已发布协作贡献在注销后按许可保留并标注已注销，未公开的完整提交清理，普通讨论遵守本人注销保留选择。

完整短期灾难恢复包需要主库、私库、清单、锚点和密钥整体保护；它与长期普通快照有不同保留期限。
