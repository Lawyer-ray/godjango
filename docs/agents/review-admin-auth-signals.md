# 独立复核：admin + auth + signals（review fanout 2/3）

> 复核者：独立 reviewer（新上下文，只读）· 2026-12-19
> 范围：`admin/`（site.go modeladmin.go reflect.go template.go）、`auth/`、`signals/signals.go` + `docs/DESIGN.md`
> 结论：**BLOCK**（3 个 P1）

## 复核者已核实为「正确」的项

- 全仓无 `template.HTML/JS/URL/HTMLAttr` 直插，表单回显走 `html/template` 自动转义（无 XSS）
- 非法 JSON 提交 → 400 且不落库；pk 非数字/不存在 → 404；400/404/405 映射齐全并带 `Allow`
- argon2id 参数 `m=64MiB t=1 p=4 keyLen=32 salt=16B`；`subtle.ConstantTimeCompare`；token 32B
- cookie：`HttpOnly` + `SameSite=Lax` + `Path=/` + `Secure: r.TLS!=nil`；Logout/Delete 幂等；perms 有 RWMutex
- `signals.Send` 先复制订阅快照再锁外回调 → 回调内 Connect/unsubscribe 不死锁，并发 Send 安全

## 发现与处置

| 级别 | 发现 | 位置 | 处置 |
|---|---|---|---|
| P1 | 列表页表头/行单元格错位一列：表头含主键列，行只有 `Cells`+操作（主键值永不显示） | `admin/template.go:25` | ✅ 已修 `0996d9e`：行首加 `<td>{{.PK}}</td>` |
| P1 | `VerifyPassword` 空散列即通过（`ConstantTimeCompare([],[])==1`），t/p/m 不校验可 panic/OOM | `auth/password.go:51-56` | ✅ 已修 `d2945ce`：校验 `t>=1/p>=1/m<=256MiB`、`salt>=8B`、`hash>=16B` |
| P1 | 并发 admin 请求触发 `orm.DB.Register` 无锁 map 读写 | `orm/db.go` | ✅ 已修 `21ba8a4`（与复核 1 同源） |
| P2 | 列表排序不稳定：按非唯一列翻页会重复/漏行（补 `OrderBy(order, PK)`） | `admin/modeladmin.go:122` | ✅ 已修 `5086069`：非主键排序列追加 PK 作 tiebreaker |
| P2 | 主键未 URL 转义：`action` 直拼 pk，与 `site.go:337` 的 `url.PathEscape` 不一致 | `admin/template.go:27-28` | ✅ 已修 `4f9fdc8`：`listRow.PKURL` 用 `url.PathEscape`，href/action 不再直拼 |
| P2 | 内部错误外泄：`err.Error()` 回显 DB 原文（如 `null value in column "title"`） | `admin/site.go:379` | ✅ 已修 `4f9fdc8`：内部错误只写 log，客户端只得「服务器内部错误」 |
| P2 | POST 无 CSRF token（DESIGN 自称对齐 django.contrib.admin，其强制 CSRF） | `admin/template.go` | ✅ 已修 `4f9fdc8`：Site 随机密钥 + HMAC token，表单嵌 `_csrf`，POST 校验失败 403 |
| P2 | 筛选键用裸列名，与 `q/page/sort` 撞名时互相覆盖 | `admin/site.go:235` | ✅ 已修 `4f9fdc8`：筛选参数改 `f_` 前缀（兼容旧裸列名读取） |
| P2 | signals 文档称「模型层在生命周期节点发送事件」，实际 `orm/model.go` 零引用，PreSave/PreDelete/PostDelete 永不触发 | `signals/signals.go:2-4` | ✅ 已修 `c86fec9`：Create/Save/Delete 发 PreSave/PostSave/PreDelete/PostDelete；`4ddd981` 补齐 Emit* |
| P2 | `Send` 无 recover：一个订阅者 panic 会吞掉后续订阅者 | `signals/signals.go:71-73` | ✅ 已修 `4ddd981`：回调包 recover + 日志 |

## 测试盲区（复核者点名）

1. `(*Site).handleError`：update 校验失败 POST 回显 400 分支 + 非法筛选值 GET→400 —— ✅ 已补测 `e8ac871`：`TestUpdateValidationErrorRenders400` / `TestListInvalidFilterValueReturns400`
2. `(*ModelAdmin[T]).list`：表头/行单元格数一致 + filter+q+sort+page 组合 —— ✅ 已补测 `e8ac871`：`TestListTableShape`
3. `auth.VerifyPassword` 空/畸形参数与 `SetPermissions/HasPermission` 并发 —— ✅ 已补测 `d4b3cd9`：`TestVerifyPasswordRejectsEmptyHashAndBadParams` / `TestPermissionConcurrentAccess`
