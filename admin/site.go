// Package admin 实现 godjango 的反射自动 CRUD 后台（对齐 django.contrib.admin 的核心语义）：
// 泛型注册模型后，用反射读 orm 元数据自动生成列表/搜索/筛选/分页/排序与新建/编辑/删除页面。
//
// 路由（由 Site.Handler 提供）：
//
//	GET      /admin/                          已注册表索引
//	GET      /admin/<table>/                  列表（?page= ?q= ?sort= ?f_<col>=<val> 与 f_<col>__<op>=<val>）
//	GET|POST /admin/<table>/new/              新建表单 / 提交创建
//	GET|POST /admin/<table>/<pk>/change/      编辑表单 / 提交更新（含 inline 子表区块）
//	POST     /admin/<table>/<pk>/delete/      删除（303 跳回列表）
//	POST     /admin/<table>/<pk>/inline/<inlineKey>/new/                 新增 inline 子行
//	POST     /admin/<table>/<pk>/inline/<inlineKey>/delete/<childPK>/   删除 inline 子行
package admin

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/Lawyer-ray/godjango/auth"
	"github.com/Lawyer-ray/godjango/orm"
)

// Options 描述一个模型在后台的展示与交互配置。
type Options struct {
	// ListDisplay 列表页展示的列（列名或 Go 字段名）；为空表示全部字段。
	ListDisplay []string
	// SearchFields 搜索框作用的字段（?q= 生成 ILIKE %q% 的 OR 条件）。
	SearchFields []string
	// ListFilter 支持等值筛选的字段（?<col>=<val>）。
	ListFilter []string
	// PerPage 每页行数；<=0 时用默认 20。
	PerPage int
	// Permission 是权限前缀（配合 Site.SetAuth 使用）：
	// 空字符串表示不校验；非空时按操作校验 <prefix>.view / .add / .change / .delete。
	Permission string
	// Actions 是列表页批量操作列表（内置 delete_selected 始终可用）。
	// 一般用 ModelAdmin.AddAction 注册更类型安全的版本。
	Actions []BulkAction
	// Inlines 是编辑页上展示/增删的关联子表区块（新建页尚无主键时不展示）。
	Inlines []Inline
}

// defaultPerPage 是列表默认每页行数。
const defaultPerPage = 20

// normalize 补齐 Options 的默认值。
func (o Options) normalize() Options {
	if o.PerPage <= 0 {
		o.PerPage = defaultPerPage
	}
	return o
}

// Site 持有数据库连接与已注册模型的类型擦除句柄，并负责路由分发。
type Site struct {
	db      *orm.DB
	mu      sync.RWMutex
	entries map[string]resource // 表名 → 类型擦除后的 ModelAdmin
	order   []string            // 注册顺序，用于索引页
	// csrfSecret 用于签发/校验表单 CSRF token（HMAC-SHA256，绑定表名）。
	// NewSite 时随机生成；同一站点内所有表单共享该密钥。
	csrfSecret []byte
	// auth 非空时，所有后台请求先校验登录，再按 Options.Permission 校验权限。
	auth *auth.Manager
}

// SetAuth 挂载认证/权限管理器：以后台请求未登录返回 401，
// 并在模型配置了 Options.Permission 时按<prefix>.view/.add/.change/.delete 校验（403）。
func (s *Site) SetAuth(m *auth.Manager) { s.auth = m }

// checkAuth 校验登录与操作权限；失败时已写响应并返回 false。
func (s *Site) checkAuth(w http.ResponseWriter, r *http.Request, res resource, op string) bool {
	if s.auth == nil {
		return true
	}
	uid, ok := s.auth.CurrentUser(r)
	if !ok {
		http.Error(w, "未登录", http.StatusUnauthorized)
		return false
	}
	perm := res.options().Permission
	if perm == "" {
		return true
	}
	if !s.auth.HasPermission(uid, perm+"."+op) {
		http.Error(w, "无权限: "+perm+"."+op, http.StatusForbidden)
		return false
	}
	return true
}

// randReader 是随机数来源；默认 crypto/rand.Reader，测试可替换（只影响本包，
// 不动全局 crypto/rand.Reader，避免干扰 pgx/SCRAM 等其它并发使用方）。
var randReader io.Reader = rand.Reader

