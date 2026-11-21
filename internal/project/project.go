// Package project 定义项目模型与本机注册表（projects.json）。
package project

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type Kind string

const (
	KindMaven  Kind = "maven"
	KindGradle Kind = "gradle"
	KindJar    Kind = "jar"
	// KindExec 是自定义命令行：给非标准的 Spring Boot 工程（比如用公司内部脚本
	// 启动的）留一个出口，也让端到端验证能用一个不依赖 Maven 的进程。
	KindExec Kind = "exec"
)

// LaunchConfig 是一次启动所需的全部参数。
type LaunchConfig struct {
	ID        string            `json:"id"`
	Label     string            `json:"label"`
	Task      string            `json:"task"` // "spring-boot:run" / "bootRun" / "-jar app.jar" / 原始命令行(KindExec)
	Profile   string            `json:"profile,omitempty"`
	Args      []string          `json:"args,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	JdkPath   string            `json:"jdkPath,omitempty"`
	Port      int               `json:"port,omitempty"`
	Readiness []string          `json:"readiness,omitempty"`
	StopGrace string            `json:"stopGrace,omitempty"`
	// MainClass 非空表示这是一条 direct-main 配置：Maven 解析 classpath 后，用单个 java JVM
	// 直接跑这个全限定类名，不再包一层 Maven JVM、也不 fork 应用 JVM。
	MainClass string `json:"mainClass,omitempty"`
	// SingleJVM 只对 spring-boot:run 有意义。nil 表示跟随默认（对 spring-boot:run 默认单 JVM）：
	// 插件 fork=false，应用直接跑进 Maven 这个 JVM 里，不再多 fork 一个 JVM —— 一个 Spring Boot
	// 项目从"mvn JVM + fork 的应用 JVM"两块堆，变成一块，这就是 IDEA 内存更省的同一件事。
	// 显式 *false 才恢复 fork，给那些非要隔离 JVM 的用户留后门。
	SingleJVM *bool `json:"singleJVM,omitempty"`
	// Module 非空表示这条配置属于某个子模块（Gradle 的 :a:b / Maven 的 <module> 相对路径）。
	// GUI 左侧模块列表靠它把"选中模块"映射成"该模块的启动/打包配置"，
	// 与 jrunner 的"每个模块一行、各自跑/打包"是同一件事。
	Module string `json:"module,omitempty"`
	// Build 标记这是一次性构建任务（package / build / jib），不是常驻服务：
	// 它没有"就绪"这回事，进程退出就是结论，Manager 不该为它跑就绪探测与慢启动告警。
	Build bool `json:"build,omitempty"`
}

type Project struct {
	ID             string         `json:"id"`
	Name           string         `json:"name"`
	Dir            string         `json:"dir"`
	Kind           Kind           `json:"kind"`
	Configs        []LaunchConfig `json:"configs"`
	Active         string         `json:"active"`
	AddedAt        time.Time      `json:"addedAt"`
	Notes          []string       `json:"notes,omitempty"`
	Profiles       []string       `json:"profiles,omitempty"` // Spring profiles from application-*.yaml
	DefaultProfile string         `json:"defaultProfile,omitempty"`
	// Modules 是检测到的子模块（Gradle settings 的 include / Maven 根 pom 的 <modules>），
	// 带前导冒号的 Gradle 路径会在展示时去掉。它只是事实清单，能不能跑由 Configs 决定。
	Modules []string `json:"modules,omitempty"`
	// RequiredJava 是工程声明的 JDK 主版本（toolchain / sourceCompatibility / maven.compiler.source），
	// 0 表示没声明。GUI 拿它和本机已装 JDK 对一下，就能提前说"你缺 JDK 17"。
	RequiredJava int `json:"requiredJava,omitempty"`
	// Revision 是这个项目配置的乐观并发代数：每次改动（Add/ReDetect/SetProfile）
	// 就 +1，首个版本是 1。写方带着它读到的代数回来；对不上说明中间被人改过，
	// 直接拒绝而不是静默覆盖——论文里 resolution 一致性要求"改的是当前视图"。
	Revision uint64 `json:"revision,omitempty"`
}

func NormalizeDir(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	return filepath.Clean(abs), nil
}

func IDFor(dir string) string {
	key := strings.ToLower(filepath.ToSlash(filepath.Clean(dir)))
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])[:12]
}

// ActiveConfig 返回当前选中的启动配置，缺失时回落到第一个。
func (p *Project) ActiveConfig() (*LaunchConfig, error) {
	if len(p.Configs) == 0 {
		return nil, fmt.Errorf("项目 %s 没有可用的启动配置", p.Name)
	}
	for i := range p.Configs {
		if p.Configs[i].ID == p.Active {
			return &p.Configs[i], nil
		}
	}
	return &p.Configs[0], nil
}

func (p *Project) Config(id string) (*LaunchConfig, error) {
	for i := range p.Configs {
		if p.Configs[i].ID == id {
			return &p.Configs[i], nil
		}
	}
	return nil, fmt.Errorf("项目 %s 不存在启动配置 %q", p.Name, id)
}

// Clone 深拷贝所有切片/映射/指针字段。注册表是"唯一真相"，任何把它交出去的
// 通道都必须给副本：否则读路径（view 遍历 Configs）和写路径（Put 替换切片）
// 会抢同一块内存，go test -race 直接报 data race。
func (p *Project) Clone() *Project {
	c := *p
	if p.Configs != nil {
		c.Configs = make([]LaunchConfig, len(p.Configs))
		for i := range p.Configs {
			cc := p.Configs[i]
			if cc.Args != nil {
				cc.Args = append([]string(nil), cc.Args...)
			}
			if cc.Env != nil {
				cc.Env = cloneStringMap(cc.Env)
			}
			if cc.Readiness != nil {
				cc.Readiness = append([]string(nil), cc.Readiness...)
			}
			if cc.SingleJVM != nil {
				v := *cc.SingleJVM
				cc.SingleJVM = &v
			}
			c.Configs[i] = cc
		}
	}
	c.Notes = append([]string(nil), p.Notes...)
	c.Profiles = append([]string(nil), p.Profiles...)
	c.Modules = append([]string(nil), p.Modules...)
	return &c
}

func cloneStringMap(m map[string]string) map[string]string {
	if m == nil {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

type Registry struct {
	mu   sync.Mutex
	path string
	m    map[string]*Project
}

func LoadRegistry(path string) (*Registry, error) {
	r := &Registry{path: path, m: map[string]*Project{}}
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return r, nil
	}
	if err != nil {
		return nil, err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return r, nil
	}
	var list []*Project
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("解析 %s 失败: %w", path, err)
	}
	for _, p := range list {
		if p != nil && p.ID != "" {
			r.m[p.ID] = p
		}
	}
	return r, nil
}

func (r *Registry) saveLocked() error {
	list := r.snapshotLocked()
	raw, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(r.path), 0o700); err != nil {
		return err
	}
	tmp := r.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, r.path)
}

// RevisionConflict 是乐观并发冲突：写方带着旧代数回来，但注册表已经前进。
type RevisionConflict struct {
	Name     string
	Expected uint64
	Actual   uint64
}

func (e *RevisionConflict) Error() string {
	return fmt.Sprintf("项目 %s 的配置已被改动（你基于第 %d 版，现在是第 %d 版），请刷新后重试",
		e.Name, e.Expected, e.Actual)
}

// Put 整体替换一个项目。注册表存副本，并按"已存在就 +1、新建就 1"推进代数。
func (r *Registry) Put(p *Project) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := p.Clone()
	if _, ok := r.m[cp.ID]; ok {
		cp.Revision = r.m[cp.ID].Revision + 1
	} else if cp.Revision == 0 {
		cp.Revision = 1
	}
	r.m[cp.ID] = cp
	return r.saveLocked()
}

// Update 是唯一安全的写入口：在锁内解析、检查代数、应用变更、落盘。
// expect 是写方读到的那版代数；0 表示不检查（新建/兼容老客户端）。
func (r *Registry) Update(id string, expect uint64, mutate func(p *Project) error) (*Project, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.m[id]
	if !ok {
		return nil, fmt.Errorf("项目 %s 不存在", id)
	}
	if expect != 0 && p.Revision != expect {
		return nil, &RevisionConflict{Name: p.Name, Expected: expect, Actual: p.Revision}
	}
	if err := mutate(p); err != nil {
		return nil, err
	}
	p.Revision++
	if err := r.saveLocked(); err != nil {
		return nil, err
	}
	return p.Clone(), nil
}

func (r *Registry) Remove(id string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.m[id]; !ok {
		return false, nil
	}
	delete(r.m, id)
	return true, r.saveLocked()
}

func (r *Registry) Get(id string) (*Project, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.m[id]
	if !ok {
		return nil, false
	}
	return p.Clone(), true
}

// Resolve 接受项目 id、id 前缀或名称（名称不唯一时报错，不猜），返回副本。
func (r *Registry) Resolve(key string) (*Project, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, err := r.resolveLocked(key)
	if err != nil {
		return nil, err
	}
	return p.Clone(), nil
}

func (r *Registry) resolveLocked(key string) (*Project, error) {
	if p, ok := r.m[key]; ok {
		return p, nil
	}
	var prefix []*Project
	var named []*Project
	for _, p := range r.m {
		if strings.HasPrefix(p.ID, key) {
			prefix = append(prefix, p)
		}
		if strings.EqualFold(p.Name, key) {
			named = append(named, p)
		}
	}
	if len(named) == 1 {
		return named[0], nil
	}
	if len(named) > 1 {
		return nil, fmt.Errorf("名称 %q 对应多个项目，请改用 id：%s", key, joinIDs(named))
	}
	if len(prefix) == 1 {
		return prefix[0], nil
	}
	if len(prefix) > 1 {
		return nil, fmt.Errorf("id 前缀 %q 命中多个项目：%s", key, joinIDs(prefix))
	}

	// 目录也能当项目用。本机实测：用户对着仓库根 `D:\liugang\lgsy-app` 执行 start，
	// 而注册的是根下面的 start 模块——只认 id/名称就得到一句"未找到项目"，
	// 看不出那个目录其实就属于已经注册过的项目。
	if abs, err := filepath.Abs(key); err == nil {
		want := strings.ToLower(filepath.ToSlash(filepath.Clean(abs)))
		var dirs []*Project
		for _, p := range r.m {
			got := strings.ToLower(filepath.ToSlash(filepath.Clean(p.Dir)))
			if got == want || strings.HasPrefix(got, want+"/") || strings.HasPrefix(want, got+"/") {
				dirs = append(dirs, p)
			}
		}
		if len(dirs) == 1 {
			return dirs[0], nil
		}
		if len(dirs) > 1 {
			return nil, fmt.Errorf("目录 %q 关联到多个项目，请改用 id：%s", key, joinIDs(dirs))
		}
		if st, err := os.Stat(abs); err == nil && st.IsDir() {
			return nil, fmt.Errorf("%q 是个目录，但里面没有已注册的项目（先 runlite add %q）", key, key)
		}
	}

	return nil, fmt.Errorf("未找到项目 %q（先 runlite add <目录>）", key)
}

func joinIDs(ps []*Project) string {
	ids := make([]string, 0, len(ps))
	for _, p := range ps {
		ids = append(ids, p.ID+":"+p.Name)
	}
	sort.Strings(ids)
	return strings.Join(ids, ", ")
}

func (r *Registry) Snapshot() []*Project {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.snapshotLocked()
}

// snapshotLocked 是 Snapshot 的不加锁版本：saveLocked 已经在锁内，
// 再调 Snapshot 会死锁（sync.Mutex 不可重入）。返回副本，读路径和写路径
// 因此不会共用同一个 slice。
func (r *Registry) snapshotLocked() []*Project {
	out := make([]*Project, 0, len(r.m))
	for _, p := range r.m {
		out = append(out, p.Clone())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
