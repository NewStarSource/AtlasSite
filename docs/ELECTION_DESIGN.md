# 选举系统设计（2026-12）

配合 [TECH-17 v1.4](../../SAfiles/TECH-17-星图测试上线与首版范围规范-v1.md) 与 [SA2 第 3 节](../../SAfiles/SA2-自治与公共治理规则-v2.md) 使用。本文只覆盖十二月要做的部分：团队授权选举与独立复核池选举。议题、联署、多方案表决、代表确认不在本文范围。

## 1. 目标与非目标

要做：资格快照、候选人、秘密选票、改票、法定人数、多席位计票、单次结算、公示与审计摘要、双人授权读取映射。

不做：实时票数、投票者名单、议题与提案、委托投票、补投与申诉（一月）、网页分案（一月只做 CLI）。

## 2. 规则来源

| 规则 | 值 | 来源 |
|---|---|---|
| 投票资格 | 注册满 7 天且至少一条有效内容 | SA2 3.1 |
| 去重 | 按账户内部关联标识，一人一票 | SA2 3.1 |
| 快照 | 开始时冻结主体、候选人、规则版本，N 不再变化 | SA2 3.1 |
| 法定人数 | `min(N, max(3, ceil(0.1×N)))`，N=0 不得开始 | SA2 3.1 |
| 投票期 | 7 至 30 天 | SA2 3.2 |
| 多席位 | 每人最多选席位数个不同候选人，按得票排序补足 | SA2 3.2 |
| 平票 | 末席平票只对平票候选人补投，沿用快照与法定人数 | SA2 3.2 |
| 改票 | 截止前可改，只按最终选择计票 | SA2 3.2 |
| 截止 | 接受投票与检查截止在同一事务内，结算只成功一次 | SA2 3.2 |
| 隐私 | 不显示实时票数与名单；选票与映射分开受限保存 | SA2 3.3 |
| 审计 | 结果与审计摘要不可覆盖 | SA2 3.3 |
| 申诉 | 公示后 7 天内 | SA2 3.3 |

## 3. 数据表

新增迁移 `014_elections.sql`，不改动既有表。

```sql
elections(
  id TEXT PRIMARY KEY,
  kind TEXT NOT NULL CHECK(kind IN ('team','review_pool')),
  title TEXT NOT NULL,
  seats INTEGER NOT NULL CHECK(seats BETWEEN 1 AND 20),
  status TEXT NOT NULL CHECK(status IN ('draft','nominating','open','closed','quorum_failed','settled','cancelled')),
  rule_version TEXT NOT NULL,
  starts_at INTEGER NOT NULL,
  ends_at INTEGER NOT NULL,
  created_by TEXT NOT NULL REFERENCES users(id),
  created_at INTEGER NOT NULL,
  closed_at INTEGER,
  settled_at INTEGER,
  version INTEGER NOT NULL DEFAULT 1,
  CHECK(ends_at > starts_at)
);

election_candidates(
  id TEXT PRIMARY KEY,
  election_id TEXT NOT NULL REFERENCES elections(id),
  user_id TEXT NOT NULL REFERENCES users(id),
  alias_snapshot TEXT NOT NULL,
  statement TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL CHECK(status IN ('pending','verified','rejected','withdrawn')),
  verified_by TEXT REFERENCES users(id),
  verified_at INTEGER,
  created_at INTEGER NOT NULL,
  UNIQUE(election_id,user_id)
);

eligibility_snapshots(
  id TEXT PRIMARY KEY,
  election_id TEXT NOT NULL UNIQUE REFERENCES elections(id),
  frozen_at INTEGER NOT NULL,
  eligible_count INTEGER NOT NULL CHECK(eligible_count>=0),
  rule_version TEXT NOT NULL,
  digest TEXT NOT NULL
);

eligibility_subjects(
  snapshot_id TEXT NOT NULL REFERENCES eligibility_snapshots(id),
  user_id TEXT NOT NULL REFERENCES users(id),
  subject_hash TEXT NOT NULL,          -- HMAC(内部关联标识)，只用于去重
  PRIMARY KEY(snapshot_id,user_id),
  UNIQUE(snapshot_id,subject_hash)
);

ballots(
  id TEXT PRIMARY KEY,
  election_id TEXT NOT NULL REFERENCES elections(id),
  choices_json TEXT NOT NULL,          -- 候选人 ID 数组，去重，长度 <= seats
  cast_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);

ballot_voters(
  election_id TEXT NOT NULL REFERENCES elections(id),
  subject_hash TEXT NOT NULL,
  ballot_id_sealed BLOB NOT NULL,      -- AES-GCM 封装的 ballot id
  created_at INTEGER NOT NULL,
  PRIMARY KEY(election_id,subject_hash)
);

election_results(
  election_id TEXT PRIMARY KEY REFERENCES elections(id),
  eligible_count INTEGER NOT NULL,
  quorum INTEGER NOT NULL,
  total_ballots INTEGER NOT NULL,
  tally_json TEXT NOT NULL,
  winners_json TEXT NOT NULL,
  digest TEXT NOT NULL,
  settled_by TEXT NOT NULL,
  settled_at INTEGER NOT NULL
);

election_events(
  seq INTEGER PRIMARY KEY AUTOINCREMENT,
  election_id TEXT NOT NULL,
  kind TEXT NOT NULL,
  payload_digest TEXT NOT NULL,
  prev_hash TEXT NOT NULL,
  hash TEXT NOT NULL,
  created_at INTEGER NOT NULL
);
```

