package plexon

import (
	"runtime/debug"
	"testing"
)

func TestVersionComesFromTheBuild(t *testing.T) {
	other := &debug.Module{Path: "github.com/kataras/httpclient", Version: "v0.2.1"}
	for name, tc := range map[string]struct {
		deps []*debug.Module
		want string
	}{
		"a tagged dependency":       {[]*debug.Module{other, {Path: modulePath, Version: "v0.0.2"}}, "v0.0.2"},
		"replaced by a local copy":  {[]*debug.Module{{Path: modulePath, Version: "v0.0.2", Replace: &debug.Module{Path: "../plexon-go"}}}, "dev"},
		"a build that does not say": {[]*debug.Module{{Path: modulePath, Version: "(devel)"}}, "dev"},
		"not a dependency":          {[]*debug.Module{other}, "dev"},
	} {
		if got := versionFrom(tc.deps); got != tc.want {
			t.Errorf("%s: got %q, want %q", name, got, tc.want)
		}
	}
}
