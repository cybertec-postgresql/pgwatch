package sources

import (
	"errors"
	"net/url"
	"strings"
)

// PasswordPlaceholder stands in for a stored password in the REST API.
const PasswordPlaceholder = "xxxxx"

var (
	ErrPasswordChanged  = errors.New("re-enter the password when the connection string changes")
	ErrNoStoredPassword = errors.New("no stored password to keep")
)

// pwSpan is a password position: the byte range of its value in the string.
// name tells positions apart: "userinfo" or the keyword/parameter name.
type pwSpan struct {
	name       string
	start, end int
}

func isPasswordKey(k string) bool { return k == "password" || k == "sslpassword" }

// passwordSpans locates the password positions of a libpq URI, a URL or a
// libpq keyword/value string. It reports false when s is none of them.
func passwordSpans(s string) ([]pwSpan, bool) {
	if hasScheme(s) {
		return urlSpans(s)
	}
	return kvSpans(s)
}

func hasScheme(s string) bool {
	i := strings.Index(s, "://")
	if i < 1 || !isAlpha(s[0]) {
		return false
	}
	for j := 1; j < i; j++ {
		c := s[j]
		if !isAlpha(c) && (c < '0' || c > '9') && c != '+' && c != '-' && c != '.' {
			return false
		}
	}
	return true
}

func isAlpha(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

func urlSpans(s string) ([]pwSpan, bool) {
	var spans []pwSpan
	start := strings.Index(s, "://") + 3
	authEnd := len(s)
	if i := strings.IndexAny(s[start:], "/?#"); i >= 0 {
		authEnd = start + i
	}
	if at := strings.LastIndexByte(s[start:authEnd], '@'); at >= 0 {
		if c := strings.IndexByte(s[start:start+at], ':'); c >= 0 {
			spans = append(spans, pwSpan{"userinfo", start + c + 1, start + at})
		}
	}
	rest := s[authEnd:]
	if i := strings.IndexByte(rest, '#'); i >= 0 {
		rest = rest[:i]
	}
	q := strings.IndexByte(rest, '?')
	if q < 0 {
		return spans, true
	}
	qStart, qEnd := authEnd+q+1, authEnd+len(rest)
	for pos := qStart; pos <= qEnd; {
		next := qEnd
		if i := strings.IndexByte(s[pos:qEnd], '&'); i >= 0 {
			next = pos + i
		}
		if eq := strings.IndexByte(s[pos:next], '='); eq >= 0 {
			key, err := url.QueryUnescape(s[pos : pos+eq])
			if err != nil {
				return nil, false
			}
			if isPasswordKey(key) {
				spans = append(spans, pwSpan{key, pos + eq + 1, next})
			}
		}
		pos = next + 1
	}
	return spans, true
}

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v'
}

// kvSpans follows the libpq rules for keyword/value strings: values are
// quoted with ' or end at whitespace, and a backslash escapes the next byte.
func kvSpans(s string) ([]pwSpan, bool) {
	var spans []pwSpan
	i, n := 0, len(s)
	skip := func() {
		for i < n && isSpace(s[i]) {
			i++
		}
	}
	for {
		skip()
		if i >= n {
			return spans, true
		}
		k := i
		for i < n && s[i] != '=' && !isSpace(s[i]) {
			i++
		}
		key := s[k:i]
		skip()
		if key == "" || i >= n || s[i] != '=' {
			return nil, false
		}
		i++
		skip()
		vStart := i
		if i < n && s[i] == '\'' {
			i++
			for {
				if i >= n {
					return nil, false
				}
				if s[i] == '\\' {
					i += 2
					continue
				}
				if s[i] == '\'' {
					i++
					break
				}
				i++
			}
		} else {
			for i < n && !isSpace(s[i]) {
				if s[i] == '\\' {
					i++
				}
				i++
			}
		}
		if i > n {
			return nil, false // trailing backslash
		}
		if isPasswordKey(key) {
			end := i
			if end-vStart == 2 && s[vStart] == '\'' {
				end = vStart // '' is an empty value
			}
			spans = append(spans, pwSpan{key, vStart, end})
		}
	}
}

// RedactConnStr returns s with the value at every password position replaced
// by PasswordPlaceholder. An empty value is left alone, and a string that
// cannot be parsed is replaced as a whole.
func RedactConnStr(s string) string {
	spans, ok := passwordSpans(s)
	if !ok {
		return PasswordPlaceholder
	}
	var b strings.Builder
	prev := 0
	for _, sp := range spans {
		if sp.start == sp.end {
			continue
		}
		b.WriteString(s[prev:sp.start])
		b.WriteString(PasswordPlaceholder)
		prev = sp.end
	}
	if prev == 0 {
		return s
	}
	b.WriteString(s[prev:])
	return b.String()
}

// ResolveConnStr replaces every placeholder in submitted with the value the
// stored string has at the same position. It fails with ErrNoStoredPassword
// when there is none, and with ErrPasswordChanged when anything but the
// password differs from stored.
func ResolveConnStr(submitted, stored string) (string, error) {
	if submitted == PasswordPlaceholder {
		if stored == "" {
			return "", ErrNoStoredPassword
		}
		return stored, nil
	}
	sub, ok := passwordSpans(submitted)
	if !ok {
		return submitted, nil
	}
	hasPlaceholder := false
	for _, sp := range sub {
		hasPlaceholder = hasPlaceholder || submitted[sp.start:sp.end] == PasswordPlaceholder
	}
	if !hasPlaceholder {
		return submitted, nil
	}
	st, ok := passwordSpans(stored)
	if !ok {
		return "", ErrNoStoredPassword
	}
	byName := map[string][]pwSpan{}
	for _, sp := range st {
		byName[sp.name] = append(byName[sp.name], sp)
	}
	seen := map[string]int{}
	var b strings.Builder
	prev := 0
	for _, sp := range sub {
		k := seen[sp.name]
		seen[sp.name]++
		if submitted[sp.start:sp.end] != PasswordPlaceholder {
			continue
		}
		if k >= len(byName[sp.name]) || byName[sp.name][k].start == byName[sp.name][k].end {
			return "", ErrNoStoredPassword
		}
		old := byName[sp.name][k]
		b.WriteString(submitted[prev:sp.start])
		b.WriteString(stored[old.start:old.end])
		prev = sp.end
	}
	if RedactConnStr(submitted) != RedactConnStr(stored) {
		return "", ErrPasswordChanged
	}
	b.WriteString(submitted[prev:])
	return b.String(), nil
}
