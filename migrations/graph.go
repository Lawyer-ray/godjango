package migrations

import "fmt"

// topoSort 对 names 做稳定拓扑排序：deps[name] 是 name 依赖的迁移文件名。
// 不在 names 里的依赖视为已满足（调用方负责判断它是已应用还是缺失）而被忽略。
// 平级（互不依赖）的迁移保持 names 传入的顺序，因此调用方按文件名升序传入时
// 得到的就是「稳定拓扑排序」（无依赖关系的旧迁移仍按文件名顺序）。
// 依赖成环（含自依赖）时返回错误，错误信息里列出环上的迁移文件名。
func topoSort(names []string, deps map[string][]string) ([]string, error) {
	inSet := make(map[string]bool, len(names))
	for _, name := range names {
		inSet[name] = true
	}
	indegree := make(map[string]int, len(names))
	dependents := make(map[string][]string, len(names))
	for _, name := range names {
		indegree[name] = 0
	}
	for _, name := range names {
		for _, dep := range deps[name] {
			if !inSet[dep] {
				continue
			}
			indegree[name]++
			dependents[dep] = append(dependents[dep], name)
		}
	}

	ordered := make([]string, 0, len(names))
	done := make(map[string]bool, len(names))
	for len(ordered) < len(names) {
		// 每步在所有「依赖已满足」的迁移里挑 names 顺序最靠前的一份，
		// 保证互不依赖的迁移维持传入顺序（稳定拓扑排序）。
		next := ""
		for _, name := range names {
			if !done[name] && indegree[name] == 0 {
				next = name
				break
			}
		}
		if next == "" {
			remaining := make([]string, 0, len(names)-len(ordered))
			for _, name := range names {
				if !done[name] {
					remaining = append(remaining, name)
				}
			}
			return nil, fmt.Errorf("migrations: 迁移依赖存在循环: %v", remaining)
		}
		done[next] = true
		ordered = append(ordered, next)
		for _, d := range dependents[next] {
			indegree[d]--
		}
	}
	return ordered, nil
}

// planPending 计算本次待应用迁移的拓扑序，并返回这些迁移解析好的文件内容。
// names 是目录内全部迁移文件名（文件名升序）；applied 是记录表里已应用的集合。
// 未应用的迁移按依赖拓扑排序（互不依赖的保持文件名顺序）；每个依赖必须已应用
// （在 applied 里）或也在本批待应用集合中，否则报依赖缺失；文件读取/解析失败、
// 循环依赖同样返回错误。
func planPending(dir string, names []string, applied map[string]bool) ([]string, map[string]*MigrationFile, error) {
	files := map[string]*MigrationFile{}
	pending := []string{}
	pendingSet := map[string]bool{}
	for _, name := range names {
		if applied[name] {
			continue
		}
		mf, err := readMigration(dir, name)
		if err != nil {
			return nil, nil, err
		}
		files[name] = mf
		pending = append(pending, name)
		pendingSet[name] = true
	}

	deps := make(map[string][]string, len(pending))
	for _, name := range pending {
		for _, dep := range files[name].Dependencies {
			if !applied[dep] && !pendingSet[dep] {
				return nil, nil, fmt.Errorf("migrations: 迁移 %s 依赖的 %s 既不在迁移目录里也未应用", name, dep)
			}
			deps[name] = append(deps[name], dep)
		}
	}

	ordered, err := topoSort(pending, deps)
	if err != nil {
		return nil, nil, err
	}
	return ordered, files, nil
}
