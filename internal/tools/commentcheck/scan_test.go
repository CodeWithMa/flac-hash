package main

import (
	"reflect"
	"testing"
)

func TestScanners(t *testing.T) {
	cases := []struct {
		file string
		src  string
		want []comment
	}{
		{"a.go", "package a\n\n//go:generate x\n// one\n// two\nvar s = \"// no\" // three\n", []comment{{4, "one two"}, {6, "three"}}},
		{"a.sh", "#!/bin/sh\n# one\n# two\necho \"a # b\" 'c # d' $# ${#x} # three\ncat <<'EOF'\n# not\nEOF\nread -ra a <<<\"$x\"\n# four\n", []comment{{2, "one two"}, {4, "three"}, {9, "four"}}},
		{"a.yaml", "a: don't # one\nb: '#/x'\nc: \"x # y\"\n# two\n", []comment{{1, "one"}, {4, "two"}}},
		{"a.sql", "-- one\nSELECT '-- no', 1; -- two\n/* three\nfour */\n", []comment{{1, "one"}, {2, "two"}, {3, "three four"}}},
		{"Containerfile", "# one\nRUN echo # literal\n", []comment{{1, "one"}}},
		{".gitignore", "# one\nfoo#bar\n", []comment{{1, "one"}}},
		{"Makefile", "# one\n# two\n\nX := a\\#b\nall:\n\techo hi # three\n", []comment{{1, "one two"}, {6, "three"}}},
		{"flake.nix", "{ a = \"# no\"; /* one */ } # two\n", []comment{{1, "one"}, {1, "two"}}},
	}
	for _, c := range cases {
		scan, known := scannerFor(c.file)
		if !known || scan == nil {
			t.Fatalf("%s: no scanner", c.file)
		}
		got, err := scan(c.file, []byte(c.src))
		if err != nil {
			t.Fatalf("%s: %v", c.file, err)
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.file, got, c.want)
		}
	}
}

func TestUnknownFileTypeFails(t *testing.T) {
	_, err := collect([]string{"x.py"}, func(string) ([]byte, error) { return nil, nil })
	if err == nil {
		t.Fatal("collect accepted a file type it cannot scan")
	}
}

func TestCompare(t *testing.T) {
	found := []entry{{"a.go", 1, "x"}, {"a.go", 9, "x"}, {"b.go", 2, "y"}}
	allowed := map[string]int{"a.go\tx": 1, "c.go\tz": 1}
	unallowed, stale := compare(found, allowed)
	if want := []entry{{"a.go", 9, "x"}, {"b.go", 2, "y"}}; !reflect.DeepEqual(unallowed, want) {
		t.Errorf("unallowed = %v, want %v", unallowed, want)
	}
	if want := []entry{{"c.go", 0, "z"}}; !reflect.DeepEqual(stale, want) {
		t.Errorf("stale = %v, want %v", stale, want)
	}
}
