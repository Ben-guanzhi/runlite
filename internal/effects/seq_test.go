package effects

import "testing"

// TestParseSeqList 锁住 CLI --seq N,M 与 GUI 批量撤回对话框共用的解析规则：
// 每项正整数、不得重复、返回降序（先撤较新的，让逆操作作用在更接近该效果发生时
// 的状态上）。解析必须在发任何请求之前失败，所以错误分支同样重要。
func TestParseSeqList(t *testing.T) {
	ok := []struct {
		spec string
		want []int64
	}{
		{"1", []int64{1}},
		{"3,1,2", []int64{3, 2, 1}}, // 降序
		{" 2 , 1 ", []int64{2, 1}},  // 容忍空格
		{"10,2", []int64{10, 2}},    // 多位数不是两个数
	}
	for _, c := range ok {
		got, err := ParseSeqList(c.spec)
		if err != nil {
			t.Fatalf("ParseSeqList(%q) 应成功: %v", c.spec, err)
		}
		if len(got) != len(c.want) {
			t.Fatalf("ParseSeqList(%q) = %v, want %v", c.spec, got, c.want)
		}
		for i := range c.want {
			if got[i] != c.want[i] {
				t.Fatalf("ParseSeqList(%q) = %v, want %v（降序）", c.spec, got, c.want)
			}
		}
	}

	bad := []string{
		"",                      // 空
		"0",                     // 0 是单条 LIFO 的语义，批量里无意义
		"-1",                    // 负数
		"1,,2",                  // 空项
		"1,x",                   // 非数字
		"1,0",                   // 混入 0
		"1,1",                   // 重复
		"1,2,1",                 // 重复（后面）
		"999999999999999999999", // 溢出
	}
	for _, spec := range bad {
		if got, err := ParseSeqList(spec); err == nil {
			t.Fatalf("ParseSeqList(%q) 应失败, got %v", spec, got)
		}
	}
}
