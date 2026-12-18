# 独立复核：orm + migrations（review fanout 1/3）

> 复核者：独立 reviewer（新上下文，只读）· 2026-12-19
> 范围：`orm/` 与 `migrations/` 全部非测试源文件 + `docs/DESIGN.md`
> 结论：**BLOCK**（1 个 P0 + 4 个 P1）

## 发现与处置

| 级别 | 发现 | 位置 | 处置 |
|---|---|---|---|
| **P0** | `DB.Register` 无锁：并发 `NewQuerySet` 会 `concurrent map writes` 崩溃；`Models()` 返回内部切片 | `orm/db.go` | ✅ 已修 `21ba8a4`：`DB` 加 `RWMutex`，`Register/Models/MetaByTable` 持锁，`Models` 返回副本 |
| P1 | `jsonValue` 指针分支不 marshal：pgx 对 `string` 原样写入，`*string` 写 `abc` 会 22P02 | `orm/scan.go` | ✅ 已修 `d2945ce`：解引用后统一 `json.Marshal` |
| P1 | `db:"json;null"` 的 nil map 存成 JSON `null` 而非 SQL NULL | `orm/model.go` | ✅ 已修 `d2945ce`：`Nullable && IsZero()` 优先返回 nil |
| P1 | `canonicalType` 把 int2/int4/int8/serial 全折 bigint、丢弃 `(n)` → 真实类型变更漏迁 | `migrations/diff.go` | ✅ 已修 `40e342e`：只收敛真正等价别名，保留宽度与长度/精度 |
| P1 | 多外键指向同一表时 `SelectRelated` JOIN 到错的列（先扫 FKTable 即 break） | `orm/relations.go` | ✅ 已修 `a56b4eb`：先按 `<关联名>ID` 精确匹配再回退 FKTable |
| P2 | 只有 `pk;auto` 一个字段时 `INSERT INTO t () VALUES ()` 语法错 | `orm/model.go` | 未修（记入缺口） |
| P2 | `Exists` 用 `Limit(1).Count()`，而 `Count` 忽略 limit → 全表 COUNT | `orm/queryset.go` | ✅ 已修 `a14862b`：改 `SELECT 1 ... LIMIT 1` |
| P2 | `Get` 沿用 `q.limit`：`.Limit(1).Get()` 多行不报 `ErrMultipleObjects` | `orm/queryset.go` | ✅ 已修 `a14862b`：`Get` 强制忽略 limit |
| P2 | `Transaction` 用 `fmt.Sprintf` 拼隔离级别字符串（具名 string 类型，注入面）；`SelectForUpd` 字段未读取 | `orm/db.go` | 未修（记入缺口） |
| P2 | `Rollback` 按 `ORDER BY name DESC` 猜顺序，5 位序号字符串序与序号序不一致；注释称「单个事务」实际每份一个事务 | `migrations/migrate.go` | 未修（记入缺口） |
| P2 | `constraintColumns` 只查 `table_constraints(UNIQUE)`，`CREATE UNIQUE INDEX` 建的唯一性读不出 | `migrations/snapshot.go` | 未修（记入缺口） |
| P2 | `prefetchFK` 无调用者且写死 `New("id", ...)`；`PrefetchRelated` 忽略 `fk.FKColumn` | `orm/model.go` / `orm/relations.go` | 未修（记入缺口） |
| P2 | Diff 不比较 PK/Auto/Default 变化 | `migrations/diff.go` | 未修（记入缺口） |

## 测试盲区（复核者点名）

1. `DB.Register`/`Models` 并发（-race 下多 goroutine 同时 `NewQuerySet` 即复现）—— 修复已落地，未单补测试
2. `jsonValue` + `fieldToDB` 的 `*string`/`json;null` NULL 与指针往返 —— 修复已落地，未单补测试
3. `Diff` 的 UNIQUE 删除方向、PK 变更、`canonicalType` 对 `int4`/`varchar(n)` 判定 —— 修复已落地，未单补测试
