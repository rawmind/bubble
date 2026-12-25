package hostexport

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

type rsyncRule struct {
	include bool
	dirOnly bool
	full    bool
	re      *regexp.Regexp
}

type RuleSet struct {
	rules []rsyncRule
}

func NewRuleSet(rules []string) RuleSet {
	var includes, excludes []rsyncRule
	for _, raw := range rules {
		include := strings.HasPrefix(raw, "!")
		pattern := strings.TrimPrefix(raw, "!")
		r, ok := compileRsyncPattern(pattern)
		if !ok {
			continue
		}
		r.include = include
		if include {
			includes = append(includes, r)
		} else {
			excludes = append(excludes, r)
		}
	}
	return RuleSet{rules: append(includes, excludes...)}
}

func (rs RuleSet) Empty() bool { return len(rs.rules) == 0 }

func compileRsyncPattern(pattern string) (rsyncRule, bool) {
	var r rsyncRule
	if strings.HasSuffix(pattern, "/") {
		r.dirOnly = true
		pattern = strings.TrimRight(pattern, "/")
	}
	if pattern == "" {
		return r, false
	}
	anchored := strings.HasPrefix(pattern, "/")
	pattern = strings.TrimLeft(pattern, "/")
	if pattern == "" {
		return r, false
	}
	r.full = anchored || strings.Contains(pattern, "/") || strings.Contains(pattern, "**")
	body, ok := globToRegexp(pattern)
	if !ok {
		return r, false
	}
	switch {
	case anchored || strings.Contains(pattern, "**"):
		body = "^" + body + "$"
	case r.full:
		body = "(^|/)" + body + "$"
	default:
		body = "^" + body + "$"
	}
	re, err := regexp.Compile(body)
	if err != nil {
		return r, false
	}
	r.re = re
	return r, true
}

var posixClasses = map[string]bool{
	"alnum": true, "alpha": true, "blank": true, "cntrl": true, "digit": true, "graph": true,
	"lower": true, "print": true, "punct": true, "space": true, "upper": true, "xdigit": true,
}

func bracketToRegexp(p string) (class string, end int, closed, ok bool) {
	i := 0
	negate := false
	if i < len(p) && (p[i] == '!' || p[i] == '^') {
		negate = true
		i++
	}
	var b strings.Builder
	b.WriteByte('[')
	if negate {
		b.WriteByte('^')
	}
	literal := func(r rune) string { return fmt.Sprintf(`\x{%x}`, r) }
	next := func() (rune, bool, bool) {
		if p[i] == '\\' && i+1 < len(p) {
			i++
		}
		r, size := utf8.DecodeRuneInString(p[i:])
		i += size
		return r, r != utf8.RuneError || size != 1, true
	}
	valid := true
	first := true
	for i < len(p) {
		if p[i] == ']' && !first {
			return b.String() + "]", i, true, valid
		}
		first = false
		if strings.HasPrefix(p[i:], "[:") {
			if j := strings.Index(p[i+2:], ":]"); j >= 0 {
				name := p[i+2 : i+2+j]
				if posixClasses[name] {
					b.WriteString("[:" + name + ":]")
				} else {
					valid = false
				}
				i += j + 4
				continue
			}
		}
		lo, good, _ := next()
		if !good {
			valid = false
		}
		if i+1 < len(p) && p[i] == '-' && p[i+1] != ']' {
			i++
			if strings.HasPrefix(p[i:], "[:") && strings.Contains(p[i+2:], ":]") {
				valid = false
				continue
			}
			hi, good, _ := next()
			if !good || hi < lo {
				valid = false
				continue
			}
			b.WriteString(literal(lo) + "-" + literal(hi))
			continue
		}
		b.WriteString(literal(lo))
	}
	return "", 0, false, true
}

func globToRegexp(p string) (string, bool) {
	var b strings.Builder
	for i := 0; i < len(p); i++ {
		c := p[i]
		switch c {
		case '*':
			if i+1 < len(p) && p[i+1] == '*' {
				b.WriteString(".*")
				i++
				for i+1 < len(p) && p[i+1] == '*' {
					i++
				}
			} else {
				b.WriteString("[^/]*")
			}
		case '?':
			b.WriteString("[^/]")
		case '[':
			class, end, closed, ok := bracketToRegexp(p[i+1:])
			if !closed {
				b.WriteString(`\[`)
				continue
			}
			if !ok {
				return "", false
			}
			b.WriteString(class)
			i += 1 + end
		case '\\':
			if i+1 < len(p) {
				i++
				b.WriteString(regexp.QuoteMeta(string(p[i])))
			} else {
				b.WriteString(`\\`)
			}
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	return b.String(), true
}

func (rs RuleSet) matchOne(name string, dir bool) (excluded, matched bool) {
	base := name
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		base = name[i+1:]
	}
	for _, r := range rs.rules {
		if r.dirOnly && !dir {
			continue
		}
		subject := base
		if r.full {
			subject = name
		}
		if r.re.MatchString(subject) {
			return !r.include, true
		}
	}
	return false, false
}

func (rs RuleSet) Hides(name string) bool {
	if len(rs.rules) == 0 {
		return false
	}
	for i := 0; i < len(name); i++ {
		if name[i] != '/' {
			continue
		}
		if excluded, _ := rs.matchOne(name[:i], true); excluded {
			return true
		}
	}
	excluded, _ := rs.matchOne(name, false)
	return excluded
}

func SameRules(a, b []string) bool {
	clean := func(rules []string) []string {
		var out []string
		for _, r := range rules {
			r = strings.TrimSpace(r)
			if r == "" || strings.HasPrefix(r, "#") {
				continue
			}
			out = append(out, r)
		}
		return out
	}
	x, y := clean(a), clean(b)
	if len(x) != len(y) {
		return false
	}
	for i := range x {
		if x[i] != y[i] {
			return false
		}
	}
	return true
}
