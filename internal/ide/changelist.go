package ide

// 变更列表（changelist）：IDEA 的 Local Changes 里那种"把若干文件归到一个待提交
// 分组"的概念。它属于 IDE 的工作模型，不属于 git，所以存在 daemon 主目录而不是
// 仓库里——不往用户仓库写 .runlite/。
//
// 存储按项目 id 分文件：<home>/changelists/<projectID>.json。写回先落 .tmp 再
// rename，和 settings.json 一样避免半份文件。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const DefaultChangelist = "Default Changelist"

type Changelist struct {
	Name  string   `json:"name"`
	Paths []string `json:"paths,omitempty"`
}

type ChangelistStore struct {
	dir string
}

func NewChangelistStore(home string) *ChangelistStore {
	return &ChangelistStore{dir: filepath.Join(home, "changelists")}
}

func (s *ChangelistStore) path(projectID string) string {
	name := strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r == ':' || r == '*' || r == '?' || r == '"' || r == '<' || r == '>' || r == '|' {
			return '_'
		}
		return r
	}, projectID)
	return filepath.Join(s.dir, name+".json")
}

func (s *ChangelistStore) Load(projectID string) ([]Changelist, error) {
	raw, err := os.ReadFile(s.path(projectID))
	if os.IsNotExist(err) {
		return []Changelist{{Name: DefaultChangelist}}, nil
	}
	if err != nil {
		return nil, err
	}
	var lists []Changelist
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &lists); err != nil {
			return nil, err
		}
	}
	return normalizeChangelists(lists), nil
}

func (s *ChangelistStore) Save(projectID string, lists []Changelist) error {
	lists = normalizeChangelists(lists)
	raw, err := json.MarshalIndent(lists, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	p := s.path(projectID)
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// normalizeChangelists 保证 Default 一定存在、名字不空不重、路径用斜杠且一个文件
// 只出现在一个列表里（后出现的优先，和 IDEA 的移动语义一致）。
func normalizeChangelists(in []Changelist) []Changelist {
	byName := map[string][]string{}
	var order []string
	add := func(name string) {
		if _, ok := byName[name]; !ok {
			byName[name] = nil
			order = append(order, name)
		}
	}
	add(DefaultChangelist)
	owner := map[string]string{}
	for _, cl := range in {
		name := strings.TrimSpace(cl.Name)
		if name == "" {
			continue
		}
		add(name)
	}
	// 反向遍历让"后面的赋值"覆盖前面的归属。
	for i := len(in) - 1; i >= 0; i-- {
		cl := in[i]
		name := strings.TrimSpace(cl.Name)
		if name == "" {
			continue
		}
		for j := len(cl.Paths) - 1; j >= 0; j-- {
			p := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(cl.Paths[j])), "/")
			if p == "" {
				continue
			}
			if _, taken := owner[p]; taken {
				continue
			}
			owner[p] = name
			byName[name] = append(byName[name], p)
		}
	}
	out := make([]Changelist, 0, len(order))
	for _, name := range order {
		paths := byName[name]
		sort.Strings(paths)
		out = append(out, Changelist{Name: name, Paths: paths})
	}
	return out
}

// ApplyChangelist 执行一个变更列表动作：create / delete / rename / assign。
// assign 的语义是"把这些文件移到目标列表"，从其它列表里删掉。
func ApplyChangelist(lists []Changelist, action, name string, paths []string, newName string) ([]Changelist, error) {
	name = strings.TrimSpace(name)
	switch action {
	case "create":
		if name == "" {
			return nil, os.ErrInvalid
		}
		lists = append(lists, Changelist{Name: name})
	case "delete":
		if name == DefaultChangelist {
			return nil, os.ErrInvalid
		}
		var out []Changelist
		moved := []string{}
		for _, cl := range lists {
			if cl.Name == name {
				moved = append(moved, cl.Paths...)
				continue
			}
			out = append(out, cl)
		}
		// 删掉列表不等于丢文件：路径回到默认列表。
		for i := range out {
			if out[i].Name == DefaultChangelist {
				out[i].Paths = append(out[i].Paths, moved...)
			}
		}
		lists = out
	case "rename":
		newName = strings.TrimSpace(newName)
		if name == DefaultChangelist || newName == "" {
			return nil, os.ErrInvalid
		}
		for i := range lists {
			if lists[i].Name == name {
				lists[i].Name = newName
			}
		}
	case "assign":
		if name == "" {
			return nil, os.ErrInvalid
		}
		move := map[string]bool{}
		for _, p := range paths {
			p = strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(p)), "/")
			if p != "" {
				move[p] = true
			}
		}
		found := false
		for _, cl := range lists {
			if cl.Name == name {
				found = true
			}
		}
		if !found {
			return nil, os.ErrInvalid
		}
		for i := range lists {
			kept := lists[i].Paths[:0]
			for _, p := range lists[i].Paths {
				if move[p] {
					continue
				}
				kept = append(kept, p)
			}
			lists[i].Paths = kept
			if lists[i].Name == name {
				for p := range move {
					lists[i].Paths = append(lists[i].Paths, p)
				}
			}
		}
	default:
		return nil, os.ErrInvalid
	}
	return normalizeChangelists(lists), nil
}
