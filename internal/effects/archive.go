// archive.go — 效果栈的导出/导入归档。
//
// 归档是一个 zip（Windows 资源管理器原生可开），内含：
//
//	manifest.json          清单：格式版本、项目信息、每个备份条目的 sha256/大小
//	stack.json             活动效果栈（v1 信封）
//	redo.json              重做栈（v1 信封）
//	backups/<seq>/<rel>    备份载荷（逆/正向内容，路径统一 / 分隔）
//
// 导入是显式动作，daemon 仍是唯一事实源：归档只是"把一份效果历史搬到另一台
// 设备"的搬运工，不引入实时共享，也不改变撤回的本机语义（恢复备份到目标
// 项目目录）。manifest 里的源项目信息只作展示，导入时效果一律映射到目标项目。
package effects

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// 归档防炸弹预算：与单次快照（5000 条 / 128MB）同量级、略放宽——归档可能
// 累计多个 seq 的备份树。超限直接拒绝，不做部分导入。
const (
	archiveMaxEntries = 20000
	archiveMaxBytes   = 512 << 20 // 512 MB
)

const archiveFormatVersion = 1

// zip 内的固定条目名。
const (
	zipManifest = "manifest.json"
	zipStack    = "stack.json"
	zipRedo     = "redo.json"
	zipBackups  = "backups/"
)

