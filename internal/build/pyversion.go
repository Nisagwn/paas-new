package build

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// pythonVersions are the versions tried against requires-python: the default,
// then newer ones from the closest up, then older ones. 3.10 and older get no
// more security fixes and only serve projects that allow nothing else.
var pythonVersions = []string{defaultPythonVersion, "3.13", "3.14", "3.15", "3.11", "3.10", "3.9", "3.8"}

var (
	requiresPython   = regexp.MustCompile(`(?m)^\s*requires-python\s*=\s*["']([^"'\n]+)["']`)
	poetryDeps       = regexp.MustCompile(`(?ms)^\s*\[tool\.poetry\.dependencies\](.*?)(?:^\s*\[|\z)`)
	poetryPython     = regexp.MustCompile(`(?m)^\s*python\s*=\s*["']([^"'\n]+)["']`)
	versionSpecifier = regexp.MustCompile(`^(===|==|~=|!=|>=|<=|>|<|\^|~|=)?\s*v?(\d+(?:\.\d+)*)(\.\*)?$`)
)

// pythonVersion is the version a file pins, else one that satisfies
// requires-python (or Poetry's python dependency), else the default.
func pythonVersion(dir string) (string, error) {
	for _, f := range []string{".python-version", "runtime.txt"} {
		if b, err := readFile(dir, f); err == nil {
			if m := pythonVersionRe.FindStringSubmatch(string(b)); m != nil {
				return m[1], nil
			}
		}
	}
	project, _ := readFile(dir, "pyproject.toml")
	m := requiresPython.FindSubmatch(project)
	if m == nil {
		if deps := poetryDeps.FindSubmatch(project); deps != nil {
			m = poetryPython.FindSubmatch(deps[1])
		}
	}
	if m == nil {
		return defaultPythonVersion, nil
	}
	for _, v := range pythonVersions {
		ok, err := pythonAllows(string(m[1]), v)
		if err != nil {
			return "", fmt.Errorf("pyproject.toml: %w; add a .python-version file", err)
		}
		if ok {
			return v, nil
		}
	}
	return "", fmt.Errorf("pyproject.toml requires Python %q, which none of the supported versions satisfies", m[1])
}

// pythonAllows reports whether the image of version ("3.12") satisfies spec, a
// PEP 440 specifier set or a Poetry constraint. The image has the latest patch
// release, so 3.12 counts as 3.12.<any large number>; exact patch versions
// (==3.12.4) are matched by their minor version.
func pythonAllows(spec, version string) (bool, error) {
	have := append(versionParts(version), 1<<20)
	for _, alternative := range strings.Split(spec, "||") {
		all := true
		for _, s := range strings.FieldsFunc(alternative, func(r rune) bool { return r == ',' }) {
			s = strings.TrimSpace(s)
			if s == "" || s == "*" {
				continue
			}
			m := versionSpecifier.FindStringSubmatch(s)
			if m == nil {
				return false, fmt.Errorf("cannot read the Python version requirement %q", spec)
			}
			all = all && specifierAllows(m[1], versionParts(m[2]), have)
		}
		if all {
			return true, nil
		}
	}
	return false, nil
}

func specifierAllows(op string, want, have []int) bool {
	c := compareVersions(have, want)
	switch op {
	case ">=":
		return c >= 0
	case ">":
		// ">3.12" excludes only 3.12.0.
		return c > 0
	case "<=":
		return c <= 0
	case "<":
		return c < 0
	case "!=":
		return len(want) > 2 || !hasPrefix(have, want)
	case "^":
		return c >= 0 && have[0] == want[0]
	case "~=":
		return c >= 0 && hasPrefix(have, want[:len(want)-1])
	case "~":
		return c >= 0 && hasPrefix(have, want)
	}
	return hasPrefix(have, want) // ==, ===, = or a bare version
}

// hasPrefix compares the major and minor version, as far as want names them.
func hasPrefix(have, want []int) bool {
	want = want[:min(len(want), 2)]
	return compareVersions(have[:len(want)], want) == 0
}

func versionParts(v string) []int {
	var parts []int
	for _, p := range strings.Split(v, ".") {
		n, _ := strconv.Atoi(p)
		parts = append(parts, n)
	}
	return parts
}

// compareVersions compares part by part; missing parts are 0.
func compareVersions(a, b []int) int {
	for i := 0; i < max(len(a), len(b)); i++ {
		var x, y int
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}
