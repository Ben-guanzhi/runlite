// Package effects 记录文件编辑的"可撤回效果"。
//
// 对应论文 §3.1 的最小实现：每一次会被撤回的上下文变换都返回一个逆操作，
// 由运行时（daemon）持有。撤回按 LIFO 次序逐条应用时精确回到该效果发生前
// 的状态（Theorem 16）；此外还支持**乱序撤回**（按编号撤回任意一条）与
// **重做**：写效果额外留一份正向载荷，撤回后能把当时写下的内容再写回去。
// 乱序撤回只保证应用该效果的逆，不保证回到它发生前的状态——它之后可能还有
// 别的效果改过同一文件。
//
// 这里刻意只把**可以独占并恢复的状态**纳入效果：项目目录里被 runlite 写入/
// 删掉的文件。git checkout 改动工作区、jib 推送镜像属于论文 §6.1 的
// emission（已经发出去的东西不能靠本地逆操作收回），不在本日志里假装可撤回。
package effects

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Kind 是效果的类型。写和删的逆操作不同：写的逆是"恢复旧内容/删掉新文件"，
// 删的逆永远是"把备份放回去"。
type Kind string

const (
	KindWrite  Kind = "write"
	KindDelete Kind = "delete"
)

// MaxPerProject 是每个项目保留的撤销深度。无限保留会把 ~/.runlite/effects
// 变成第二个项目目录；50 层足够覆盖一次误操作之后的所有后悔。
const MaxPerProject = 50

// Effect 是一次文件效果的完整描述。Backup 是相对效果根目录的路径，
// 指向写出前的旧内容（文件或目录树）；HadTarget=false 表示写入前不存在。
//
// Forward 是该效果"正向载荷"相对效果根目录的路径：写效果的新内容也留一份，
// 这样撤回之后还能重做（乱序撤回/重做需要双向载荷）。删除效果没有正向载荷，
// 它的正向就是"再删一次"。
type Effect struct {
	Seq       int64     `json:"seq"`
	ProjectID string    `json:"projectId"`
	Kind      Kind      `json:"kind"`
	Path      string    `json:"path"`
	Backup    string    `json:"backup,omitempty"`
	Forward   string    `json:"forward,omitempty"`
	HadTarget bool      `json:"hadTarget"`
	At        time.Time `json:"at"`
}

// forwardRoot 是正向载荷在效果备份目录里的位置。反向载荷仍直接放在效果目录下，
// 因此老记录（只有反向）读出来 Forward 为空，重做会明确报错而不是猜。
const forwardRoot = ".forward"

// ParseSeqList 解析 "3,1,5" 这样的批量撤回编号列表：每项必须是正整数、不得重复，
// 返回按 Seq 从大到小排好的列表。降序是刻意的：先撤较新的，让逆操作作用在更接近
// 该效果发生时的状态上，减少后续写入被旧逆操作顶掉的概率（乱序撤回的已知代价见
// RevertAt 的文档）。CLI 的 --seq N,M 与 GUI 的批量撤回对话框共用这一条规则；
// 解析失败返回错误且不产生任何副作用，调用方可以在发请求前拦住坏参数。
func ParseSeqList(spec string) ([]int64, error) {
	var seqs []int64
	seen := map[int64]bool{}
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, fmt.Errorf("编号列表里有空项：%q", spec)
		}
		n, err := strconv.ParseInt(part, 10, 64)
		if err != nil || n <= 0 {
			return nil, fmt.Errorf("编号列表里的项必须是正整数，%q 里出现 %q", spec, part)
		}
		if seen[n] {
			return nil, fmt.Errorf("编号 #%d 重复：%q", n, spec)
		}
		seen[n] = true
		seqs = append(seqs, n)
	}
	sort.Slice(seqs, func(i, j int) bool { return seqs[i] > seqs[j] })
	return seqs, nil
}

