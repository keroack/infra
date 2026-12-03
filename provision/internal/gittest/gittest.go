// Package gittest is imported, for its side effect, by every package whose tests run Git in
// fixture repositories: their Git starts no auto maintenance, whose detached run would outlive
// the test, repacking objects in a directory the test then removes.
package gittest

import "os"

func init() {
	for name, value := range map[string]string{
		"GIT_CONFIG_COUNT": "2",
		"GIT_CONFIG_KEY_0": "maintenance.auto", "GIT_CONFIG_VALUE_0": "false",
		"GIT_CONFIG_KEY_1": "gc.auto", "GIT_CONFIG_VALUE_1": "0",
	} {
		if err := os.Setenv(name, value); err != nil {
			panic(err)
		}
	}
}
