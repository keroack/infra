package catalog

import "testing"

func TestGeneratedCachesRequireDeclaredSDKOwner(t *testing.T) {
	for _, tc := range []struct {
		pkg, unit string
		policies  []GeneratedCachePolicy
		valid     bool
	}{
		{"flutter", "flutter", []GeneratedCachePolicy{CacheFlutterBin}, true},
		{"python", "python", []GeneratedCachePolicy{CachePythonBytecode}, true},
		{"chrome", "chrome", []GeneratedCachePolicy{CacheChromeExtensions}, true},
		{"flutter", "flutter", []GeneratedCachePolicy{CacheChromeExtensions}, false},
		{"rust", "rustup", nil, true},
		{"rust", "rustup", []GeneratedCachePolicy{CacheFlutterBin}, false},
		{"flutter", "cargo", []GeneratedCachePolicy{CacheFlutterBin}, false},
		{"flutter", "flutter", []GeneratedCachePolicy{"all-files"}, false},
		{"flutter", "flutter", []GeneratedCachePolicy{CacheFlutterBin, CacheFlutterBin}, false},
	} {
		if got := ValidGeneratedCaches(tc.pkg, tc.unit, tc.policies); got != tc.valid {
			t.Errorf("%s/%s %v: got %v", tc.pkg, tc.unit, tc.policies, got)
		}
	}
	cat := loadRepoCatalog(t)
	for _, id := range []string{"flutter", "python", "chrome"} {
		pkg := cat.Packages[id]
		if len(pkg.GeneratedCaches) != 1 || !pkg.ValidRuntimePolicy("linux-x64") {
			t.Fatalf("missing SDK cache policy: %s", id)
		}
		pkg.GeneratedCaches = []GeneratedCachePolicy{"all-files"}
		cat.Packages[id] = pkg
		if pkg.ValidRuntimePolicy("linux-x64") || cat.validate() == nil {
			t.Fatalf("invalid SDK cache policy accepted: %s", id)
		}
		cat = loadRepoCatalog(t)
	}
}
