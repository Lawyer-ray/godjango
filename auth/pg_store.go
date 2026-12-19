package auth

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Lawyer-ray/godjango/orm"
)

// 认证相关表的表名常量（EnsureAuthTables 会创建这些表）。
const (
	// TableSessions 存会话记录（token, user_id, expires_at）。
	TableSessions = "auth_sessions"
	// TablePermissions 存用户权限（user_id, perm）。
	TablePermissions = "auth_permissions"
	// TableUsers 是最小用户表（id, username, password_hash, is_active）。
	TableUsers = "auth_users"
	// TableGroups 是最小用户组表（id, name）。
	TableGroups = "auth_groups"
	// TableUserGroups 是用户与组的关联表（user_id, group_id）。
	TableUserGroups = "auth_user_groups"
)

// PermissionStore 是权限的持久化存储接口。
// SetPermissions 整体替换用户权限；HasPermission 判断单个权限；ListPermissions 返回全部权限。
type PermissionStore interface {
	SetPermissions(ctx context.Context, userID int64, perms []string) error
	HasPermission(ctx context.Context, userID int64, perm string) (bool, error)
	ListPermissions(ctx context.Context, userID int64) ([]string, error)
}

// authSchemaStatements 是 EnsureAuthTables 依次执行的建表语句（全部幂等）。
var authSchemaStatements = []string{
	`CREATE TABLE IF NOT EXISTS auth_sessions (
		token text PRIMARY KEY,
		user_id bigint NOT NULL,
		expires_at timestamptz NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS auth_permissions (
		user_id bigint NOT NULL,
		perm text NOT NULL,
		PRIMARY KEY (user_id, perm)
	)`,
	`CREATE TABLE IF NOT EXISTS auth_users (
		id bigserial PRIMARY KEY,
		username text NOT NULL UNIQUE,
		password_hash text NOT NULL,
		is_active boolean NOT NULL DEFAULT true
	)`,
	`CREATE TABLE IF NOT EXISTS auth_groups (
		id bigserial PRIMARY KEY,
		name text NOT NULL UNIQUE
	)`,
	`CREATE TABLE IF NOT EXISTS auth_user_groups (
		user_id bigint NOT NULL REFERENCES auth_users(id) ON DELETE CASCADE,
		group_id bigint NOT NULL REFERENCES auth_groups(id) ON DELETE CASCADE,
		PRIMARY KEY (user_id, group_id)
	)`,
}

// EnsureAuthTables 一次性创建会话、权限与最小用户/组模型所需的表（幂等）。
func EnsureAuthTables(ctx context.Context, e orm.Execer) error {
	for _, stmt := range authSchemaStatements {
		if _, err := e.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("auth: 创建认证表失败: %w", err)
		}
	}
	return nil
}

// PGSessionCreateSQL 先清扫过期会话再写入/覆盖当前会话。
const createSessionSQL = `WITH swept AS (DELETE FROM auth_sessions WHERE expires_at <= NOW())
INSERT INTO auth_sessions (token, user_id, expires_at) VALUES ($1, $2, $3)
ON CONFLICT (token) DO UPDATE SET user_id = EXCLUDED.user_id, expires_at = EXCLUDED.expires_at`

const (
	getSessionSQL    = `SELECT user_id, expires_at FROM auth_sessions WHERE token = $1`
	deleteSessionSQL = `DELETE FROM auth_sessions WHERE token = $1`
	purgeSessionSQL  = `DELETE FROM auth_sessions WHERE expires_at <= NOW()`
)

// PGStore 是基于 PostgreSQL auth_sessions 表的会话存储。
type PGStore struct {
	exec orm.Execer
}

// NewPGStore 用给定的执行器（连接池或事务）构造会话存储。
func NewPGStore(e orm.Execer) *PGStore { return &PGStore{exec: e} }

// Create 写入会话：顺带清扫已过期条目，token 已存在时覆盖其用户与过期时间。
func (s *PGStore) Create(ctx context.Context, token string, sess Session) error {
	if _, err := s.exec.Exec(ctx, createSessionSQL, token, sess.UserID, sess.ExpiresAt); err != nil {
		return fmt.Errorf("auth: 写入 PG 会话失败: %w", err)
	}
	return nil
}

// Get 读取会话；未命中或已过期都返回 ok=false，过期条目会被立即删除。
func (s *PGStore) Get(ctx context.Context, token string) (Session, bool, error) {
	var userID int64
	var expires time.Time
	err := s.exec.QueryRow(ctx, getSessionSQL, token).Scan(&userID, &expires)
	if errors.Is(err, pgx.ErrNoRows) {
		return Session{}, false, nil
	}
	if err != nil {
		return Session{}, false, fmt.Errorf("auth: 读取 PG 会话失败: %w", err)
	}
	sess := Session{UserID: userID, ExpiresAt: expires}
	if sess.Expired(time.Now()) {
		// 惰性清理过期行；删除失败不影响本次「未命中」的结论。
		_, _ = s.exec.Exec(ctx, deleteSessionSQL, token)
		return Session{}, false, nil
	}
	return sess, true, nil
}

