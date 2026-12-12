package main

import (
	"go/parser"
	"go/token"
	"strings"
)

type comment struct {
	line int
	text string
}

func normalize(s string) string { return strings.Join(strings.Fields(s), " ") }

func goComments(file string, src []byte) ([]comment, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, file, src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	var out []comment
	for _, g := range f.Comments {
		var parts []string
		line := 0
		for _, c := range g.List {
			if strings.HasPrefix(c.Text, "//go:") {
				continue
			}
			if line == 0 {
				line = fset.Position(c.Pos()).Line
			}
			t := strings.TrimPrefix(c.Text, "//")
			t = strings.TrimSuffix(strings.TrimPrefix(t, "/*"), "*/")
			parts = append(parts, t)
		}
		if len(parts) > 0 {
			out = append(out, comment{line: line, text: normalize(strings.Join(parts, " "))})
		}
	}
	return out, nil
}

type grouper struct {
	out      []comment
	lastLine int
	open     bool
}

func (g *grouper) add(line int, text string, wholeLine bool) {
	if wholeLine && g.open && g.lastLine == line-1 {
		last := &g.out[len(g.out)-1]
		last.text = normalize(last.text + " " + text)
	} else {
		g.out = append(g.out, comment{line: line, text: normalize(text)})
	}
	g.lastLine = line
	g.open = wholeLine
}

type hashOpts struct {
	wholeLineOnly     bool
	quotes            bool
	quotesPerLine     bool
	quotesAtWordStart bool
	heredocs          bool
	shebang           bool
	blockComments     bool
}

func hashScanner(o hashOpts) func(string, []byte) ([]comment, error) {
	return func(_ string, src []byte) ([]comment, error) {
		var g grouper
		var quote byte
		heredocEnd := ""
		inBlock := false
		var block strings.Builder
		blockLine := 0
		for i, line := range strings.Split(string(src), "\n") {
			n := i + 1
			if heredocEnd != "" {
				if strings.TrimLeft(line, "\t") == heredocEnd {
					heredocEnd = ""
				}
				continue
			}
			if o.shebang && n == 1 && strings.HasPrefix(line, "#!") {
				continue
			}
			trimmed := strings.TrimSpace(line)
			if o.wholeLineOnly {
				if strings.HasPrefix(trimmed, "#") {
					g.add(n, trimmed[1:], true)
				}
				continue
			}
			if o.quotesPerLine {
				quote = 0
			}
			for j := 0; j < len(line); j++ {
				c := line[j]
				if inBlock {
					if strings.HasPrefix(line[j:], "*/") {
						inBlock = false
						g.add(blockLine, block.String(), false)
						block.Reset()
						j++
					} else {
						block.WriteByte(c)
					}
					continue
				}
				if quote != 0 {
					if c == '\\' && quote == '"' {
						j++
					} else if c == quote {
						quote = 0
					}
					continue
				}
				atWordStart := j == 0 || strings.IndexByte(" \t", line[j-1]) >= 0
				switch {
				case o.quotes && (c == '"' || c == '\''):
					if !o.quotesAtWordStart || j == 0 || strings.IndexByte(" \t:[{,-", line[j-1]) >= 0 {
						quote = c
					}
				case c == '\\':
					j++
				case o.blockComments && strings.HasPrefix(line[j:], "/*"):
					inBlock = true
					blockLine = n
					j++
				case c == '#' && atWordStart:
					g.add(n, line[j+1:], strings.TrimSpace(line[:j]) == "")
					j = len(line)
				case o.heredocs && strings.HasPrefix(line[j:], "<<<"):
					j += 2
				case o.heredocs && strings.HasPrefix(line[j:], "<<"):
					heredocEnd = heredocDelimiter(line[j+2:])
					j++
				}
			}
			if inBlock {
				block.WriteByte(' ')
			}
		}
		return g.out, nil
	}
}

func heredocDelimiter(rest string) string {
	rest = strings.TrimPrefix(rest, "-")
	rest = strings.TrimLeft(rest, " ")
	end := strings.IndexAny(rest, " \t;|&>)")
	if end >= 0 {
		rest = rest[:end]
	}
	return strings.Trim(rest, `'"`)
}

func sqlComments(_ string, src []byte) ([]comment, error) {
	var g grouper
	inString := false
	inBlock := false
	var block strings.Builder
	blockLine := 0
	for i, line := range strings.Split(string(src), "\n") {
		n := i + 1
		for j := 0; j < len(line); j++ {
			c := line[j]
			switch {
			case inBlock:
				if strings.HasPrefix(line[j:], "*/") {
					inBlock = false
					g.add(blockLine, block.String(), false)
					block.Reset()
					j++
				} else {
					block.WriteByte(c)
				}
			case inString:
				if c == '\'' {
					inString = false
				}
			case c == '\'':
				inString = true
			case strings.HasPrefix(line[j:], "--"):
				g.add(n, line[j+2:], strings.TrimSpace(line[:j]) == "")
				j = len(line)
			case strings.HasPrefix(line[j:], "/*"):
				inBlock = true
				blockLine = n
				j++
			}
		}
		if inBlock {
			block.WriteByte(' ')
		}
	}
	return g.out, nil
}
