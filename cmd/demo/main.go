// Command demo 演示 godjango ORM 的读写：连 godjango_test，做一轮增删改查。
// 用法：go run ./cmd/demo [crud]
package main

import (
	"context"
	"fmt"
	"os"

	"godjango/orm"
)

type Article struct {
	ID    int64          `db:"pk;auto"`
	Title string         `db:"unique"`
	Views int
	Meta  map[string]any `db:"json"`
}

func (Article) TableName() string { return "gj_demo_articles" }

func main() {
	ctx := context.Background()
	dsn := os.Getenv("GODJANGO_DSN")
	if dsn == "" {
		dsn = "postgres:///godjango_test?host=/var/run/postgresql"
	}
	db, err := orm.Open(ctx, dsn)
	if err != nil {
		fmt.Fprintln(os.Stderr, "连接数据库失败:", err)
		os.Exit(1)
	}
	defer db.Close()

	if _, err := db.Pool.Exec(ctx, `DROP TABLE IF EXISTS gj_demo_articles`); err != nil {
		fmt.Fprintln(os.Stderr, "清理表失败:", err)
		os.Exit(1)
	}
	if _, err := db.Pool.Exec(ctx, `
		CREATE TABLE gj_demo_articles (
			id bigserial PRIMARY KEY,
			title text UNIQUE NOT NULL,
			views integer NOT NULL DEFAULT 0,
			meta jsonb
		)`); err != nil {
		fmt.Fprintln(os.Stderr, "建表失败:", err)
		os.Exit(1)
	}

	a := &Article{Title: "hello godjango", Views: 0, Meta: map[string]any{"tags": []string{"go", "orm"}}}
	if err := orm.Create(ctx, db, a); err != nil {
		fmt.Fprintln(os.Stderr, "插入失败:", err)
		os.Exit(1)
	}
	fmt.Printf("插入: id=%d title=%q\n", a.ID, a.Title)

	a.Views = 42
	if err := orm.Save(ctx, db, a); err != nil {
		fmt.Fprintln(os.Stderr, "更新失败:", err)
		os.Exit(1)
	}
	got, err := orm.NewQuerySet[Article](db).Filter(orm.New("title", "=", "hello godjango")).Get(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "查询失败:", err)
		os.Exit(1)
	}
	fmt.Printf("读回: id=%d title=%q views=%d meta=%v\n", got.ID, got.Title, got.Views, got.Meta)

	n, _ := orm.NewQuerySet[Article](db).Count(ctx)
	fmt.Printf("行数: %d\n", n)

	if _, err := orm.Delete(ctx, db, a); err != nil {
		fmt.Fprintln(os.Stderr, "删除失败:", err)
		os.Exit(1)
	}
	fmt.Println("删除: ok")
}
