package platform

import (
	"regexp"
	"strconv"
	"strings"
)

var semverNumericPartRe = regexp.MustCompile(`^\d+$`)

// jsParseIntPrefix 复刻 JS parseInt(p,10)||0：取十进制前缀，无法解析按 0。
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

// CompareSemver：a>b→1、a<b→-1、相等→0。与 src/shared/version.ts 同语义：
// 容忍前导 v；build 后缀忽略；正式版大于同主版本 prerelease。
func CompareSemver(a, b string) int {
	parse := func(v string) (main []int, pre []string) {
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
		for _, p := range strings.Split(mainStr, ".") {
			main = append(main, jsParseIntPrefix(p))
		}
		if preStr != "" {
			pre = strings.Split(preStr, ".")
		}
		return main, pre
	}
	amain, apre := parse(a)
	bmain, bpre := parse(b)
	maxLen := max(len(amain), len(bmain))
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

	aHas, bHas := len(apre) > 0, len(bpre) > 0
	if !aHas && !bHas {
		return 0
	}
	if !aHas {
		return 1
	}
	if !bHas {
		return -1
	}
	maxPre := max(len(apre), len(bpre))
	for i := 0; i < maxPre; i++ {
		if i >= len(apre) {
			return -1
		}
		if i >= len(bpre) {
			return 1
		}
		sa, sb := apre[i], bpre[i]
		numA, numB := semverNumericPartRe.MatchString(sa), semverNumericPartRe.MatchString(sb)
		switch {
		case numA && numB:
			na, _ := strconv.Atoi(sa)
			nb, _ := strconv.Atoi(sb)
			if na > nb {
				return 1
			}
			if na < nb {
				return -1
			}
		case numA:
			return -1
		case numB:
			return 1
		default:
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

// EncodeMajorMinor：major*1000+minor；无法解析返回 ok=false。
func EncodeMajorMinor(version string) (int, bool) {
	m := regexp.MustCompile(`^v?(\d+)\.(\d+)`).FindStringSubmatch(version)
	if m == nil {
		return 0, false
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	return major*1000 + minor, true
}

// SameMajorMinor：任一无法解析均为 false（失败安全）。
func SameMajorMinor(a, b string) bool {
	ea, oka := EncodeMajorMinor(a)
	eb, okb := EncodeMajorMinor(b)
	return oka && okb && ea == eb
}