// NewSite 创建一个后台站点（同时生成随机 CSRF 密钥）。
func NewSite(db *orm.DB) *Site {
	secret := make([]byte, 32)
	// 用 io.ReadFull(rand.Reader) 而不是 crypto/rand.Read：后者在 Go 1.24+ 里读取
	// 失败会直接 runtime fatal（不可恢复、不可测）；io.ReadFull 保留错误供本函数 panic。
	if _, err := io.ReadFull(randReader, secret); err != nil {
		// crypto/rand 失败极罕见；退回时间无关的固定串会破坏 CSRF 语义，故直接 panic。
		panic("admin: 无法生成 CSRF 密钥: " + err.Error())
	}
	return &Site{db: db, entries: map[string]resource{}, csrfSecret: secret}
}

// csrfToken 为表名签发 CSRF token（HMAC-SHA256(secret, table)）。
func (s *Site) csrfToken(table string) string {
	mac := hmac.New(sha256.New, s.csrfSecret)
	mac.Write([]byte(table))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// verifyCSRF 校验请求表单里的 _csrf 与期望 token 是否一致（常量时间比较）。
// 不一致时向响应写 403 并返回 false。
func (s *Site) verifyCSRF(w http.ResponseWriter, r *http.Request, table string) bool {
	_ = r.ParseForm()
	token := r.PostForm.Get("_csrf")
	want := s.csrfToken(table)
	if token == "" || subtle.ConstantTimeCompare([]byte(token), []byte(want)) != 1 {
		http.Error(w, "CSRF 校验失败", http.StatusForbidden)
		return false
	}
	return true
}

// Register 泛型注册模型 T（反射读 orm 元数据）并返回其 ModelAdmin 句柄；
// 同一张表重复注册会覆盖旧配置。
func Register[T any](s *Site, opts Options) *ModelAdmin[T] {
	a := &ModelAdmin[T]{site: s, opts: opts.normalize(), info: orm.MetaOf[T]()}
	s.add(a)
	return a
}

// add 登记一个模型后台。
func (s *Site) add(a resource) {
	table := a.meta().Table
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.entries[table]; !ok {
		s.order = append(s.order, table)
	}
	s.entries[table] = a
}

// lookup 按表名找已注册的模型后台。
func (s *Site) lookup(table string) (resource, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r, ok := s.entries[table]
	return r, ok
}

// Handler 返回后台的 http.Handler，路由见包注释。
func (s *Site) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/admin/", s.serveAdmin)
	return mux
}

// serveAdmin 把 /admin/... 的路径拆成 table/pk/action 后分发。
func (s *Site) serveAdmin(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/admin/"), "/")
	if rest == "" {
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		s.serveIndex(w)
		return
	}
	parts := strings.Split(rest, "/")
	table := parts[0]
	res, ok := s.lookup(table)
	if !ok {
		http.Error(w, fmt.Sprintf("未注册的表: %s", table), http.StatusNotFound)
		return
	}
	base := "/admin/" + table + "/"
	switch {
	case len(parts) == 1:
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		if !s.checkAuth(w, r, res, "view") {
			return
		}
		s.serveList(w, r, table, res, base)
	case len(parts) == 2 && parts[1] == "new":
		switch r.Method {
		case http.MethodGet:
			if !s.checkAuth(w, r, res, "add") {
				return
			}
			s.serveForm(w, r, table, res, base, "", http.StatusOK, nil, nil)
		case http.MethodPost:
			if !s.checkAuth(w, r, res, "add") {
				return
			}
			s.serveCreate(w, r, table, res, base)
		default:
			methodNotAllowed(w, "GET, POST")
		}
	case len(parts) == 2 && parts[1] == "action":
		if r.Method != http.MethodPost {
			methodNotAllowed(w, http.MethodPost)
			return
		}
		if !s.checkAuth(w, r, res, "change") {
			return
		}
		s.serveBulkAction(w, r, table, res, base)
	case len(parts) == 3 && parts[2] == "change":
		switch r.Method {
		case http.MethodGet:
			if !s.checkAuth(w, r, res, "change") {
				return
			}
			s.serveForm(w, r, table, res, base, parts[1], http.StatusOK, nil, nil)
		case http.MethodPost:
			if !s.checkAuth(w, r, res, "change") {
				return
			}
			s.serveUpdate(w, r, table, res, base, parts[1])
		default:
			methodNotAllowed(w, "GET, POST")
		}
	case len(parts) == 3 && parts[2] == "delete":
		if r.Method != http.MethodPost {
			methodNotAllowed(w, http.MethodPost)
			return
		}
		if !s.checkAuth(w, r, res, "delete") {
			return
		}
		s.serveDelete(w, r, table, res, base, parts[1])
	case len(parts) == 5 && parts[2] == "inline" && parts[4] == "new":
		if r.Method != http.MethodPost {
			methodNotAllowed(w, http.MethodPost)
			return
		}
		s.serveInlineNew(w, r, table, res, base, parts[1], parts[3])
	case len(parts) == 6 && parts[2] == "inline" && parts[4] == "delete":
		if r.Method != http.MethodPost {
			methodNotAllowed(w, http.MethodPost)
			return
		}
		s.serveInlineDelete(w, r, table, res, base, parts[1], parts[3], parts[5])
	default:
		http.Error(w, "页面不存在", http.StatusNotFound)
	}
}

