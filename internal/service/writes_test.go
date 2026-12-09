package service

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Every write must go through s.tx so it carries the actor, role and app for the activity log.
// A direct s.Pool.Exec/Query/QueryRow whose SQL is insert/update/delete fails the build.
func TestNoDirectPoolWrites(t *testing.T) {
	call := regexp.MustCompile(`s\.Pool\.(Exec|QueryRow|Query)\(`)
	write := regexp.MustCompile("(?is)\\b(insert\\s+into|update\\s+\\w+\\s+set|delete\\s+from)\\b")
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		for _, loc := range call.FindAllStringIndex(src, -1) {
			rest := callArgs(src[loc[1]:])
			if write.MatchString(rest) {
				line := 1 + strings.Count(src[:loc[0]], "\n")
				t.Errorf("%s:%d: direct s.Pool write; use s.tx", f, line)
			}
		}
	}
}

// callArgs returns the text of a call's arguments, up to its closing paren; parens inside string literals are skipped.
func callArgs(s string) string {
	depth := 1
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '`':
			i += strings.IndexByte(s[i+1:], '`') + 1
		case '"':
			for i++; i < len(s) && s[i] != '"'; i++ {
				if s[i] == '\\' {
					i++
				}
			}
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				return s[:i]
			}
		}
	}
	return s
}