// Log 是每个项目一份的 JSON 日志，位于 ~/.runlite/effects/<projectId>.json。
// 备份内容放在 <effects>/<projectId>/<seq>/<相对路径>，与日志同一个根，
// 清理时一起删，不会留下孤儿文件。
type Log struct {
	dir string

	mu sync.Mutex
}

func New(dir string) *Log { return &Log{dir: dir} }

func (l *Log) file(projectID string) string {
	return filepath.Join(l.dir, projectID+".json")
}

// backupDir 是某个效果编号的备份根。
func (l *Log) backupDir(projectID string, seq int64) string {
	return filepath.Join(l.dir, projectID, strconv.FormatInt(seq, 10))
}

// Load 读出某个项目的效果栈（旧 -> 新）。文件不存在视为空栈。
func (l *Log) Load(projectID string) ([]Effect, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.loadLocked(projectID)
}

// ---- 持久化格式（带版本信封）----
//
// v0（历史格式）：文件是一个裸 []Effect 数组，没有 schemaVersion。
// v1（当前格式）：文件是 {"schemaVersion":1,"effects":[...]}。
//
// 读取同时兼容两者：看见 { 开头按信封解析，看见 [ 开头按裸数组解析。
// 省略/0 版本视为 v0。写入一律用 v1——所以老数据被任何一次写操作触及后
// 会自动升级，不需要用户手动迁移，也不需要一个"全量扫描升级"的命令。
// 显式拒绝比当前更新的版本，避免新版本程序写的格式被老程序静默降级写坏。
const currentSchemaVersion = 1

type stackEnvelope struct {
	SchemaVersion int      `json:"schemaVersion"`
	Effects       []Effect `json:"effects"`
}

// decodeStack 把文件内容解析成效果列表，兼容 v0 裸数组与 v1 信封。
// 空文件/不存在由调用方处理，这里只管有内容的字节。
func decodeStack(raw []byte) ([]Effect, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil, nil
	}
	if trimmed[0] == '[' {
		// v0：裸数组
		var out []Effect
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, fmt.Errorf("解析 v0 效果栈: %w", err)
		}
		return out, nil
	}
	var env stackEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("解析效果栈信封: %w", err)
	}
	if env.SchemaVersion > currentSchemaVersion {
		return nil, fmt.Errorf("效果栈格式是 v%d，本程序只支持到 v%d；请升级 runlite",
			env.SchemaVersion, currentSchemaVersion)
	}
	if env.SchemaVersion < 0 {
		return nil, fmt.Errorf("效果栈格式版本号非法: %d", env.SchemaVersion)
	}
	return env.Effects, nil
}

// encodeStack 用当前版本信封序列化。所有写入都走这里。
func encodeStack(es []Effect) ([]byte, error) {
	return json.MarshalIndent(stackEnvelope{
		SchemaVersion: currentSchemaVersion,
		Effects:       es,
	}, "", "  ")
}

func (l *Log) loadLocked(projectID string) ([]Effect, error) {
	raw, err := os.ReadFile(l.file(projectID))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeStack(raw)
}

func (l *Log) saveLocked(projectID string, es []Effect) error {
	if err := os.MkdirAll(l.dir, 0o700); err != nil {
		return err
	}
	raw, err := encodeStack(es)
	if err != nil {
		return err
	}
	tmp := l.file(projectID) + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, l.file(projectID))
}

func (l *Log) redoFile(projectID string) string {
	return filepath.Join(l.dir, projectID+".redo.json")
}

func (l *Log) loadRedoLocked(projectID string) ([]Effect, error) {
	raw, err := os.ReadFile(l.redoFile(projectID))
	if os.IsNotExist(err) || len(raw) == 0 {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeStack(raw)
}

func (l *Log) saveRedoLocked(projectID string, es []Effect) error {
	if err := os.MkdirAll(l.dir, 0o700); err != nil {
		return err
	}
	raw, err := encodeStack(es)
	if err != nil {
		return err
	}
	tmp := l.redoFile(projectID) + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, l.redoFile(projectID))
}