// actionInfo 是列表页批量操作下拉框的一个选项。
type actionInfo struct {
	Name  string
	Label string
}

// serveBulkAction 处理列表页的批量操作提交（POST /admin/<table>/action/）。
// 表单字段：action（操作名）、pk（可重复，勾选的主键）、_csrf。
func (s *Site) serveBulkAction(w http.ResponseWriter, r *http.Request, table string, res resource, base string) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "表单解析失败", http.StatusBadRequest)
		return
	}
	if !s.verifyCSRF(w, r, table) {
		return
	}
	name := r.PostForm.Get("action")
	if name == "" {
		http.Error(w, "缺少 action 参数", http.StatusBadRequest)
		return
	}
	pks := r.PostForm["pk"]
	if len(pks) == 0 {
		http.Error(w, "未选择任何记录", http.StatusBadRequest)
		return
	}
	if _, err := res.runAction(r.Context(), name, pks); err != nil {
		if errors.Is(err, errUnknownAction) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		s.handleError(w, r, res, base, "", err)
		return
	}
	http.Redirect(w, r, base, http.StatusSeeOther)
}

// columnLink 是列表表头的一列及其排序链接。
type columnLink struct {
	Name    string
	AscURL  string
	DescURL string
}

// filterInput 是列表页筛选表单的一个输入框。
type filterInput struct {
	Name  string
	Value string
}

// listPage 是列表模板的数据。
type listPage struct {
	Table        string
	Base         string
	Columns      []columnLink
	Rows         []listRow
	Total        int64
	Page         int
	Pages        int
	PerPage      int
	Q            string
	Sort         string
	Filters      []filterInput
	SearchFields []string
	PrevURL      string
	NextURL      string
	CSRFToken    string
	Actions      []actionInfo
}

// formPage 是新建/编辑表单模板的数据。
type formPage struct {
	Title     string
	Action    string
	Base      string
	Fields    []formField
	Errors    []string
	Inlines   []inlinePage
	CSRFToken string
}

// indexPage 是索引页模板的数据。
type indexPage struct {
	Tables []indexTable
}

// indexTable 是索引页的一个表条目。
type indexTable struct {
	Table string
	URL   string
}

// serveIndex 渲染已注册表的索引页。
func (s *Site) serveIndex(w http.ResponseWriter) {
	s.mu.RLock()
	tables := append([]string(nil), s.order...)
	s.mu.RUnlock()
	data := indexPage{Tables: make([]indexTable, 0, len(tables))}
	for _, t := range tables {
		data.Tables = append(data.Tables, indexTable{Table: t, URL: "/admin/" + t + "/"})
	}
	renderPage(w, http.StatusOK, "index", data)
}

