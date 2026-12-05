package fnmatch

import "testing"

// 期望值全部由 CPython 3.12 的 fnmatch.fnmatchcase 实测得到
// （python3 -c "from fnmatch import fnmatchcase as f; print(f(name, pat))"）。
func TestMatchCase(t *testing.T) {
	cases := []struct {
		name    string
		pattern string
		want    bool
	}{
		// 基础通配
		{"curl/8.0", "curl/*", true},
		{"curl/8.0", "Curl/*", false},
		{"python-requests/2.31", "python-requests/*", true},
		{"abc", "a?c", true},
		{"abc", "abc", true},
		{"abc", "abd", false},
		// 字符类：! 取反
		{"abc", "a[bd]c", true},
		{"abc", "a[!bd]c", false},
		{"abc", "a[!x]c", true},
		// 字符类：^ 不是取反（Python 只认 !），而是被转义成普通字符
		{"abc", "a[^bd]c", true},
		{"a^c", "a[^b]c", true},
		// ] 紧跟 [ 或 [! 时按字面处理
		{"a]c", "a[]]c", true},
		{"abc", "a[]b]c", true},
		// 区间与尾随 -
		{"axc", "a[x-]c", true},
		{"a-c", "a[x-]c", true},
		{"abc", "a[b-a]c", false}, // 空区间：Python 删掉后该分支永不匹配
		// 正则元字符按字面处理
		{"a.c", "a.c", true},
		{"abc", "a.c", false},
		{"a+bc", "a+bc", true},
		{"(x)", "(x)", true},
		// 未闭合的 [
		{"abc", "[", false},
		{"abc", "a[", false},
		{"[", "[", true}, // 未闭合的 [ 退化为字面字符
		// 连续 * 合并、跨 / 与换行（(?s) 语义）
		{"abc", "*c", true},
		{"abc", "a**c", true},
		{"a/c", "a*c", true},
		{"a\nc", "a*c", true},
		{"a\nc", "a?c", true},
		// 空模式
		{"", "", true},
		{"a", "", false},
	}
	for _, tc := range cases {
		if got := MatchCase(tc.name, tc.pattern); got != tc.want {
			t.Errorf("MatchCase(%q, %q) = %v, want %v", tc.name, tc.pattern, got, tc.want)
		}
	}
}

// TestMatchCaseInvalidPattern：非法正则不应 panic（配置里的模式可能不合法）。
func TestMatchCaseInvalidPattern(t *testing.T) {
	if MatchCase("abc", "[z-a]") {
		t.Fatal("invalid range should never match")
	}
}

// TestMatchCaseCaches：同一模式重复调用复用已编译的正则。
func TestMatchCaseCaches(t *testing.T) {
	first := regexpFor("cache-*")
	for i := 0; i < 3; i++ {
		if regexpFor("cache-*") != first {
			t.Fatal("pattern should be cached")
		}
	}
}
