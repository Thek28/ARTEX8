package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// TestAllSkillsLoadable 检查技能库的完整性：每个技能目录都要有可解析的 SKILL.md，
// 且 frontmatter 里的 name/description 非空 —— 这两个字段是 agent 决定「要不要加载
// 这个技能」的唯一依据，缺了就等于这个技能永远不会被用上。
func TestAllSkillsLoadable(t *testing.T) {
	root := filepath.Join("..", "skills")
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Skipf("没有 skills 目录（%v），跳过", err)
	}

	var dirs []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		// _domains 是知识库正文（每个案例一个 md），不是技能目录 ——
		// 它下面没有 SKILL.md 是设计如此，不该算失败。
		// 同理 _ 开头的都当内部目录跳过。
		if strings.HasPrefix(e.Name(), "_") {
			continue
		}
		dirs = append(dirs, e.Name())
	}
	if len(dirs) == 0 {
		t.Fatal("skills 目录下一个技能都没有")
	}
	sort.Strings(dirs)

	var failures []string
	loaded := 0
	for _, name := range dirs {
		path := filepath.Join(root, name, "SKILL.md")
		raw, err := os.ReadFile(path)
		if err != nil {
			failures = append(failures, name+": 读不到 SKILL.md")
			continue
		}
		body := string(raw)
		if strings.TrimSpace(body) == "" {
			failures = append(failures, name+": SKILL.md 是空文件")
			continue
		}
		// frontmatter 必须在最开头，用 --- 包起来
		if !strings.HasPrefix(strings.TrimLeft(body, "\ufeff \t\r\n"), "---") {
			failures = append(failures, name+": SKILL.md 没有 frontmatter（首行应为 ---）")
			continue
		}
		fm := frontmatterOf(body)
		if fm == nil {
			failures = append(failures, name+": frontmatter 无法解析")
			continue
		}
		if strings.TrimSpace(asString(fm["name"])) == "" {
			failures = append(failures, name+": frontmatter 缺 name")
			continue
		}
		if strings.TrimSpace(asString(fm["description"])) == "" {
			failures = append(failures, name+": frontmatter 缺 description（agent 无法判断何时加载）")
			continue
		}
		loaded++
	}

	t.Logf("技能总数 %d，全部通过 %d", len(dirs), loaded)
	if len(failures) > 0 {
		t.Fatalf("技能检查失败 %d 个:\n  %s", len(failures), strings.Join(failures, "\n  "))
	}
}

// frontmatterOf 取出 SKILL.md 开头 --- ... --- 之间的 YAML（key: value 的简单子集）。
//
// 只解析我们实际用到的几个标量字段，不引入 YAML 依赖 —— 技能 frontmatter 全是
// 一层 key: value，多行内容用 | 或 > 折叠，这里只关心 name/description 是否非空。
func frontmatterOf(body string) map[string]any {
	body = strings.TrimLeft(body, "\ufeff \t\r\n")
	if !strings.HasPrefix(body, "---") {
		return nil
	}
	rest := body[3:]
	// 找到结束的 ---
	idx := strings.Index(rest, "\n---")
	if idx < 0 {
		return nil
	}
	block := rest[:idx]
	out := map[string]any{}
	var curKey string
	var curVal []string
	flush := func() {
		if curKey != "" {
			out[curKey] = strings.TrimSpace(strings.Join(curVal, "\n"))
		}
		curKey, curVal = "", nil
	}
	for _, line := range strings.Split(block, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		// 缩进行 = 上一个 key 的续行（多行值）
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			curVal = append(curVal, trimmed)
			continue
		}
		if i := strings.Index(trimmed, ":"); i > 0 {
			flush()
			curKey = strings.TrimSpace(trimmed[:i])
			v := strings.TrimSpace(trimmed[i+1:])
			v = strings.TrimPrefix(v, "|")
			v = strings.TrimPrefix(v, ">")
			curVal = []string{v}
		}
	}
	flush()
	return out
}

func asString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	case nil:
		return ""
	default:
		b, _ := json.Marshal(x)
		return string(b)
	}
}
