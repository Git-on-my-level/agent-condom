package main

import (
	"runtime/debug"
	"testing"
)

func TestResolveVersion(t *testing.T) {
	vcs := func(rev, modified string) *debug.BuildInfo {
		return &debug.BuildInfo{Settings: []debug.BuildSetting{
			{Key: "vcs.revision", Value: rev}, {Key: "vcs.modified", Value: modified},
		}}
	}
	cases := []struct {
		name, stamped string
		info          *debug.BuildInfo
		ok            bool
		want          string
	}{
		{"linker stamp wins", "v0.4.0-3-gabc", vcs("0123456789abcdef", "false"), true, "v0.4.0-3-gabc"},
		{"dev uses vcs revision", "dev", vcs("0123456789abcdef0123", "false"), true, "dev+0123456789ab"},
		{"dirty tree is marked", "dev", vcs("0123456789abcdef0123", "true"), true, "dev+0123456789ab-dirty"},
		{"module version without vcs", "dev", &debug.BuildInfo{Main: debug.Module{Version: "v0.5.0"}}, true, "v0.5.0"},
		{"nothing known stays dev", "dev", &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}}, true, "dev"},
		{"no build info", "dev", nil, false, "dev"},
	}
	for _, tc := range cases {
		if got := resolveVersion(tc.stamped, tc.info, tc.ok); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}