// serveList 渲染列表页：读取 q/page/sort/筛选参数，查询后交给模板。
func (s *Site) serveList(w http.ResponseWriter, r *http.Request, table string, res resource, base string) {
	ctx := r.Context()
	query := r.URL.Query()
	params := listParams{Q: query.Get("q"), Sort: query.Get("sort"), Filters: map[string]string{}}
	if v := query.Get("page"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			params.Page = n
		}
	}
	opts := res.options()
	filters := make([]filterInput, 0, len(opts.ListFilter))
	for _, name := range opts.ListFilter {
		f := res.meta().LookupField(name)
		if f == nil {
			continue
		}
		// 筛选参数用 f_ 前缀，避免与 q/page/sort 撞名互相覆盖；
		// 同时兼容旧的裸列名请求（如 ?status=published）。
		value := query.Get("f_" + f.Column)
		if value == "" {
			value = query.Get(f.Column)
		}
		if value == "" {
			value = query.Get(f.GoName)
		}
		params.Filters[f.Column] = value
		filters = append(filters, filterInput{Name: "f_" + f.Column, Value: value})

		// 后缀筛选：?f_<col>__<suffix>=<v>，同一列可叠加多个后缀条件（AND）。
		suffixPrefix := "f_" + f.Column + "__"
		for _, sf := range filterSuffixes {
			key := suffixPrefix + sf.Suffix
			sv := query.Get(key)
			filters = append(filters, filterInput{Name: key, Value: sv})
			if strings.TrimSpace(sv) != "" {
				params.Conditions = append(params.Conditions, filterCondition{
					Column: f.Column, Op: sf.Op, Value: sv,
				})
			}
		}
		// 未知后缀直接 400，避免静默忽略用户写错的筛选条件。
		for key := range query {
			if !strings.HasPrefix(key, suffixPrefix) {
				continue
			}
			suffix := strings.TrimPrefix(key, suffixPrefix)
			if _, ok := filterSuffixSet[suffix]; ok {
				continue
			}
			s.handleError(w, r, res, base, "", &ValidationError{Messages: []string{
				fmt.Sprintf("筛选字段 %s 使用了未知后缀: %s", f.Column, suffix),
			}})
			return
		}
	}

	result, err := res.list(ctx, params)
	if err != nil {
		s.handleError(w, r, res, base, "", err)
		return
	}

	cols := make([]columnLink, 0, len(result.Columns))
	for _, c := range result.Columns {
		asc := buildListURL(base, listParams{Q: params.Q, Sort: c, Filters: params.Filters, Conditions: params.Conditions}, 1)
		desc := buildListURL(base, listParams{Q: params.Q, Sort: "-" + c, Filters: params.Filters, Conditions: params.Conditions}, 1)
		cols = append(cols, columnLink{Name: c, AscURL: asc, DescURL: desc})
	}
	page := listPage{
		Table: table, Base: base, Columns: cols, Rows: result.Rows,
		Total: result.Total, Page: result.Page, Pages: result.Pages, PerPage: result.PerPage,
		Q: params.Q, Sort: params.Sort, Filters: filters, SearchFields: opts.SearchFields,
		CSRFToken: s.csrfToken(table), Actions: res.actions(),
	}
	if result.Page > 1 {
		page.PrevURL = buildListURL(base, params, result.Page-1)
	}
	if result.Page < result.Pages {
		page.NextURL = buildListURL(base, params, result.Page+1)
	}
	renderPage(w, http.StatusOK, "list", page)
}

// buildListURL 用当前查询参数（含页码）拼出列表页 URL。
func buildListURL(base string, params listParams, page int) string {
	vs := url.Values{}
	if params.Q != "" {
		vs.Set("q", params.Q)
	}
	if params.Sort != "" {
		vs.Set("sort", params.Sort)
	}
	for k, v := range params.Filters {
		if v != "" {
			vs.Set("f_"+k, v)
		}
	}
	for _, c := range params.Conditions {
		vs.Set("f_"+c.Column+"__"+string(c.Op), c.Value)
	}
	if page > 1 {
		vs.Set("page", strconv.Itoa(page))
	}
	if enc := vs.Encode(); enc != "" {
		return base + "?" + enc
	}
	return base
}

// serveForm 渲染新建表单（pk 为空）或编辑表单（pk 非空）。
func (s *Site) serveForm(w http.ResponseWriter, r *http.Request, table string, res resource, base, pk string, status int, errs []string, submitted map[string]string) {
	values := submitted
	if values == nil {
		// 没有用户提交值（GET）时从库里取当前记录；新建表单拿到空 map。
		got, err := res.values(r.Context(), pk)
		if err != nil {
			s.handleError(w, r, res, base, pk, err)
			return
		}
		values = got
	}
	forUpdate := pk != ""
	title := "新建 " + table
	action := base + "new/"
	if forUpdate {
		title = "编辑 " + table + " #" + pk
		action = base + url.PathEscape(pk) + "/change/"
	}
	var inlines []inlinePage
	if forUpdate && len(res.options().Inlines) > 0 {
		pages, err := buildInlinePages(r.Context(), s.db.Pool, res.options().Inlines, base, pk, s.csrfToken(table))
		if err != nil {
			s.handleError(w, r, res, base, pk, err)
			return
		}
		inlines = pages
	}
	renderPage(w, status, "form", formPage{
		Title: title, Action: action, Base: base,
		Fields:    buildFormFields(res.meta(), values, forUpdate),
		Errors:    errs,
		Inlines:   inlines,
		CSRFToken: s.csrfToken(table),
	})
}

