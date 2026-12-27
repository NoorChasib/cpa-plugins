package mask

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// Exact-value masking.
const (
	exactMinLen  = 20
	exactMaxLen  = 512
	exactMaxSeps = 4
	exactRuleID  = "exact"

	// The two formulas are pkg/fingerprint's ExactFP and CallerScope; pkg/mask imports nothing from
	// this module, and a test checks both stay equal.
	exactFPPrefix     = "chat-archive/exact/v1\x00"
	callerScopePrefix = "cli-proxy-api:caller-scope:v1\x00"
)

// runClass is [A-Za-z0-9_\-+/=.~].
var runClass = alnumClass("_-+/=.~")

func alnumClass(extra string) (t [256]bool) {
	for c := 'a'; c <= 'z'; c++ {
		t[c] = true
	}
	for c := 'A'; c <= 'Z'; c++ {
		t[c] = true
	}
	for c := '0'; c <= '9'; c++ {
		t[c] = true
	}
	for i := range len(extra) {
		c := extra[i]
		t[c] = true
	}
	return t
}

func (m *Masker) exactEnabled() bool { return len(m.exact) > 0 || len(m.callers) > 0 }

// Scan raw bytes first so a decoded match never displaces an exact raw label.
func (m *Masker) addExact(s string, acc []span, v *view) []span {
	if len(s) >= exactMinLen {
		acc = m.addExactMapped(s, acc, nil)
	}
	if v != nil && len(v.text) >= exactMinLen {
		acc = m.addExactMapped(v.text, acc, v)
	}
	return acc
}

// addExactMapped merges each run's first exact match with overlapping rule
// spans. Decoded spans map back to the original input before merging.
func (m *Masker) addExactMapped(t string, acc []span, v *view) []span {
	for i := 0; i < len(t); {
		if !runClass[t[i]] {
			i++
			continue
		}
		j := i + 1
		for j < len(t) && runClass[t[j]] {
			j++
		}
		if j-i >= exactMinLen {
			if sp, ok := m.exactRun(t, i, j); ok {
				if v != nil {
					sp.start, sp.end = v.rawStart(sp.start), v.rawEnd(sp.end)
				}
				acc = mergeInsert(acc, sp, true)
			}
		}
		i = j
	}
	return acc
}

// Trim classes of exactRun: a value ending a sentence ("V.", "V..."), on a diff line ("+V", "-V") or
// glued to punctuation.
const (
	exactTrimTrailing = ".~-_+="
	exactTrimLeading  = "+-._~"
)

// exactRun tries the whole run, suffixes after the first four separators
// ('=' or '/') and the last, then segments ending at the first four. It
// finishes with trailing, leading, combined and last-suffix trims. At most
// 14 candidates are tested, each limited to 20–512 bytes regardless of run length.
func (m *Masker) exactRun(s string, a, b int) (span, bool) {
	if sp, ok := m.exactTest(s, a, b); ok {
		return sp, true
	}
	var seps [exactMaxSeps]int
	n, last := 0, -1
	for p := a; p < b; p++ {
		if s[p] == '=' || s[p] == '/' {
			if n < exactMaxSeps {
				seps[n] = p
				n++
			}
			last = p
		}
	}
	for k := 0; k < n; k++ {
		if sp, ok := m.exactTest(s, seps[k]+1, b); ok {
			return sp, true
		}
	}
	if n > 0 && last != seps[n-1] {
		if sp, ok := m.exactTest(s, last+1, b); ok {
			return sp, true
		}
	}
	start := a
	for _, end := range seps[:n] {
		if sp, ok := m.exactTest(s, start, end); ok {
			return sp, true
		}
		start = end + 1
	}
	tb := b
	for tb > a && strings.IndexByte(exactTrimTrailing, s[tb-1]) >= 0 {
		tb--
	}
	ta := a
	for ta < b && strings.IndexByte(exactTrimLeading, s[ta]) >= 0 {
		ta++
	}
	if tb != b {
		if sp, ok := m.exactTest(s, a, tb); ok {
			return sp, true
		}
	}
	if ta != a {
		if sp, ok := m.exactTest(s, ta, b); ok {
			return sp, true
		}
	}
	if ta != a && tb != b && ta < tb {
		if sp, ok := m.exactTest(s, ta, tb); ok {
			return sp, true
		}
	}
	if last >= 0 && tb != b && last+1 < tb {
		if sp, ok := m.exactTest(s, last+1, tb); ok {
			return sp, true
		}
	}
	return span{}, false
}

func (m *Masker) exactTest(s string, a, b int) (span, bool) {
	if b-a < exactMinLen || b-a > exactMaxLen {
		return span{}, false
	}
	v := s[a:b]
	if len(m.exact) > 0 {
		fp := prefixedSum(exactFPPrefix, v)
		if _, ok := m.exact[fp]; ok {
			return span{start: a, end: b, rule: -1, fp12: hex.EncodeToString(fp[:6])}, true
		}
	}
	if len(m.callers) > 0 {
		fp := prefixedSum(callerScopePrefix, v)
		if _, ok := m.callers[fp]; ok {
			return span{start: a, end: b, rule: -1, fp12: hex.EncodeToString(fp[:6])}, true
		}
	}
	return span{}, false
}

// prefixedSum is sha256(prefix + v) without allocating for v up to exactMaxLen bytes.
func prefixedSum(prefix, v string) [32]byte {
	var buf [len(callerScopePrefix) + exactMaxLen]byte
	n := copy(buf[:], prefix)
	n += copy(buf[n:], v)
	return sha256.Sum256(buf[:n])
}
