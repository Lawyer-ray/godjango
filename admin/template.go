package admin

import "html/template"

// 页面模板全部内嵌为字符串，用 html/template 渲染以自动转义（防 XSS）。
var pageTmpl = template.Must(template.New("admin").Parse(listTemplate + formTemplate + indexTemplate))

// listTemplate 是列表页模板：搜索/筛选表单、可排序表头、行内编辑与删除、分页链接。
const listTemplate = `{{define "list"}}<!doctype html>
<html lang="zh"><head><meta charset="utf-8"><title>{{.Table}} · godjango admin</title></head>
<body>
<h1>{{.Table}}</h1>
<p><a href="{{.Base}}new/">新建</a> · 共 {{.Total}} 条，第 {{.Page}}/{{.Pages}} 页（每页 {{.PerPage}} 条）</p>
<form method="get" action="{{.Base}}">
{{if .SearchFields}}<label>搜索 <input type="search" name="q" value="{{.Q}}"></label>{{end}}
{{range .Filters}} <label>{{.Name}} <input type="text" name="{{.Name}}" value="{{.Value}}"></label>{{end}}
<button type="submit">查询</button>
</form>
{{if .Actions}}<form id="bulk-form" method="post" action="{{.Base}}action/">
<input type="hidden" name="_csrf" value="{{.CSRFToken}}">
<label>批量操作 <select name="action">{{range .Actions}}<option value="{{.Name}}">{{.Label}}</option>{{end}}</select></label>
<button type="submit">执行</button>
</form>{{end}}
<table border="1" cellpadding="4" cellspacing="0">
<thead><tr>
{{if .Actions}}<th>选</th>{{end}}
{{range .Columns}}<th><a href="{{.AscURL}}">{{.Name}}</a> <a href="{{.DescURL}}" title="降序">↓</a></th>{{end}}
<th>操作</th>
</tr></thead>
<tbody>
{{range .Rows}}<tr>
{{if $.Actions}}<td><input type="checkbox" name="pk" value="{{.PK}}" form="bulk-form"></td>{{end}}
<td>{{.PK}}</td>
{{range .Cells}}<td>{{.}}</td>{{end}}
<td><a href="{{$.Base}}{{.PKURL}}/change/">编辑</a>
<form method="post" action="{{$.Base}}{{.PKURL}}/delete/" style="display:inline"><input type="hidden" name="_csrf" value="{{$.CSRFToken}}"><button type="submit">删除</button></form></td>
</tr>{{end}}
</tbody>
</table>
<p>{{if .PrevURL}}<a href="{{.PrevURL}}">上一页</a>{{end}} {{if .NextURL}}<a href="{{.NextURL}}">下一页</a>{{end}}</p>
</body></html>{{end}}`

// formTemplate 是新建/编辑表单模板：控件类型由字段反射结果决定。
const formTemplate = `{{define "form"}}<!doctype html>
<html lang="zh"><head><meta charset="utf-8"><title>{{.Title}} · godjango admin</title></head>
<body>
<h1>{{.Title}}</h1>
{{if .Errors}}<ul class="errors">{{range .Errors}}<li>{{.}}</li>{{end}}</ul>{{end}}
<form method="post" action="{{.Action}}">
<input type="hidden" name="_csrf" value="{{.CSRFToken}}">
{{range .Fields}}<p><label>{{.Label}} {{if eq .InputType "checkbox"}}<input type="checkbox" name="{{.Name}}"{{if .Checked}} checked{{end}}>{{else if eq .InputType "textarea"}}<textarea name="{{.Name}}" rows="4" cols="40">{{.Value}}</textarea>{{else}}<input type="{{.InputType}}" name="{{.Name}}" value="{{.Value}}"{{if eq .InputType "number"}} step="any"{{end}}>{{end}}</label></p>
{{end}}<p><button type="submit">保存</button> <a href="{{.Base}}">返回列表</a></p>
</form>
{{range .Inlines}}
<h2>{{.Table}}</h2>
<table border="1" cellpadding="4" cellspacing="0">
<thead><tr>{{range .Columns}}<th>{{.}}</th>{{end}}<th>操作</th></tr></thead>
<tbody>
{{range .Rows}}<tr>{{range .Cells}}<td>{{.}}</td>{{end}}<td><form method="post" action="{{.DeleteURL}}" style="display:inline"><input type="hidden" name="_csrf" value="{{$.CSRFToken}}"><button type="submit">删除</button></form></td></tr>{{end}}
</tbody>
</table>
<form method="post" action="{{.NewAction}}">
<input type="hidden" name="_csrf" value="{{.CSRFToken}}">
{{range .Fields}}<label>{{.Label}} <input type="text" name="{{.Name}}"></label>{{end}}
<button type="submit">添加</button>
</form>
{{end}}
</body></html>{{end}}`

// indexTemplate 是已注册表的索引页模板。
const indexTemplate = `{{define "index"}}<!doctype html>
<html lang="zh"><head><meta charset="utf-8"><title>godjango admin</title></head>
<body>
<h1>godjango admin</h1>
<ul>{{range .Tables}}<li><a href="{{.URL}}">{{.Table}}</a></li>{{end}}</ul>
</body></html>{{end}}`
