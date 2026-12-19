// Package testutil 提供测试用的数据库连接与夹具工具。
//
// 约定：所有测试只连本机 PostgreSQL 的 godjango_test 库（Unix socket + peer 认证），
// 不触碰任何其他数据库。DSN 可用环境变量 GODJANGO_TEST_DSN 覆盖。
package testutil

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/Lawyer-ray/godjango/orm"
)

// DefaultTestDSN 是 godjango_test 的默认连接串（Unix socket peer 认证）。
const DefaultTestDSN = "postgres:///godjango_test?host=/var/run/postgresql"

// DSN 解析数据库连接串：环境变量 env 非空时优先，否则返回 fallback。
func DSN(env, fallback string) string {
	if v := os.Getenv(env); v != "" {
		return v
	}
	return fallback
}

// TestDSN 返回测试库连接串（环境变量 GODJANGO_TEST_DSN 优先）。
func TestDSN() string {
	return DSN("GODJANGO_TEST_DSN", DefaultTestDSN)
}

// OpenTestDB 打开测试库连接池；失败则让当前测试立即失败。
func OpenTestDB(t testing.TB) *orm.DB {
	t.Helper()
	db, err := orm.Open(context.Background(), TestDSN())
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	t.Cleanup(db.Close)
	return db
}

// MustExec 执行一段 DDL/DML，失败即失败当前测试。
func MustExec(t testing.TB, db *orm.DB, sql string, args ...any) {
	t.Helper()
	if _, err := db.Pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("执行 SQL 失败: %v\nSQL: %s", err, sql)
	}
}

// ResetTables 删除给定表（若存在）以便每个测试从干净状态开始。
func ResetTables(t testing.TB, db *orm.DB, tables ...string) {
	t.Helper()
	for _, tbl := range tables {
		MustExec(t, db, fmt.Sprintf(`DROP TABLE IF EXISTS %s CASCADE`, orm.QuoteIdent(tbl)))
	}
}
