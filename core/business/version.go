package business

import (
	"regexp"
	"strconv"
	"strings"
)

// ---- version.ts compareSemver 移植：语义版本比较单一权威 ----

var semverNumRe = regexp.MustCompile(`^\d+$`)

// jsParseIntPrefix：JS parseInt 语义——前导数字段，无则 0（NaN||0）。
func jsParseIntPrefix(s string) int {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == 0 {
		return 0
	}
	n, err := strconv.Atoi(s[:i])
	if err != nil {
		return 0
	}
	return n
}

// CompareSemver：a>b→1、a<b→-1、相等→0。容忍前导 v 与 build 后缀（忽略）。
// 主版本段数字逐段比较；同主版本「有 prerelease」<「无」；双 prerelease 逐段
// （数字段按数字、字母段 ASCII、数字<字母、段长长者大）。
func CompareSemver(a, b string) int {
	parse := func(v string) ([]int, []string) {
		stripped := v
		if len(stripped) > 0 && (stripped[0] == 'v' || stripped[0] == 'V') {
			stripped = stripped[1:]
		}
		stripped = strings.SplitN(stripped, "+", 2)[0]
		dash := strings.Index(stripped, "-")
		mainStr := stripped
		preStr := ""
		if dash >= 0 {
			mainStr = stripped[:dash]
			preStr = stripped[dash+1:]
		}
		main := []int{}
		for _, p := range strings.Split(mainStr, ".") {
			main = append(main, jsParseIntPrefix(p))
		}
		var pre []string
		if preStr != "" {
			pre = strings.Split(preStr, ".")
		}
		return main, pre
	}
	amain, apre := parse(a)
	bmain, bpre := parse(b)

	maxLen := len(amain)
	if len(bmain) > maxLen {
		maxLen = len(bmain)
	}
	for i := 0; i < maxLen; i++ {
		var na, nb int
		if i < len(amain) {
			na = amain[i]
		}
		if i < len(bmain) {
			nb = bmain[i]
		}
		if na > nb {
			return 1
		}
		if na < nb {
			return -1
		}
	}

	aHas := len(apre) > 0
	bHas := len(bpre) > 0
	if !aHas && !bHas {
		return 0
	}
	if !aHas {
		return 1
	}
	if !bHas {
		return -1
	}
	maxPre := len(apre)
	if len(bpre) > maxPre {
		maxPre = len(bpre)
	}
	for i := 0; i < maxPre; i++ {
		if i >= len(apre) {
			return -1
		}
		if i >= len(bpre) {
			return 1
		}
		sa, sb := apre[i], bpre[i]
		numA := semverNumRe.MatchString(sa)
		numB := semverNumRe.MatchString(sb)
		if numA && numB {
			na, _ := strconv.Atoi(sa)
			nb, _ := strconv.Atoi(sb)
			if na > nb {
				return 1
			}
			if na < nb {
				return -1
			}
		} else if numA {
			return -1
		} else if numB {
			return 1
		} else {
			if sa > sb {
				return 1
			}
			if sa < sb {
				return -1
			}
		}
	}
	return 0
}

var strictDigitsVersionRe = regexp.MustCompile(`^\d+\.\d+\.\d+$`)
