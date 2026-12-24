package manifest

import (
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"
)

// CheckTarget requires exactly one explicit object. Namespace may be defaulted only from the approved run.
func CheckTarget(raw, namespace, kind, name string) error {
	docs, err := SplitYAMLDocuments(raw)
	if err != nil || len(docs) != 1 || namespace == "" || name == "" || kind == "" {
		return fmt.Errorf("one named target and namespace required")
	}
	var obj unstructured.Unstructured
	if err := yaml.UnmarshalStrict([]byte(docs[0]), &obj.Object); err != nil {
		return err
	}
	if obj.GetName() != name || !strings.EqualFold(obj.GetKind(), kind) || obj.GetAPIVersion() == "" || (obj.GetNamespace() != "" && obj.GetNamespace() != namespace) {
		return fmt.Errorf("manifest differs from approved target %s/%s/%s", namespace, kind, name)
	}
	return nil
}
