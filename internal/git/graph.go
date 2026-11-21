package git

// 提交图（IDEA Log 标签页左侧的分支线）。不是渲染器：git 包只负责给每个提交
// 分配一条 lane 和一行 ASCII 前缀，GUI/CLI 想怎么画都行。

import (
	"strconv"
	"strings"
)

type GraphNode struct {
	Hash    string   `json:"hash"`
	Parents []string `json:"parents,omitempty"`
	Author  string   `json:"author"`
	Date    string   `json:"date"`
	Subject string   `json:"subject"`
	Refs    string   `json:"refs,omitempty"`
	Lane    int      `json:"lane"`
	Graph   string   `json:"graph"`
}

const graphSep = "\x1f"

func Graph(repoRoot string, limit int) ([]GraphNode, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	out, err := run(repoRoot, "log", "--date=short",
		"--pretty=format:%H"+graphSep+"%P"+graphSep+"%an"+graphSep+"%ad"+graphSep+"%s"+graphSep+"%D",
		"-n", strconv.Itoa(limit))
	if err != nil {
		return nil, err
	}
	var nodes []GraphNode
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		parts := strings.Split(line, graphSep)
		if len(parts) < 5 {
			continue
		}
		n := GraphNode{Hash: parts[0], Author: parts[2], Date: parts[3], Subject: parts[4]}
		n.Parents = strings.Fields(parts[1])
		if len(parts) > 5 {
			n.Refs = parts[5]
		}
		nodes = append(nodes, n)
	}
	AssignLanes(nodes)
	return nodes, nil
}

// AssignLanes 按 git log 的顺序（新 -> 旧）分配 lane：
//   - 提交若已在某条 lane 上，就落在那里；
//   - 否则新开一条 lane；
//   - 之后该 lane 等它的第一个父提交，其余父提交各自新开 lane（合并边）。
func AssignLanes(nodes []GraphNode) {
	var lanes []string
	for i := range nodes {
		n := &nodes[i]
		lane := -1
		for j, h := range lanes {
			if h == n.Hash {
				lane = j
				break
			}
		}
		if lane < 0 {
			lane = len(lanes)
			lanes = append(lanes, n.Hash)
		}
		n.Lane = lane
		n.Graph = graphRow(lanes, lane)

		if len(n.Parents) == 0 {
			lanes = append(lanes[:lane], lanes[lane+1:]...)
			continue
		}
		first := n.Parents[0]
		// 父提交已经在别的 lane 上：这条线在这里并回去，不要留下一条永远等不到
		// 提交的空 lane。
		if at := laneOf(lanes, first); at >= 0 && at != lane {
			lanes = append(lanes[:lane], lanes[lane+1:]...)
			for _, p := range n.Parents[1:] {
				addLane(&lanes, lane, p)
			}
			continue
		}
		lanes[lane] = first
		for _, p := range n.Parents[1:] {
			addLane(&lanes, lane, p)
		}
	}
}

func laneOf(lanes []string, hash string) int {
	for i, h := range lanes {
		if h == hash {
			return i
		}
	}
	return -1
}

func addLane(lanes *[]string, after int, hash string) {
	if laneOf(*lanes, hash) >= 0 {
		return
	}
	*lanes = append(*lanes, "")
	copy((*lanes)[after+2:], (*lanes)[after+1:])
	(*lanes)[after+1] = hash
}

func graphRow(lanes []string, lane int) string {
	var b strings.Builder
	for i := range lanes {
		if i == lane {
			b.WriteString("*")
		} else {
			b.WriteString("|")
		}
		if i != len(lanes)-1 {
			b.WriteString(" ")
		}
	}
	return strings.TrimRight(b.String(), " ")
}
