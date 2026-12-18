package handlers

import (
	"reflect"
	"testing"
)

func TestMergeRuntimeNullRemovesVolumes(t *testing.T) {
	existing := map[string]interface{}{
		"port":    int64(3000),
		"env":     []interface{}{map[string]interface{}{"name": "A", "value": "1"}},
		"volumes": []interface{}{map[string]interface{}{"name": "data", "mountPath": "/data"}},
	}
	got := mergeRuntime(existing, map[string]interface{}{"port": float64(8080), "volumes": nil})

	if _, ok := got["volumes"]; ok {
		t.Fatalf("volumes kept after an explicit null: %v", got["volumes"])
	}
	if got["port"] != float64(8080) {
		t.Errorf("port = %v, want 8080", got["port"])
	}
	if !reflect.DeepEqual(got["env"], existing["env"]) {
		t.Errorf("env not preserved: %v", got["env"])
	}
}

func TestMergeRuntimeOmittedFieldIsKept(t *testing.T) {
	vols := []interface{}{map[string]interface{}{"name": "data", "mountPath": "/data"}}
	got := mergeRuntime(map[string]interface{}{"volumes": vols}, map[string]interface{}{"port": float64(80)})
	if !reflect.DeepEqual(got["volumes"], vols) {
		t.Errorf("volumes = %v, want the stored list", got["volumes"])
	}
}

func TestMergeRuntimeDoesNotModifyStoredMap(t *testing.T) {
	existing := map[string]interface{}{"command": []interface{}{"run"}}
	mergeRuntime(existing, map[string]interface{}{"command": nil})
	if _, ok := existing["command"]; !ok {
		t.Error("stored runtime was modified")
	}
}
