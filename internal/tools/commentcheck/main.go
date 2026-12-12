package main

import (
	"bufio"
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"sort"
	"strings"
)

const allowFile = "comments.allow"

func main() {
	update := flag.Bool("update", false, "rewrite "+allowFile+" to allow every comment in the tree")
	flag.Parse()
	if err := run(*update, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "commentcheck:", err)
		os.Exit(1)
	}
}

func run(update bool, stdout io.Writer) error {
	files, err := trackedFiles()
	if err != nil {
		return err
	}
	found, err := collect(files, os.ReadFile)
	if err != nil {
		return err
	}
	if update {
		return os.WriteFile(allowFile, formatAllow(found), 0o644)
	}
	raw, err := os.ReadFile(allowFile)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	allowed, err := parseAllow(raw)
	if err != nil {
		return err
	}
	unallowed, stale := compare(found, allowed)
	for _, e := range unallowed {
		if _, err := fmt.Fprintf(stdout, "%s:%d: comment not in %s: %s\n", e.path, e.line, allowFile, e.text); err != nil {
			return err
		}
	}
	for _, e := range stale {
		if _, err := fmt.Fprintf(stdout, "%s: %s allows a comment that no longer exists: %s\n", e.path, allowFile, e.text); err != nil {
			return err
		}
	}
	if len(unallowed)+len(stale) > 0 {
		return fmt.Errorf("%d comments not allowed, %d stale allowances; delete the comment, or add it to %s for review (go run ./internal/tools/commentcheck -update)", len(unallowed), len(stale), allowFile)
	}
	return nil
}

type entry struct {
	path string
	line int
	text string
}

func (e entry) key() string { return e.path + "\t" + e.text }

func trackedFiles() ([]string, error) {
	out, err := exec.Command("git", "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--deduplicate").Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-files: %w", err)
	}
	var files []string
	for f := range strings.SplitSeq(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		if f != "" {
			files = append(files, f)
		}
	}
	return files, nil
}

func collect(files []string, read func(string) ([]byte, error)) ([]entry, error) {
	var found []entry
	var unknown []string
	for _, f := range files {
		scan, known := scannerFor(f)
		if !known {
			unknown = append(unknown, f)
			continue
		}
		if scan == nil {
			continue
		}
		src, err := read(f)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		cs, err := scan(f, src)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		for _, c := range cs {
			found = append(found, entry{path: f, line: c.line, text: c.text})
		}
	}
	if len(unknown) > 0 {
		return nil, fmt.Errorf("no comment syntax known for %s; teach scannerFor about it", strings.Join(unknown, ", "))
	}
	return found, nil
}

func formatAllow(found []entry) []byte {
	keys := make([]string, len(found))
	for i, e := range found {
		keys[i] = e.key()
	}
	sort.Strings(keys)
	var b bytes.Buffer
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte('\n')
	}
	return b.Bytes()
}

func parseAllow(raw []byte) (map[string]int, error) {
	allowed := map[string]int{}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(nil, 1<<20)
	for n := 1; sc.Scan(); n++ {
		line := sc.Text()
		if line == "" {
			continue
		}
		if !strings.Contains(line, "\t") {
			return nil, fmt.Errorf("%s:%d: want <path><TAB><comment text>", allowFile, n)
		}
		allowed[line]++
	}
	return allowed, sc.Err()
}

func compare(found []entry, allowed map[string]int) (unallowed, stale []entry) {
	left := make(map[string]int, len(allowed))
	for k, n := range allowed {
		left[k] = n
	}
	for _, e := range found {
		if left[e.key()] > 0 {
			left[e.key()]--
			continue
		}
		unallowed = append(unallowed, e)
	}
	for k, n := range left {
		p, text, _ := strings.Cut(k, "\t")
		for range n {
			stale = append(stale, entry{path: p, text: text})
		}
	}
	sort.Slice(stale, func(i, j int) bool { return stale[i].key() < stale[j].key() })
	return unallowed, stale
}

func scannerFor(file string) (func(string, []byte) ([]comment, error), bool) {
	base := path.Base(file)
	switch base {
	case "Makefile":
		return hashScanner(hashOpts{quotes: true, quotesPerLine: true}), true
	case "Containerfile", ".gitignore", ".containerignore":
		return hashScanner(hashOpts{wholeLineOnly: true}), true
	case "LICENSE", "go.mod", "go.sum", "flake.lock", allowFile:
		return nil, true
	}
	switch path.Ext(base) {
	case ".go":
		return goComments, true
	case ".sh":
		return hashScanner(hashOpts{quotes: true, heredocs: true, shebang: true}), true
	case ".yaml", ".yml":
		return hashScanner(hashOpts{quotes: true, quotesPerLine: true, quotesAtWordStart: true}), true
	case ".nix":
		return hashScanner(hashOpts{quotes: true, blockComments: true}), true
	case ".example":
		return hashScanner(hashOpts{quotes: true, quotesPerLine: true}), true
	case ".sql":
		return sqlComments, true
	case ".md":
		return nil, true
	}
	return nil, false
}