// Delete 删除会话（不存在时视为成功，便于登出幂等）。
func (s *PGStore) Delete(ctx context.Context, token string) error {
	if _, err := s.exec.Exec(ctx, deleteSessionSQL, token); err != nil {
		return fmt.Errorf("auth: 删除 PG 会话失败: %w", err)
	}
	return nil
}

// PurgeExpired 删除所有已过期会话，返回被删除的条目数。
func (s *PGStore) PurgeExpired(ctx context.Context) (int64, error) {
	tag, err := s.exec.Exec(ctx, purgeSessionSQL)
	if err != nil {
		return 0, fmt.Errorf("auth: 清理过期 PG 会话失败: %w", err)
	}
	return tag.RowsAffected(), nil
}

// PGPermissionStore 是基于 PostgreSQL auth_permissions 表的权限存储。
type PGPermissionStore struct {
	exec orm.Execer
}

// NewPGPermissionStore 用给定的执行器（连接池或事务）构造权限存储。
func NewPGPermissionStore(e orm.Execer) *PGPermissionStore {
	return &PGPermissionStore{exec: e}
}

// replacePermissionsSQL 在同一条语句里清理旧权限并写入新权限集合。
const replacePermissionsSQL = `WITH del AS (DELETE FROM auth_permissions WHERE user_id = $1)
INSERT INTO auth_permissions (user_id, perm)
SELECT $1, p FROM unnest($2::text[]) AS p
ON CONFLICT DO NOTHING`

// SetPermissions 整体替换 userID 的权限集合（空列表即清空）。
func (s *PGPermissionStore) SetPermissions(ctx context.Context, userID int64, perms []string) error {
	// append([]string{}, perms...) 保证 nil 也编码为空数组而不是 SQL NULL。
	if _, err := s.exec.Exec(ctx, replacePermissionsSQL, userID, append([]string{}, perms...)); err != nil {
		return fmt.Errorf("auth: 写入 PG 权限失败: %w", err)
	}
	return nil
}

// HasPermission 报告 userID 是否拥有 perm。
func (s *PGPermissionStore) HasPermission(ctx context.Context, userID int64, perm string) (bool, error) {
	var exists bool
	err := s.exec.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM auth_permissions WHERE user_id = $1 AND perm = $2)`,
		userID, perm).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("auth: 读取 PG 权限失败: %w", err)
	}
	return exists, nil
}

// ListPermissions 返回 userID 的全部权限（按权限名升序）。
func (s *PGPermissionStore) ListPermissions(ctx context.Context, userID int64) ([]string, error) {
	rows, err := s.exec.Query(ctx,
		`SELECT perm FROM auth_permissions WHERE user_id = $1 ORDER BY perm`, userID)
	if err != nil {
		return nil, fmt.Errorf("auth: 列出 PG 权限失败: %w", err)
	}
	perms, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("auth: 读取 PG 权限失败: %w", err)
	}
	return perms, nil
}

// CreateUser 用 argon2id 散列口令并创建一条 auth_users 记录，返回新用户 ID。
func CreateUser(ctx context.Context, e orm.Execer, username, password string) (int64, error) {
	hash, err := HashPassword(password)
	if err != nil {
		return 0, err
	}
	var id int64
	err = e.QueryRow(ctx,
		`INSERT INTO auth_users (username, password_hash) VALUES ($1, $2) RETURNING id`,
		username, hash).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("auth: 创建用户失败: %w", err)
	}
	return id, nil
}

// VerifyUser 校验用户名与口令：成功返回 (id, true, nil)；
// 用户不存在或已停用返回 (0, false, nil)；口令不匹配返回 (id, false, nil)。
func VerifyUser(ctx context.Context, e orm.Execer, username, password string) (int64, bool, error) {
	var id int64
	var hash string
	var active bool
	err := e.QueryRow(ctx,
		`SELECT id, password_hash, is_active FROM auth_users WHERE username = $1`,
		username).Scan(&id, &hash, &active)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("auth: 读取用户失败: %w", err)
	}
	if !active {
		return 0, false, nil
	}
	ok, err := VerifyPassword(password, hash)
	if err != nil {
		return 0, false, err
	}
	if !ok {
		return id, false, nil
	}
	return id, true, nil
}
