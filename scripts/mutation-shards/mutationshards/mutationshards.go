// Package mutationshards splits a package's mutation run into shards by
// file, so a PR that changes many lines in one package doesn't run into a
// single CI job's time limit. scripts/mutation-check.sh uses it.
//
// Every shard key is a directory, or a directory, a colon and "i/n" for
// the i-th of n shards of a directory whose changed lines exceed the
// per-shard budget. A directory's changed files are dealt out greedily,
// largest first, to the shard with the fewest changed lines so far, so
// every caller computes the same split from the same diff.
//
// The logic lives outside package main because gremlins finds a mutant's
// package by matching the directory name to the package name, which never
// matches for a main package in a named directory.
package mutationshards

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// File is one changed file and how many lines the diff adds to it.
type File struct {
	Path  string
	Added int
}

// Run handles the two commands mutation-check.sh calls, reading changed
// files from in as "added<TAB>path" lines with repo-root paths:
//
//	list <budget> <dir>...  write the shard keys as a JSON array
//	exclude <budget> <key>  write one regexp per line matching the files,
//	                        relative to the key's directory, that other
//	                        shards of that directory mutate
//
// It returns the process exit code, reporting any error to errOut.
func Run(args []string, in io.Reader, out, errOut io.Writer) int {
	if err := run(args, in, out); err != nil {
		fmt.Fprintln(errOut, err)
		return 1
	}
	return 0
}

func run(args []string, in io.Reader, out io.Writer) error {
	if len(args) < 2 {
		return errors.New("usage: mutation-shards list|exclude <budget> <dir or key>")
	}
	budget, err := strconv.Atoi(args[1])
	if err != nil || budget < 1 {
		return fmt.Errorf("budget %q isn't a positive number", args[1])
	}
	files, err := readFiles(in)
	if err != nil {
		return err
	}
	switch args[0] {
	case "list":
		keys := []string{}
		for _, dir := range args[2:] {
			keys = append(keys, Keys(dir, filesIn(dir, files), budget)...)
		}
		data, err := json.Marshal(keys)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, string(data))
		return err
	case "exclude":
		if len(args) != 3 {
			return errors.New("usage: mutation-shards exclude <budget> <key>")
		}
		patterns, err := Exclusions(args[2], files, budget)
		if err != nil {
			return err
		}
		for _, p := range patterns {
			if _, err := fmt.Fprintln(out, p); err != nil {
				return err
			}
		}
		return nil
	}
	return fmt.Errorf("unknown command %q", args[0])
}

func readFiles(in io.Reader) ([]File, error) {
	var files []File
	scanner := bufio.NewScanner(in)
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			continue
		}
		added, path, ok := strings.Cut(line, "\t")
		if !ok {
			return nil, fmt.Errorf("changed file line %q has no tab", line)
		}
		n, err := strconv.Atoi(added)
		if err != nil {
			return nil, fmt.Errorf("changed file line %q: %w", line, err)
		}
		files = append(files, File{Path: path, Added: n})
	}
	return files, scanner.Err()
}

// filesIn returns the files under dir, which gremlins scans as ./dir/...
func filesIn(dir string, files []File) []File {
	var in []File
	for _, f := range files {
		if dir == "." || strings.HasPrefix(f.Path, dir+"/") {
			in = append(in, f)
		}
	}
	return in
}

// Keys returns dir's shard keys: dir alone when its changed lines fit the
// budget, otherwise one key per shard.
func Keys(dir string, files []File, budget int) []string {
	n := shardCount(files, budget)
	if n == 1 {
		return []string{dir}
	}
	keys := make([]string, 0, n)
	for i := 1; i <= n; i++ {
		keys = append(keys, fmt.Sprintf("%s:%d/%d", dir, i, n))
	}
	return keys
}

func shardCount(files []File, budget int) int {
	total := 0
	for _, f := range files {
		total += f.Added
	}
	// One shard per budget's worth of lines, but never more shards than
	// files, since a file is the smallest unit.
	return max(1, min(len(files), (total+budget-1)/budget))
}

// Split deals files into n shards, largest first, each to the shard with
// the fewest lines so far (the lowest index on a tie).
func Split(files []File, n int) [][]File {
	sorted := slices.Clone(files)
	slices.SortFunc(sorted, func(a, b File) int {
		if a.Added != b.Added {
			return b.Added - a.Added
		}
		return strings.Compare(a.Path, b.Path)
	})
	shards := make([][]File, n)
	load := make([]int, n)
	for _, f := range sorted {
		lightest := 0
		for i := range load {
			if load[i] < load[lightest] {
				lightest = i
			}
		}
		shards[lightest] = append(shards[lightest], f)
		load[lightest] += f.Added
	}
	return shards
}

// Exclusions returns regexps for the files other shards of key's directory
// mutate, as paths relative to that directory. A key without a shard
// suffix excludes nothing.
func Exclusions(key string, files []File, budget int) ([]string, error) {
	dir, shard, ok := strings.Cut(key, ":")
	if !ok {
		return nil, nil
	}
	index, count, err := parseShard(shard)
	if err != nil {
		return nil, fmt.Errorf("shard key %q: %w", key, err)
	}
	in := filesIn(dir, files)
	if n := shardCount(in, budget); n != count {
		return nil, fmt.Errorf("shard key %q: the diff now splits %s into %d shards", key, dir, n)
	}
	var patterns []string
	for i, s := range Split(in, count) {
		if i == index-1 {
			continue
		}
		for _, f := range s {
			rel := strings.TrimPrefix(f.Path, dir+"/")
			patterns = append(patterns, "^"+regexp.QuoteMeta(rel)+"$")
		}
	}
	slices.Sort(patterns)
	return patterns, nil
}

func parseShard(s string) (index, count int, err error) {
	i, n, ok := strings.Cut(s, "/")
	if !ok {
		return 0, 0, errors.New("want i/n")
	}
	index, err = strconv.Atoi(i)
	if err != nil {
		return 0, 0, err
	}
	count, err = strconv.Atoi(n)
	if err != nil {
		return 0, 0, err
	}
	if index < 1 || index > count {
		return 0, 0, fmt.Errorf("shard %d isn't between 1 and %d", index, count)
	}
	return index, count, nil
}