// ArchiveEntry 是 manifest 里的一条备份文件记录。
type ArchiveEntry struct {
	Path   string `json:"path"` // 归档内路径：backups/<seq>/<rel>
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// ArchiveManifest 是归档的清单。源项目信息只作展示与核对，导入时效果一律
// 映射到目标项目（Effect.ProjectID 在导入时重写）。
type ArchiveManifest struct {
	FormatVersion  int            `json:"formatVersion"`
	SourceProject  string         `json:"sourceProject"`
	SourceName     string         `json:"sourceName"`
	SourceDir      string         `json:"sourceDir"`
	RunliteVersion string         `json:"runliteVersion"`
	ExportedAt     time.Time      `json:"exportedAt"`
	EffectCount    int            `json:"effectCount"`
	RedoCount      int            `json:"redoCount"`
	Files          []ArchiveEntry `json:"files"`
}

// ImportReport 是导入结果的报告。
type ImportReport struct {
	EffectCount int    `json:"effectCount"`
	RedoCount   int    `json:"redoCount"`
	FileCount   int    `json:"fileCount"`
	Bytes       int64  `json:"bytes"`
	Replaced    bool   `json:"replaced"`
	SourceName  string `json:"sourceName"`
}

// ExportArchive 把项目的效果栈、重做栈与全部备份载荷打包成 zip 字节。
// 引用了备份（Backup 非空）但备份文件缺失时直接报错——带着缺口的归档
// 导入到别的设备后，撤回/重做会失败，比导出时就失败难查得多。
func (l *Log) ExportArchive(projectID, projectName, projectDir, runliteVersion string) ([]byte, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	stack, err := l.loadLocked(projectID)
	if err != nil {
		return nil, err
	}
	redo, err := l.loadRedoLocked(projectID)
	if err != nil {
		return nil, err
	}

	// 收集备份：seq -> backupDir 下的相对文件列表
	files := []ArchiveEntry{}
	buf := &bytes.Buffer{}
	w := zip.NewWriter(buf)
	seenSeq := map[int64]bool{}
	entries, bytesTotal := 0, int64(0)
	addFile := func(zpath string, data []byte) error {
		if entries >= archiveMaxEntries {
			return fmt.Errorf("归档条目数超过上限 %d", archiveMaxEntries)
		}
		entries++
		bytesTotal += int64(len(data))
		if bytesTotal > archiveMaxBytes {
			return fmt.Errorf("归档总大小超过上限 %d MB", archiveMaxBytes/(1<<20))
		}
		f, err := w.Create(zpath)
		if err != nil {
			return err
		}
		_, err = f.Write(data)
		if err != nil {
			return err
		}
		// 清单只记录备份载荷；stack/redo/manifest 是归档自身的固定结构，
		// 放进 Files 会让导入端的"清单↔实际条目"双向核对语义混乱。
		if strings.HasPrefix(zpath, zipBackups) {
			h := sha256.Sum256(data)
			files = append(files, ArchiveEntry{Path: zpath, Size: int64(len(data)), SHA256: hex.EncodeToString(h[:])})
		}
		return nil
	}

	collect := func(e Effect) error {
		// 新建文件的写效果没有备份（Backup 空）但有正向载荷（重做需要）——
		// 只看 Backup 会把整个 seq 目录（含 .forward）跳过，导出的归档搬不走重做能力。
		if e.Backup == "" && e.Forward == "" {
			return nil
		}
		if seenSeq[e.Seq] {
			return nil
		}
		seenSeq[e.Seq] = true
		root := l.backupDir(projectID, e.Seq)
		var rels []string
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			rel, rerr := filepath.Rel(root, p)
			if rerr != nil {
				return rerr
			}
			rels = append(rels, filepath.ToSlash(rel))
			return nil
		})
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("效果 #%d 的备份或正向载荷缺失（%s），无法导出；该项目可能被手动清理过", e.Seq, e.Path)
		}
		if err != nil {
			return fmt.Errorf("遍历 #%d 备份: %w", e.Seq, err)
		}
		sort.Strings(rels)
		for _, rel := range rels {
			data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
			if err != nil {
				return fmt.Errorf("读 #%d 备份 %s: %w", e.Seq, rel, err)
			}
			if err := addFile(zipBackups+strconv.FormatInt(e.Seq, 10)+"/"+rel, data); err != nil {
				return err
			}
		}
		return nil
	}
	for _, e := range stack {
		if err := collect(e); err != nil {
			return nil, err
		}
	}
	for _, e := range redo {
		if err := collect(e); err != nil {
			return nil, err
		}
	}

	stackRaw, err := encodeStack(stack)
	if err != nil {
		return nil, err
	}
	redoRaw, err := encodeStack(redo)
	if err != nil {
		return nil, err
	}
	if err := addFile(zipStack, stackRaw); err != nil {
		return nil, err
	}
	if err := addFile(zipRedo, redoRaw); err != nil {
		return nil, err
	}
	manifest := ArchiveManifest{
		FormatVersion:  archiveFormatVersion,
		SourceProject:  projectID,
		SourceName:     projectName,
		SourceDir:      projectDir,
		RunliteVersion: runliteVersion,
		ExportedAt:     time.Now(),
		EffectCount:    len(stack),
		RedoCount:      len(redo),
		Files:          files,
	}
	mraw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := addFile(zipManifest, mraw); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ImportArchive 从归档字节导入效果栈与备份到目标项目。
