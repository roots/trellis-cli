package engine

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

const maxDiffBytes = 256 << 10

// UnifiedDiff returns a compact unified diff between oldData and newData for
// non-sensitive UTF-8 text files. Returns "" if inputs are binary, identical,
// or exceed maxDiffBytes.
func UnifiedDiff(filePath string, oldData, newData []byte) string {
	if len(oldData) > maxDiffBytes || len(newData) > maxDiffBytes {
		return ""
	}
	if !utf8.Valid(oldData) || !utf8.Valid(newData) {
		return ""
	}
	if string(oldData) == string(newData) {
		return ""
	}
	a := splitLines(string(oldData))
	b := splitLines(string(newData))
	ops := diffLines(a, b)
	if len(ops) == 0 {
		return ""
	}
	var out strings.Builder
	fmt.Fprintf(&out, "--- a%s\n+++ b%s\n", filePath, filePath)
	const ctx = 3
	type hunk struct{ start, end int }
	var hunks []hunk
	for i, op := range ops {
		if op.kind == '=' {
			continue
		}
		s := max(0, i-ctx)
		e := min(len(ops), i+ctx+1)
		if len(hunks) > 0 && s <= hunks[len(hunks)-1].end {
			hunks[len(hunks)-1].end = e
		} else {
			hunks = append(hunks, hunk{s, e})
		}
	}
	for _, h := range hunks {
		aStart, bStart := 1, 1
		for i := 0; i < h.start; i++ {
			if ops[i].kind != '+' {
				aStart++
			}
			if ops[i].kind != '-' {
				bStart++
			}
		}
		aCount, bCount := 0, 0
		for i := h.start; i < h.end; i++ {
			if ops[i].kind != '+' {
				aCount++
			}
			if ops[i].kind != '-' {
				bCount++
			}
		}
		fmt.Fprintf(&out, "@@ -%d,%d +%d,%d @@\n", aStart, aCount, bStart, bCount)
		for i := h.start; i < h.end; i++ {
			switch ops[i].kind {
			case '=':
				out.WriteByte(' ')
			case '-':
				out.WriteByte('-')
			case '+':
				out.WriteByte('+')
			}
			out.WriteString(ops[i].line)
			out.WriteByte('\n')
		}
	}
	return out.String()
}

type lineOp struct {
	kind byte // '=', '-', '+'
	line string
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	s = strings.TrimSuffix(s, "\n")
	return strings.Split(s, "\n")
}

// diffLines computes a minimal LCS edit script for small/medium text configs.
func diffLines(a, b []string) []lineOp {
	n, m := len(a), len(b)
	// Trim common prefix/suffix first to keep DP small on large files.
	pre := 0
	for pre < n && pre < m && a[pre] == b[pre] {
		pre++
	}
	suf := 0
	for suf < n-pre && suf < m-pre && a[n-1-suf] == b[m-1-suf] {
		suf++
	}
	ma, mb := a[pre:n-suf], b[pre:m-suf]
	var ops []lineOp
	for i := 0; i < pre; i++ {
		ops = append(ops, lineOp{'=', a[i]})
	}
	if len(ma)*len(mb) > 2_000_000 {
		// Fallback for huge changed blocks: replace whole block cleanly.
		for _, l := range ma {
			ops = append(ops, lineOp{'-', l})
		}
		for _, l := range mb {
			ops = append(ops, lineOp{'+', l})
		}
	} else {
		ops = append(ops, lcsDiff(ma, mb)...)
	}
	for i := n - suf; i < n; i++ {
		ops = append(ops, lineOp{'=', a[i]})
	}
	return ops
}

func lcsDiff(a, b []string) []lineOp {
	n, m := len(a), len(b)
	dp := make([][]int, n+1)
	for i := range dp {
		dp[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}
	var ops []lineOp
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case a[i] == b[j]:
			ops = append(ops, lineOp{'=', a[i]})
			i++
			j++
		case dp[i+1][j] >= dp[i][j+1]:
			ops = append(ops, lineOp{'-', a[i]})
			i++
		default:
			ops = append(ops, lineOp{'+', b[j]})
			j++
		}
	}
	for ; i < n; i++ {
		ops = append(ops, lineOp{'-', a[i]})
	}
	for ; j < m; j++ {
		ops = append(ops, lineOp{'+', b[j]})
	}
	return ops
}
