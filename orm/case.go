package orm

import (
	"fmt"
	"strings"
)

// CaseWhen 是 CASE 表达式的一个分支：条件 cond 成立时取 then（Django When 的等价物）。
// 用 When(cond, then) 构造——类型与构造函数同名会冲突，所以类型叫 CaseWhen。
type CaseWhen struct {
	cond Q
	then any
}

// When 构造 CASE 的一个分支。
//
// cond 是与 Filter 相同的 Q 条件（同样的编译规则：可用 Expr 作右侧、可用 OuterRef）；
// then 可以是普通值（渲染成参数占位符）或 Expr（如 orm.F("x")、另一个 Case）。
func When(cond Q, then any) CaseWhen { return CaseWhen{cond: cond, then: then} }

// CaseExpr 是还没指定 ELSE 的 CASE 表达式（由 Case(whens...) 构造），用 Else 收尾得到 Expr。
type CaseExpr struct {
	whens []CaseWhen
}

// Case 构造 SQL 的 CASE WHEN ... THEN ... END 表达式（Django Case 的等价物）。
//
//	orm.Case(
//	    orm.When(orm.New("score", ">=", 90), "A"),
//	    orm.When(orm.New("score", ">=", 60), "B"),
//	).Else("F")
//
// 分支按书写顺序求值（第一个成立的分支生效），与 SQL 的 CASE 语义一致。
// 至少要有一个 When；没有 Else 的 CASE 会产生 NULL，本包要求显式写 .Else（可传 nil）。
//
// 类型推断注意：then/else 传普通值时它们会变成无类型的占位符，PG 不会把外层的列类型
// 反推到 CASE 分支（全部分支都是未知类型时按 text 处理）。所以把 CASE 放在数值比较的
// 右侧时，给任一分支显式类型即可：
//
//	orm.New("score", ">=", orm.Case(orm.When(cond, orm.RawExpr("$1::integer", 90))).Else(30))
//
// 放在 UPDATE 的 SET 里（类型来自目标列）或 AnnotateExpr 里（全是未知类型 → text）都不用管。
func Case(whens ...CaseWhen) CaseExpr { return CaseExpr{whens: whens} }

// Else 给 CASE 补上 ELSE 分支并返回可嵌入 SQL 的 Expr。
// elseVal 可以是普通值（占位符）或 Expr。
func (c CaseExpr) Else(elseVal any) Expr {
	return Expr{render: func(rc *renderCtx, args *[]any) (string, error) {
		if len(c.whens) == 0 {
			return "", fmt.Errorf("orm: Case 至少需要一个 When 分支")
		}
		var b strings.Builder
		b.WriteString("CASE")
		for _, w := range c.whens {
			cond, err := compileQ(w.cond, rc, args)
			if err != nil {
				return "", err
			}
			then, err := renderExpr(w.then, rc, args)
			if err != nil {
				return "", err
			}
			fmt.Fprintf(&b, " WHEN %s THEN %s", cond, then)
		}
		els, err := renderExpr(elseVal, rc, args)
		if err != nil {
			return "", err
		}
		b.WriteString(" ELSE " + els + " END")
		return b.String(), nil
	}}
}
