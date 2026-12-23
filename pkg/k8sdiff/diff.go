package k8sdiff

import (
	"github.com/pmezard/go-difflib/difflib"
)

// Unified computes a unified diff between two YAML/text documents.
func Unified(oldLabel, newLabel, oldText, newText string) (string, error) {
	diff := difflib.UnifiedDiff{
		A:        difflib.SplitLines(oldText),
		B:        difflib.SplitLines(newText),
		FromFile: oldLabel,
		ToFile:   newLabel,
		Context:  3,
	}
	return difflib.GetUnifiedDiffString(diff)
}