// ForwardPath 返回某个效果正向载荷的绝对路径。
func (l *Log) ForwardPath(projectID string, seq int64, rel string) string {
	return filepath.Join(l.backupDir(projectID, seq), forwardRoot, filepath.FromSlash(rel))
}

// Last 返回栈顶效果（最近一次）；空栈返回 false。
func (l *Log) Last(projectID string) (Effect, bool, error) {
	es, err := l.Load(projectID)
	if err != nil || len(es) == 0 {
		return Effect{}, false, err
	}
	return es[len(es)-1], true, nil
}

// At 在活动栈里按 Seq 找效果，返回它和它的下标；找不到 ok=false。
func (l *Log) At(projectID string, seq int64) (Effect, int, bool, error) {
	es, err := l.Load(projectID)
	if err != nil {
		return Effect{}, 0, false, err
	}
	for i, e := range es {
		if e.Seq == seq {
			return e, i, true, nil
		}
	}
	return Effect{}, 0, false, nil
}

// RemoveAt 从活动栈移除指定 Seq 的效果（乱序撤回用）。备份目录**保留**，
// 因为这条效果接下来要进重做栈，撤回和重做都还要它的载荷。
func (l *Log) RemoveAt(projectID string, seq int64) (Effect, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	es, err := l.loadLocked(projectID)
	if err != nil {
		return Effect{}, false, err
	}
	idx := indexOfSeq(es, seq)
	if idx < 0 {
		return Effect{}, false, nil
	}
	e := es[idx]
	es = append(es[:idx], es[idx+1:]...)
	if err := l.saveLocked(projectID, es); err != nil {
		return Effect{}, false, err
	}
	return e, true, nil
}

// Insert 按 Seq 把效果插回活动栈（重做用），保持栈按编号有序。
// 编号已存在时原地更新（幂等），不产生重复条目。
func (l *Log) Insert(projectID string, e Effect) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	es, err := l.loadLocked(projectID)
	if err != nil {
		return err
	}
	if idx := indexOfSeq(es, e.Seq); idx >= 0 {
		es[idx] = e
	} else {
		es = append(es, e)
		sort.SliceStable(es, func(i, j int) bool { return es[i].Seq < es[j].Seq })
	}
	return l.saveLocked(projectID, es)
}

// PushRedo 把已撤回的效果压入重做栈（末尾是最近撤回的）。
func (l *Log) PushRedo(e Effect) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	rs, err := l.loadRedoLocked(e.ProjectID)
	if err != nil {
		return err
	}
	rs = append(rs, e)
	dropped, rs := capLocked(rs)
	if err := l.saveRedoLocked(e.ProjectID, rs); err != nil {
		return err
	}
	for _, d := range dropped {
		if l.inActiveLocked(e.ProjectID, d.Seq) {
			continue
		}
		_ = os.RemoveAll(l.backupDir(e.ProjectID, d.Seq))
	}
	return nil
}

// PopRedo 弹出最近一次被撤回的效果；空栈返回 ok=false。
func (l *Log) PopRedo(projectID string) (Effect, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	rs, err := l.loadRedoLocked(projectID)
	if err != nil {
		return Effect{}, false, err
	}
	if len(rs) == 0 {
		return Effect{}, false, nil
	}
	e := rs[len(rs)-1]
	if err := l.saveRedoLocked(projectID, rs[:len(rs)-1]); err != nil {
		return Effect{}, false, err
	}
	return e, true, nil
}

// RedoList 返回重做栈，最近撤回的在前。
//
// 注意顺序：重做栈按**撤回次序**存（末尾是最近撤回的那条，PopRedo 从那里弹），
// 所以这里要反转数组，而不是按 Seq 排序。乱序撤回时两者会不一致——例如
// 先撤 #2 再撤 #1，重做会先 #1 后 #2，按 Seq 排会给出相反的顺序。
func (l *Log) RedoList(projectID string, limit int) ([]Effect, error) {
	return l.redoListLocked(projectID, limit, "")
}