//
// 规则：
//   - 校验清单版本、每个条目的 sha256/大小、zip 与清单双向一致；
//   - 拒绝 zip-slip（backups/<seq>/<rel> 之外的路径、..、反斜杠、绝对路径）；
//   - 目标已有效果栈/重做栈且 replace=false → 拒绝（Seq 会撞、备份会互相覆盖）；
//   - replace=true 时先清空目标项目的两个栈与备份目录（只动目标项目自己的目录）；
//   - Effect.ProjectID 一律重写为目标项目——归档里的源 ID 只在 manifest 里留档。
func (l *Log) ImportArchive(projectID string, data []byte, replace bool) (ImportReport, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return ImportReport{}, fmt.Errorf("%w: %v", ErrArchiveFormat, err)
	}
	if len(zr.File) > archiveMaxEntries {
		return ImportReport{}, fmt.Errorf("%w: 条目数 %d 超过上限 %d", ErrArchiveFormat, len(zr.File), archiveMaxEntries)
	}

	items := map[string][]byte{}
	var total int64
	for _, f := range zr.File {
		if f.Mode().IsDir() {
			continue
		}
		if len(items) >= archiveMaxEntries {
			return ImportReport{}, fmt.Errorf("%w: 条目数超过上限", ErrArchiveFormat)
		}
		rc, err := f.Open()
		if err != nil {
			return ImportReport{}, fmt.Errorf("%w: 打开 %s: %v", ErrArchiveFormat, f.Name, err)
		}
		data, err := io.ReadAll(io.LimitReader(rc, archiveMaxBytes+1))
		rc.Close()
		if err != nil {
			return ImportReport{}, fmt.Errorf("%w: 读 %s: %v", ErrArchiveFormat, f.Name, err)
		}
		total += int64(len(data))
		if total > archiveMaxBytes {
			return ImportReport{}, fmt.Errorf("%w: 解压总量超过上限 %d MB", ErrArchiveFormat, archiveMaxBytes/(1<<20))
		}
		if _, dup := items[f.Name]; dup {
			return ImportReport{}, fmt.Errorf("%w: 重复条目 %s", ErrArchiveFormat, f.Name)
		}
		items[f.Name] = data
	}

	mraw, ok := items[zipManifest]
	if !ok {
		return ImportReport{}, fmt.Errorf("%w: 缺少 manifest.json", ErrArchiveFormat)
	}
	var manifest ArchiveManifest
	if err := json.Unmarshal(mraw, &manifest); err != nil {
		return ImportReport{}, fmt.Errorf("%w: manifest.json: %v", ErrArchiveFormat, err)
	}
	if manifest.FormatVersion != archiveFormatVersion {
		return ImportReport{}, fmt.Errorf("%w: 归档格式 v%d，本程序支持 v%d；请升级 runlite",
			ErrArchiveFormat, manifest.FormatVersion, archiveFormatVersion)
	}
	sraw, ok := items[zipStack]
	if !ok {
		return ImportReport{}, fmt.Errorf("%w: 缺少 stack.json", ErrArchiveFormat)
	}
	stack, err := decodeStack(sraw)
	if err != nil {
		return ImportReport{}, fmt.Errorf("%w: stack.json: %v", ErrArchiveFormat, err)
	}
	var redo []Effect
	if rraw, ok := items[zipRedo]; ok {
		if redo, err = decodeStack(rraw); err != nil {
			return ImportReport{}, fmt.Errorf("%w: redo.json: %v", ErrArchiveFormat, err)
		}
	}

	// 双向核对备份条目，并校验路径与校验和。
	manifestPaths := map[string]ArchiveEntry{}
	for _, e := range manifest.Files {
		manifestPaths[e.Path] = e
	}
	for name, data := range items {
		if name == zipManifest || name == zipStack || name == zipRedo {
			continue
		}
		seqStr, _, err := splitBackupPath(name)
		if err != nil {
			return ImportReport{}, fmt.Errorf("%w: %v", ErrArchiveFormat, err)
		}
		if !containsSeq(stack, redo, seqStr) {
			return ImportReport{}, fmt.Errorf("%w: 备份 %s 不在任何效果记录里", ErrArchiveFormat, name)
		}
		me, ok := manifestPaths[name]
		if !ok {
			return ImportReport{}, fmt.Errorf("%w: 备份 %s 不在清单里", ErrArchiveFormat, name)
		}
		if int64(len(data)) != me.Size {
			return ImportReport{}, fmt.Errorf("备份 %s 大小不符（清单 %d，实际 %d）", name, me.Size, len(data))
		}
		h := sha256.Sum256(data)
		if hex.EncodeToString(h[:]) != me.SHA256 {
			return ImportReport{}, fmt.Errorf("备份 %s 校验和不符，归档可能损坏", name)
		}
	}
	for _, e := range manifest.Files {
		if _, ok := items[e.Path]; !ok {
			return ImportReport{}, fmt.Errorf("清单里的备份 %s 在归档中缺失", e.Path)
		}
	}

	// 目标栈必须为空，除非显式 replace。
	existing, err := l.loadLocked(projectID)
	if err != nil {
		return ImportReport{}, err
	}
	existingRedo, err := l.loadRedoLocked(projectID)
	if err != nil {
		return ImportReport{}, err
	}
	targetRoot := filepath.Join(l.dir, projectID)
	hasTargetDir := false
	if _, statErr := os.Stat(targetRoot); statErr == nil {
		hasTargetDir = true
	}
	if (len(existing) > 0 || len(existingRedo) > 0) && !replace {
		return ImportReport{}, fmt.Errorf("%w: %d 条效果、%d 条重做记录；导入会覆盖它们。确认后加 --replace 重试",
			ErrTargetNotEmpty, len(existing), len(existingRedo))
	}
	// 栈为空但遗留了孤儿备份目录，或显式 replace：清掉目标备份目录（只动目标项目自己的）。
	if hasTargetDir && (replace || len(existing) == 0 && len(existingRedo) == 0) {
		if err := os.RemoveAll(targetRoot); err != nil {
			return ImportReport{}, fmt.Errorf("清理目标备份目录: %w", err)
		}
	}

	// 重写 ProjectID 并落盘两个栈。
	retarget := func(es []Effect) []Effect {
		out := make([]Effect, len(es))
		for i, e := range es {
			e.ProjectID = projectID
			out[i] = e
		}
		return out
	}
	stack = retarget(stack)
	redo = retarget(redo)
	if err := l.saveLocked(projectID, stack); err != nil {
		return ImportReport{}, err
	}
	if err := l.saveRedoLocked(projectID, redo); err != nil {
		return ImportReport{}, err
	}

	// 落备份文件：backups/<seq>/<rel> → backupDir(targetID, seq)/rel
	fileCount, byteCount := 0, int64(0)
	for name, data := range items {
		if name == zipManifest || name == zipStack || name == zipRedo {
			continue
		}
		seqStr, rel, err := splitBackupPath(name)
		if err != nil {
			return ImportReport{}, err // 理论上前面已校验过
		}
		seq, _ := strconv.ParseInt(seqStr, 10, 64)
		dest := filepath.Join(l.backupDir(projectID, seq), filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			return ImportReport{}, err
		}
		if err := os.WriteFile(dest, data, 0o600); err != nil {
			return ImportReport{}, err
		}
		fileCount++
		byteCount += int64(len(data))
	}

	return ImportReport{
		EffectCount: len(stack),
		RedoCount:   len(redo),
		FileCount:   fileCount,
		Bytes:       byteCount,
		Replaced:    replace,
		SourceName:  manifest.SourceName,
	}, nil
}

