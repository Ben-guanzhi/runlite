package ide

// Java 语义请求。jdtls 的响应由 internal/service 转换成本层的简单值，
// 客户端（GUI/CLI/MCP）因此不需要认识 LSP。

// JavaStatus 描述一个工程的 jdtls 可用性与会话状态。
type JavaStatus struct {
	Available bool   `json:"available"`
	Exec      string `json:"exec,omitempty"`
	Running   bool   `json:"running"`
	Ready     bool   `json:"ready"`
	DataDir   string `json:"dataDir,omitempty"`
	Detail    string `json:"detail,omitempty"`
}

// PositionRequest 是“文件里的一个位置”。Line 为 1 基，Column 为 0 基且按 rune
// 计——和 CompletionRequest 一致，客户端不用换算 UTF-16。Content 传编辑器里
// 未保存的全文，空则读磁盘。
type PositionRequest struct {
	Path    string `json:"path"`
	Line    int    `json:"line"`
	Column  int    `json:"column"`
	Content string `json:"content,omitempty"`
}

// Hover 是悬停文档。Text 可能是 markdown，客户端按纯文本展示即可。
type Hover struct {
	Text string `json:"text"`
}

// CompletionResult 是 Java 语义补全的结果。Source 标明候选来自 jdtls 还是静态
// 目录，客户端可以据此决定要不要退回去用静态补全。
type CompletionResult struct {
	Items  []CompletionItem `json:"items"`
	Source string           `json:"source"`
}
