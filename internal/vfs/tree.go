package vfs

import (
	"path"
	"sort"
	"strings"
)

// tree 是挂载点的前缀树，按路径段查找，复杂度和存储数量无关。
type tree struct {
	root *node
}

type node struct {
	children map[string]*node
	mount    *Mount // 这个节点上挂的存储；没有时为空
}

func newTree() *tree { return &tree{root: &node{children: map[string]*node{}}} }

// Clean 把任意输入规范成以 / 开头、不以 / 结尾（根目录除外）的路径。
func Clean(p string) string {
	p = path.Clean("/" + strings.ReplaceAll(p, `\`, "/"))
	return p
}

func segments(p string) []string {
	p = strings.Trim(Clean(p), "/")
	if p == "" {
		return nil
	}
	return strings.Split(p, "/")
}

func (t *tree) insert(m *Mount) {
	n := t.root
	for _, s := range segments(m.Path) {
		c := n.children[s]
		if c == nil {
			c = &node{children: map[string]*node{}}
			n.children[s] = c
		}
		n = c
	}
	n.mount = m
}

// lookup 找最长的挂载前缀，返回挂载点和存储内的路径。
func (t *tree) lookup(p string) (*Mount, string) {
	segs := segments(p)
	n := t.root
	var best *Mount
	bestDepth := 0
	if n.mount != nil {
		best = n.mount
	}
	for i, s := range segs {
		c := n.children[s]
		if c == nil {
			break
		}
		n = c
		if n.mount != nil {
			best, bestDepth = n.mount, i+1
		}
	}
	if best == nil {
		return nil, ""
	}
	return best, "/" + strings.Join(segs[bestDepth:], "/")
}

// virtualChildren 返回 p 下由挂载点撑起来的子目录名（挂载点本身或通往挂载点的中间层）。
// exists 报告 p 本身是不是挂载树上的一个节点。
func (t *tree) virtualChildren(p string) (names []string, exists bool) {
	n := t.root
	for _, s := range segments(p) {
		c := n.children[s]
		if c == nil {
			return nil, false
		}
		n = c
	}
	for name := range n.children {
		names = append(names, name)
	}
	sort.Strings(names)
	return names, true
}

// mountAt 返回恰好挂在这个子节点上的存储（没有时为空），用来给虚拟目录带上存储信息。
func (t *tree) child(p, name string) *node {
	n := t.root
	for _, s := range append(segments(p), name) {
		c := n.children[s]
		if c == nil {
			return nil
		}
		n = c
	}
	return n
}