要点：

- `ballots` 不含任何主体标识，单看这张表无法还原谁投了什么；
- `ballot_voters` 只存 HMAC 后的主体键与加密后的选票 ID，唯一键保证一人一票，泄漏该表也要密钥才能关联；
- `election_results` 以 `election_id` 为主键，第二次结算会撞主键，天然只成功一次；
- `election_events` 用前哈希串成链，结算摘要写入结果，覆盖即断链。

## 4. 事务边界

投票与改票：单事务，串行化。

```text
BEGIN IMMEDIATE
  读 elections（status, starts_at, ends_at）
  非 open、未开始、已截止 → 回滚，返回 403/409
  校验候选人均属于该选举、去重、数量 ≤ seats
  校验 subject_hash 在 eligibility_subjects 内
  若 ballot_voters 已有记录：
      解密 ballot_id → UPDATE ballots(choices, updated_at)
      事件 ballot_changed
  否则：
      INSERT ballots
      INSERT ballot_voters(sealed ballot_id)
      事件 ballot_cast
COMMIT
```

截止判断必须在事务内，用数据库时间或统一取一次服务器时间，不能用页面上的时间。

关闭与结算：

```text
BEGIN IMMEDIATE
  若 status='open' 且 到期 → UPDATE status='closed', closed_at
  统计 ballots 数量 → 与 quorum 比较
  不足 → status='quorum_failed'，事件 quorum_failed，提交
  足够 → 计票，检测末席平票
      平票 → 保持 closed，返回平票候选人与补投要求（补投在一月实现）
      无平票 → INSERT election_results（唯一）
               UPDATE status='settled'
               事件 settled（payload 为结果摘要）
COMMIT
```

结算与投票互斥靠 `BEGIN IMMEDIATE` 的写锁；结算只成功一次靠主键冲突，不靠应用判断。

## 5. 计票

1. 有效选票为该选举 `ballots` 的全部行，空白选票（choices 为空）计入有效票数与法定人数；
2. 每位候选人得票为包含该候选人的选票数；
3. 按得票降序、候选人 ID 升序取前 `seats` 名；
4. 第 `seats` 名与第 `seats+1` 名同票时判定平票，不产生结果，公告补投；
5. 结果摘要为规范化 JSON 的 SHA-256，包含选举 ID、快照摘要、N、法定人数、票数、当选名单与结算时间。

## 6. 隐私与审计

- 页面只显示参与率与异常计数，不显示各候选人实时票数；
- 公示页显示 N、法定人数、总票数、各候选人得票、当选名单、审计摘要；
- 读取映射需两条授权：`election-access-grant` 由两名无利益冲突团队成员分别确认，记录字段、用途、接收人、截止时间，到期即失效；
- 读取走 CLI（`election-evidence <election> <out>`），输出到受限文件，不进入网页响应、日志或导出；
- 申诉进入案件队列，复用 `cases` 的 `appeal` 类型，`object_id` 指向选举；七天窗口以结算时间为起点。

## 7. 状态机

```text
draft → nominating → open → closed → settled
                        └→ quorum_failed
        └→ cancelled（任一步，留原因）
```

`open` 只能由`starts_at` 到期后自动或手动进入；`closed` 之后不再接受投票；`settled` 与 `quorum_failed` 都是终态，不能回到 `open`。

## 8. 测试清单

单元：法定人数在 N=0、1、3、30、1000 的取值；席位上限；重复候选人拒绝；平票检测；摘要稳定。

HTTP：未登录与快照外不能投；一人一票；改票只留最终选择；截止后拒绝；重复结算 409；公示页无实时票数；申诉七天窗口。

并发：两人同时改同一张票；投票与结算并发；两次结算并发。

隐私：单库快照无法关联选票与主体；无密钥无法解封；导出与日志不含选票。

迁移：013 升 014 保留既有数据；备份恢复后选票与映射一致（依赖私库进备份）。

## 9. 未决问题

1. “有效内容”是否含回复与 Wiki 编辑，还是只算已发布动态；
2. 候选人是否必须同时满足投票资格；
3. 是否公布每位候选人的得票数（SA2 只要求汇总，公开到人到票更透明但可能影响投票）；
4. 补投与重新提名的具体页面（一月定）；
5. 选票保留期按 TECH-11 的 180 天，到期后只留汇总与摘要。
