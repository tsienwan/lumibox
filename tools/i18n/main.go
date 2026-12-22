// Command i18n 检查多语言有没有漏：
//   - 前端代码里 t("…") 用到的每个原文，英文词典里都要有；
//   - 驱动配置的显示名、说明（label、help 标签和 Name），英文词典里都要有；
//   - 服务端会到达用户的固定中文错误信息（errors.New、badRequest、writeErr、apiError），英文词典里都要有；
//   - 译文里的 {占位符} 要和原文一致。
//
// 提交前和 CI 都跑它。它报错时补齐译文，不要删用例或放宽检查。加 -v 会额外列出带格式化参数的服务端信息（需要人工确认）。
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var (
	tCall     = regexp.MustCompile(`\bt\("((?:[^"\\]|\\.)*)"`)
	tagRe     = regexp.MustCompile(`(?:label|help):"([^"]*)"`)
	nameRe    = regexp.MustCompile(`\bName:\s*"([^"]*)"`)
	errNew    = regexp.MustCompile(`(?:errors\.New|badRequest)\("((?:[^"\\]|\\.)*)"\)`)
	writeErrR = regexp.MustCompile(`writeErr\([^,]+,\s*[^,]+,\s*"[^"]*",\s*"((?:[^"\\]|\\.)*)"\)`)
	apiErr    = regexp.MustCompile(`apiError\{[^,]+,\s*"[^"]*",\s*"((?:[^"\\]|\\.)*)"\}`)
	errorf    = regexp.MustCompile(`fmt\.Errorf\("((?:[^"\\]|\\.)*)"`)
	placeRe   = regexp.MustCompile(`\{(\w+)\}`)
	cjk       = regexp.MustCompile(`\p{Han}`)
	trailing  = regexp.MustCompile(`,\s*}`)
)

func main() {
	verbose := flag.Bool("v", false, "列出带格式化参数、需要人工确认的服务端信息")
	flag.Parse()

	dict, err := loadDict("web/src/locales/en.ts")
	if err != nil {
		fmt.Fprintln(os.Stderr, "i18n:", err)
		os.Exit(2)
	}
	need := map[string]string{} // 原文 → 第一次出现的位置
	add := func(s, where string) {
		s = unquote(s)
		if s == "" || !cjk.MatchString(s) {
			return
		}
		if _, ok := need[s]; !ok {
			need[s] = where
		}
	}
	var fmtMsgs []string
	walk("web/src", func(path, src string) {
		if strings.Contains(filepath.ToSlash(path), "/locales/") {
			return
		}
		for _, m := range tCall.FindAllStringSubmatch(src, -1) {
			add(m[1], path)
		}
	}, ".ts", ".tsx")
	walk("internal", func(path, src string) {
		if strings.HasSuffix(path, "_test.go") {
			return
		}
		if strings.Contains(filepath.ToSlash(path), "/drivers/") {
			for _, m := range tagRe.FindAllStringSubmatch(src, -1) {
				add(m[1], path)
			}
			for _, m := range nameRe.FindAllStringSubmatch(src, -1) {
				add(m[1], path)
			}
		}
		for _, m := range errNew.FindAllStringSubmatch(src, -1) {
			add(m[1], path)
		}
		for _, m := range writeErrR.FindAllStringSubmatch(src, -1) {
			add(m[1], path)
		}
		for _, m := range apiErr.FindAllStringSubmatch(src, -1) {
			add(m[1], path)
		}
		for _, m := range errorf.FindAllStringSubmatch(src, -1) {
			if cjk.MatchString(m[1]) {
				fmtMsgs = append(fmtMsgs, path+": "+m[1])
			}
		}
	}, ".go")

	var problems []string
	keys := make([]string, 0, len(need))
	for k := range need {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v, ok := dict[k]
		if !ok {
			problems = append(problems, fmt.Sprintf("缺英文译文：%q（%s）", k, need[k]))
			continue
		}
		if a, b := placeholders(k), placeholders(v); a != b {
			problems = append(problems, fmt.Sprintf("占位符不一致：%q → %q", k, v))
		}
	}
	for k, v := range dict {
		if strings.TrimSpace(v) == "" {
			problems = append(problems, fmt.Sprintf("译文是空的：%q", k))
		}
	}
	if *verbose {
		fmt.Println("带格式化参数的服务端信息（确认词典里有对应的 {模板}）：")
		for _, m := range fmtMsgs {
			fmt.Println("  " + m)
		}
	}
	if len(problems) > 0 {
		for _, p := range problems {
			fmt.Fprintln(os.Stderr, p)
		}
		fmt.Fprintf(os.Stderr, "\ni18n: 发现 %d 个问题\n", len(problems))
		os.Exit(1)
	}
	fmt.Printf("i18n: 检查了 %d 条原文，英文词典 %d 条，没有问题\n", len(keys), len(dict))
}

// loadDict 读取 locales/en.ts：`export default { "原文": "译文", ... };`，花括号之间按 JSON 解析。
func loadDict(path string) (map[string]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	s := string(raw)
	a, b := strings.Index(s, "export default {"), strings.LastIndex(s, "}")
	if a < 0 || b < a {
		return nil, fmt.Errorf("%s 格式不对", path)
	}
	a += len("export default ")
	body := trailing.ReplaceAllString(s[a:b+1], "}")
	var lines []string
	for _, l := range strings.Split(body, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "//") {
			continue
		}
		lines = append(lines, l)
	}
	m := map[string]string{}
	if err := json.Unmarshal([]byte(strings.Join(lines, "\n")), &m); err != nil {
		return nil, fmt.Errorf("%s 解析失败：%w", path, err)
	}
	return m, nil
}

func walk(root string, fn func(path, src string), exts ...string) {
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			if d != nil && d.IsDir() && (d.Name() == "node_modules" || d.Name() == "dist") {
				return filepath.SkipDir
			}
			return nil
		}
		for _, e := range exts {
			if strings.HasSuffix(p, e) {
				b, err := os.ReadFile(p)
				if err == nil {
					fn(p, string(b))
				}
			}
		}
		return nil
	})
}

func unquote(s string) string {
	var out string
	if err := json.Unmarshal([]byte(`"`+s+`"`), &out); err != nil {
		return s
	}
	return out
}

func placeholders(s string) string {
	ms := placeRe.FindAllStringSubmatch(s, -1)
	var names []string
	for _, m := range ms {
		names = append(names, m[1])
	}
	sort.Strings(names)
	return strings.Join(names, ",")
}
