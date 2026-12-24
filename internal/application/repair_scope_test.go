package application

import (
	"strings"
	"testing"
)

func TestRepairScope(t *testing.T) {
	const base = "spec: {template: {spec: {containers: [{name: app, image: old, resources: {limits: {memory: 16Mi}}}]}}}"
	image := strings.Replace(base, "old", "new", 1)
	memory := strings.Replace(base, "16Mi", "192Mi", 1)
	for _, v := range []string{image, memory} {
		if err := checkRepairScope(base, v); err != nil {
			t.Fatal(err)
		}
		for _, extra := range []string{"securityContext: {readOnlyRootFilesystem: true}", "command: [sleep]"} {
			if checkRepairScope(base, strings.Replace(v, "name: app", "name: app, "+extra, 1)) == nil {
				t.Fatal(extra)
			}
		}
		if checkRepairScope(base, "metadata: {labels: {extra: test}}\n"+v) == nil {
			t.Fatal("label mutation")
		}
	}
	if checkRepairScope(image, memory) == nil {
		t.Fatal("mixed repairs")
	}
}