// RedoListPath 与 RedoList 同形，但只返回路径以 pathPrefix 开头的效果。重做栈
// 里被过滤掉的效果仍然存在、可以正常重做——过滤是展示层的能力，不能被用户
// 误读成"这些效果不存在了"，所以只在列表接口上做。
func (l *Log) RedoListPath(projectID string, limit int, pathPrefix string) ([]Effect, error) {
	return l.redoListLocked(projectID, limit, pathPrefix)
}

func (l *Log) redoListLocked(projectID string, limit int, pathPrefix string) ([]Effect, error) {
	rs, err := l.loadRedoLocked(projectID)
	if err != nil {
		return nil, err
	}
	for i, j := 0, len(rs)-1; i < j; i, j = i+1, j-1 {
		rs[i], rs[j] = rs[j], rs[i]
	}
	if pathPrefix != "" {
		rs = filterByPathPrefix(rs, pathPrefix)
	}
	if limit > 0 && len(rs) > limit {
		rs = rs[:limit]
	}
	return rs, nil
}

// inActiveLocked 报告某个 Seq 是否还在活动栈里（决定被淘汰时能否删备份）。
func (l *Log) inActiveLocked(projectID string, seq int64) bool {
	es, err := l.loadLocked(projectID)
	if err != nil {
		return true // 读不动就保守地保留备份
	}
	return indexOfSeq(es, seq) >= 0
}

// inAnyLocked 报告某个 Seq 是否还在任一栈里（活动或重做）。淘汰时只有"两处
// 都不在了"才允许删备份目录。
func (l *Log) inAnyLocked(projectID string, seq int64) bool {
	if l.inActiveLocked(projectID, seq) {
		return true
	}
	rs, err := l.loadRedoLocked(projectID)
	if err != nil {
		return true // 读不动就保守地保留备份
	}
	return indexOfSeq(rs, seq) >= 0
}

func indexOfSeq(es []Effect, seq int64) int {
	for i, e := range es {
		if e.Seq == seq {
			return i
		}
	}
	return -1
}

// capLocked 返回超出 MaxPerProject 的最老几条，并把切片裁到上限。
// 两个返回值分别是"被丢掉的"和"留下的"。
func capLocked(es []Effect) ([]Effect, []Effect) {
	if len(es) <= MaxPerProject {
		return nil, es
	}
	dropped := es[:len(es)-MaxPerProject]
	return dropped, es[len(es)-MaxPerProject:]
}

// NextSeq 给出下一个效果编号。调用方负责在备份时用它命名目录，
// 再带着同一个 Seq 调 Push；效果日志按项目串行写入（服务层加锁）。
func (l *Log) NextSeq(projectID string) (int64, error) {
	es, err := l.Load(projectID)
	if err != nil {
		return 0, err
	}
	if len(es) == 0 {
		return 1, nil
	}
	return es[len(es)-1].Seq + 1, nil
}

// Push 把效果压栈；超过 MaxPerProject 时丢最老的几条，并删掉它们的备份目录。
func (l *Log) Push(e Effect) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	es, err := l.loadLocked(e.ProjectID)
	if err != nil {
		return err
	}
	// 同一条效果重新生效（重做成功后插回），直接更新即可，避免重复条目。
	// 新效果走追加。
	if idx := indexOfSeq(es, e.Seq); idx >= 0 {
		es[idx] = e
	} else {
		es = append(es, e)
	}
	var dropped []Effect
	if len(es) > MaxPerProject {
		dropped, es = capLocked(es)
	}
	if err := l.saveLocked(e.ProjectID, es); err != nil {
		return err
	}
	for _, d := range dropped {
		if l.inAnyLocked(e.ProjectID, d.Seq) {
			continue
		}
		_ = os.RemoveAll(l.backupDir(e.ProjectID, d.Seq))
	}
	// 新效果落地就意味着"以后的旧效果不可能再重做"：清空重做栈，
	// 并删掉重做项不再需要的备份。这是清理动作，失败不该把已经成功的
	// 写入判成失败（否则会连带回滚一次好编辑）。
	_ = l.clearRedoLocked(e.ProjectID)
	return nil
}

