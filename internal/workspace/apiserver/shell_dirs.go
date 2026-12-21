package apiserver

import (
	"path/filepath"
	"strings"

	"github.com/Broderick-Westrope/anvil/internal/home"
	"github.com/Broderick-Westrope/anvil/internal/permission/segment"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"mvdan.cc/sh/v3/syntax"
)

func resolveDir(dir, path string) string {
	if path == "" {
		return dir
	}
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(dir, path)
}

func commandDirs(dir, command string) []string {
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		return nil
	}
	var dirs []string
	cur := dir
	syntax.Walk(file, func(node syntax.Node) bool {
		call, ok := node.(*syntax.CallExpr)
		if !ok || len(call.Args) < 2 {
			return true
		}
		switch staticWord(call.Args[0]) {
		case "cd":
			if path := staticWord(call.Args[1]); path != "" {
				cur = resolveDir(cur, home.Long(path))
				dirs = append(dirs, cur)
			}
		case "git":
			var words []string
			for _, arg := range call.Args[1:] {
				words = append(words, staticWord(arg))
			}
			gitDir := cur
			dashC, _ := shell.GitInvocation(words)
			for _, path := range dashC {
				if path == "" {
					continue
				}
				gitDir = resolveDir(gitDir, home.Long(path))
				dirs = append(dirs, gitDir)
			}
		}
		return true
	})
	return dirs
}

func staticWord(word *syntax.Word) string {
	value, ok := segment.StaticWord(word)
	if !ok {
		return ""
	}
	return value
}