// splitBackupPath 校验并拆分归档内备份路径 backups/<seq>/<rel>。
// 严格拒绝 zip-slip：seq 必须全数字、rel 不得含 ".."、不得用反斜杠或绝对路径。
func splitBackupPath(name string) (seq string, rel string, err error) {
	if !strings.HasPrefix(name, zipBackups) {
		return "", "", fmt.Errorf("未知条目 %s（应位于 %s 下）", name, zipBackups)
	}
	rest := strings.TrimPrefix(name, zipBackups)
	if strings.Contains(rest, "\\") {
		return "", "", fmt.Errorf("条目 %s 含反斜杠", name)
	}
	slash := strings.Index(rest, "/")
	if slash <= 0 {
		return "", "", fmt.Errorf("条目 %s 缺少 seq 段", name)
	}
	seq, rel = rest[:slash], rest[slash+1:]
	if !isAllDigits(seq) {
		return "", "", fmt.Errorf("条目 %s 的 seq 段不是数字", name)
	}
	if rel == "" {
		return "", "", fmt.Errorf("条目 %s 缺少文件名", name)
	}
	if strings.Contains(rel, "..") || strings.HasPrefix(rel, "/") {
		return "", "", fmt.Errorf("条目 %s 的路径不合法（疑似路径穿越）", name)
	}
	return seq, rel, nil
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func containsSeq(stack, redo []Effect, seqStr string) bool {
	seq, err := strconv.ParseInt(seqStr, 10, 64)
	if err != nil {
		return false
	}
	for _, e := range stack {
		if e.Seq == seq {
			return true
		}
	}
	for _, e := range redo {
		if e.Seq == seq {
			return true
		}
	}
	return false
}