// clearRedoLocked 清空重做栈；只删那些不在活动栈里的备份，避免留下孤儿。
func (l *Log) clearRedoLocked(projectID string) error {
	rs, err := l.loadRedoLocked(projectID)
	if err != nil {
		return err
	}
	for _, e := range rs {
		if !l.inActiveLocked(projectID, e.Seq) {
			_ = os.RemoveAll(l.backupDir(projectID, e.Seq))
		}
	}
	return l.saveRedoLocked(projectID, nil)
}

// Pop 弹出栈顶（撤回成功后调用），返回被弹出的效果并删除它的备份。
// 注意：乱序撤回走 RemoveAt（备份保留给重做用），只有 LIFO 撤回栈顶才走这里。
func (l *Log) Pop(projectID string) (Effect, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	es, err := l.loadLocked(projectID)
	if err != nil || len(es) == 0 {
		return Effect{}, false, err
	}
	e := es[len(es)-1]
	es = es[:len(es)-1]
	if err := l.saveLocked(projectID, es); err != nil {
		return Effect{}, false, err
	}
	_ = os.RemoveAll(l.backupDir(projectID, e.Seq))
	// 备份删了，这条效果也就不可能重做了：顺手清空重做栈，保证两个栈自洽。
	_ = l.clearRedoLocked(projectID)
	return e, true, nil
}

// BackupPath 返回某个效果备份的绝对路径。
func (l *Log) BackupPath(projectID string, seq int64, rel string) string {
	return filepath.Join(l.backupDir(projectID, seq), filepath.FromSlash(rel))
}

// BackupRoot 返回某个效果备份的根目录（不含相对路径）。
func (l *Log) BackupRoot(projectID string, seq int64) string {
	return l.backupDir(projectID, seq)
}

// Recent 返回最近的 limit 条，新的在前（GUI/CLI 展示用）。
func (l *Log) Recent(projectID string, limit int) ([]Effect, error) {
	return l.recentLocked(projectID, limit, "")
}

// RecentPath 与 Recent 同形，但只返回路径以 pathPrefix 开头的效果。前缀为空时
// 等价于 Recent——过滤统一用前缀而不是精确匹配：`src/` 同时命中 src/A.java 与
// src/a/b.txt，用户不必先知道有几层目录。过滤在 limit 之前发生，否则先截 30 条
// 再过滤会把远端的同路径效果全丢掉。
func (l *Log) RecentPath(projectID string, limit int, pathPrefix string) ([]Effect, error) {
	return l.recentLocked(projectID, limit, pathPrefix)
}

func (l *Log) recentLocked(projectID string, limit int, pathPrefix string) ([]Effect, error) {
	es, err := l.Load(projectID)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(es, func(i, j int) bool { return es[i].Seq > es[j].Seq })
	if pathPrefix != "" {
		es = filterByPathPrefix(es, pathPrefix)
	}
	if limit > 0 && len(es) > limit {
		es = es[:limit]
	}
	return es, nil
}

// filterByPathPrefix 按路径前缀过滤（Load 返回的是新切片，就地裁剪安全）。
func filterByPathPrefix(es []Effect, prefix string) []Effect {
	out := es[:0]
	for _, e := range es {
		if strings.HasPrefix(e.Path, prefix) {
			out = append(out, e)
		}
	}
	return out
}

// Conflict 是"撤掉这条效果会覆盖别人"的提示：target 是会被覆盖的效果（它的 Seq
// 比被撤的那条大）。展示层据此把"乱序撤回不保证精确"从文档里的被动提醒变成
// 撤回之前就能看到的具体警告。
type Conflict struct {
	Target SeqRef `json:"target"`
	// Reason 说明冲突类型：同路径后写（乱序撤回会把它的内容顶掉）。
	Reason string `json:"reason"`
}

