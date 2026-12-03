//go:build !linux && !darwin && !windows

package sccache

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func TestHeavyRootRegistryUnsupportedOperations(t *testing.T) {
	for _, operation := range []string{"RegisterRoots", "SnapshotRoots"} {
		method := reflect.ValueOf(cacheContext()).MethodByName(operation)
		if !method.IsValid() {
			t.Fatalf("Context lacks protected %s", operation)
		}
		policy := reflect.New(method.Type().In(1)).Elem()
		result := method.Call([]reflect.Value{reflect.ValueOf(context.Background()), policy, reflect.ValueOf([]string(nil))})
		if !result[0].IsNil() || result[1].IsNil() || !errors.Is(result[1].Interface().(error), errUnqualified) {
			t.Fatalf("unsupported %s did not refuse", operation)
		}
	}
}