// formValues 把已解析的 POST 表单转成「列名→文本」。
func formValues(r *http.Request) map[string]string {
	out := make(map[string]string, len(r.PostForm))
	for k, vs := range r.PostForm {
		if len(vs) > 0 {
			out[k] = vs[0]
		}
	}
	return out
}

// serveCreate 处理新建表单提交：成功 303 跳到新记录的编辑页，校验失败 400 回显。
func (s *Site) serveCreate(w http.ResponseWriter, r *http.Request, table string, res resource, base string) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "表单解析失败", http.StatusBadRequest)
		return
	}
	if !s.verifyCSRF(w, r, table) {
		return
	}
	vals := formValues(r)
	pk, err := res.create(r.Context(), vals)
	if err != nil {
		s.handleError(w, r, res, base, "", err)
		return
	}
	http.Redirect(w, r, base+url.PathEscape(pk)+"/change/", http.StatusSeeOther)
}

// serveUpdate 处理编辑表单提交：成功 303 跳回列表，校验失败 400 回显。
func (s *Site) serveUpdate(w http.ResponseWriter, r *http.Request, table string, res resource, base, pk string) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "表单解析失败", http.StatusBadRequest)
		return
	}
	if !s.verifyCSRF(w, r, table) {
		return
	}
	if err := res.update(r.Context(), pk, formValues(r)); err != nil {
		s.handleError(w, r, res, base, pk, err)
		return
	}
	http.Redirect(w, r, base, http.StatusSeeOther)
}

// serveDelete 处理删除提交：成功 303 跳回列表，主键不存在 404。
func (s *Site) serveDelete(w http.ResponseWriter, r *http.Request, table string, res resource, base, pk string) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "表单解析失败", http.StatusBadRequest)
		return
	}
	if !s.verifyCSRF(w, r, table) {
		return
	}
	if err := res.delete(r.Context(), pk); err != nil {
		s.handleError(w, r, res, base, pk, err)
		return
	}
	http.Redirect(w, r, base, http.StatusSeeOther)
}

// handleError 把内部错误映射为响应：校验失败 400（带用户输入回显表单）、主键/记录不存在 404、其余 500。
func (s *Site) handleError(w http.ResponseWriter, r *http.Request, res resource, base, pk string, err error) {
	var ve *ValidationError
	if errors.As(err, &ve) {
		// 表单提交失败：400 重渲染表单并回显用户刚填的内容；筛选参数错误则只返回错误文本。
		if r.Method == http.MethodPost {
			_ = r.ParseForm()
			s.serveForm(w, r, res.meta().Table, res, base, pk, http.StatusBadRequest, ve.Messages, formValues(r))
			return
		}
		http.Error(w, ve.Error(), http.StatusBadRequest)
		return
	}
	if errors.Is(err, orm.ErrNotFound) {
		http.Error(w, "记录不存在", http.StatusNotFound)
		return
	}
	// 内部错误不把原文回显给客户端（可能含 SQL/列名等库内部信息），只写日志。
	log.Printf("admin: %s %s 内部错误: %v", r.Method, r.URL.Path, err)
	http.Error(w, "服务器内部错误", http.StatusInternalServerError)
}

// methodNotAllowed 返回 405 并声明允许的方法。
func methodNotAllowed(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	http.Error(w, "方法不允许，允许: "+allow, http.StatusMethodNotAllowed)
}

// renderPage 先渲染到缓冲区再写出，保证出错时能返回正确的状态码。
func renderPage(w http.ResponseWriter, status int, name string, data any) {
	var buf bytes.Buffer
	if err := pageTmpl.ExecuteTemplate(&buf, name, data); err != nil {
		http.Error(w, "模板渲染失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}