// SeqRef 是效果栈里一条记录的轻量引用，避免在冲突表里重复整个 Effect。
type SeqRef struct {
	Seq  int64  `json:"seq"`
	Kind Kind   `json:"kind"`
	Path string `json:"path"`
}

// ConflictError 是"乱序撤回会覆盖后写"的拒绝原因。服务端在 force=false 时
// 返回它（API 层翻译成 409），客户端据此提示"先撤 #N"。
type ConflictError struct {
	Seq       int64      `json:"seq"`
	Path      string     `json:"path"`
	Conflicts []Conflict `json:"conflicts"`
}

func (e *ConflictError) Error() string {
	if len(e.Conflicts) == 0 {
		return fmt.Sprintf("撤回 #%d %s 会覆盖后续效果", e.Seq, e.Path)
	}
	latest := e.Conflicts[0]
	return fmt.Sprintf("撤回 #%d %s 会覆盖后写的 #%d %s（乱序撤回不保证精确）；先撤 #%d，或显式 force 强制撤回",
		e.Seq, e.Path, latest.Target.Seq, latest.Target.Path, latest.Target.Seq)
}

// Conflicts 计算乱序撤回的冲突表：对 es 里每条效果，找出 Seq 比它大的、路径相同的
// 其它效果。es 必须已经按 Seq 降序（Recent 的输出形状）。规则与撤回语义一一对应：
//   - 撤一条写效果，逆操作是"恢复当时的旧内容/删掉新建"——任何后来写过同一路径的
//     效果都会被这次恢复顶掉；
//   - 撤一条删效果，逆操作是"把备份放回去"——后来写同一路径的效果同样被顶掉。
//
// 两种情况对用户的表现一致：同路径、更大的 Seq、内容会丢。LIFO 撤回（撤栈顶）
// 天然没有冲突（没有更大的 Seq），所以这个表只在乱序/批量撤回前有意义。
func Conflicts(es []Effect) map[int64][]Conflict {
	if len(es) == 0 {
		return nil
	}
	// 按 Seq 升序扫一遍，对每条向后找同路径的更大 Seq。栈深上限 50，
	// O(n²) 最坏 2500 次比较，不值得为它建索引。
	out := make(map[int64][]Conflict)
	for i, e := range es {
		for j := i - 1; j >= 0; j-- { // es 降序，j < i 意味着 es[j].Seq > e.Seq
			later := es[j]
			if later.Path != e.Path {
				continue
			}
			out[e.Seq] = append(out[e.Seq], Conflict{
				Target: SeqRef{Seq: later.Seq, Kind: later.Kind, Path: later.Path},
				Reason: "后写的 #" + strconv.FormatInt(later.Seq, 10) + " 同路径，乱序撤回会把它的内容顶掉",
			})
		}
	}
	return out
}

var ErrEmpty = errors.New("没有可撤回的文件操作")

// ErrEmptyRedo 是重做栈为空的专用错误。不能复用 ErrEmpty：用户点「重做」时
// 看到"没有可撤回的文件操作"会以为撤回栈出了问题，语义完全错位。
var ErrEmptyRedo = errors.New("没有可重做的效果")

// ErrArchiveFormat 是归档文件本身的问题（不是 zip、缺清单、版本不支持、
// 校验和不符、路径穿越）。API 层把它翻译成 400 + ARCHIVE_INVALID 机器码。
var ErrArchiveFormat = errors.New("归档格式不正确")

// ErrTargetNotEmpty 是导入目标项目已有效果栈/重做栈。API 层翻译成 409 +
// TARGET_NOT_EMPTY 机器码；导入会覆盖目标数据，必须显式 replace 才放行。
var ErrTargetNotEmpty = errors.New("目标项目已有效果记录")
