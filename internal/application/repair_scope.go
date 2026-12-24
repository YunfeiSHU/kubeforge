package application

import (
	"fmt"
	"reflect"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"
)

// Compare server-normalized snapshots so omitted defaults and SSA ownership
// changes do not obscure unrelated mutations in a proposed repair.
func checkRepairScope(before, after string) error {
	var old, next map[string]any
	if yaml.Unmarshal([]byte(before), &old) != nil || yaml.Unmarshal([]byte(after), &next) != nil {
		return fmt.Errorf("cannot inspect deployment diff")
	}
	containers := func(doc map[string]any) []any {
		v, _, _ := unstructured.NestedFieldNoCopy(doc, "spec", "template", "spec", "containers")
		list, _ := v.([]any)
		return list
	}
	a, b := containers(old), containers(next)
	if len(a) == 0 || len(a) != len(b) {
		return fmt.Errorf("preserve deployment containers during incident repair")
	}
	changes := 0
	for i := range a {
		x, _ := a[i].(map[string]any)
		y, _ := b[i].(map[string]any)
		if x["name"] == nil || x["name"] != y["name"] {
			return fmt.Errorf("preserve container names and order")
		}
		if x["image"] != y["image"] {
			changes++
			y["image"] = x["image"]
		}
		memoryChanged := false
		for _, key := range []string{"limits", "requests"} {
			path := []string{"resources", key, "memory"}
			prev, exists, _ := unstructured.NestedString(x, path...)
			curr, _, _ := unstructured.NestedString(y, path...)
			if prev == curr {
				continue
			}
			memoryChanged = true
			if exists {
				if err := unstructured.SetNestedField(y, prev, path...); err != nil {
					return err
				}
			} else {
				unstructured.RemoveNestedField(y, path...)
			}
		}
		if memoryChanged {
			changes++
		}
	}
	if changes > 1 || changes == 1 && !reflect.DeepEqual(old, next) {
		return fmt.Errorf("change only one container image OR its memory request/limit per repair; preserve labels, securityContext, command, CPU and all other fields")
	}
	return nil
}
