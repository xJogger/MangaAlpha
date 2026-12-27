package buildinfo

import "testing"

func TestIsOfficialReleaseVersion(t *testing.T) {
	cases := []struct {
		ver  string
		want bool
	}{
		{"v3.4.0", true},
		{"V3.4.0", true},
		{"v3.5.0", true},
		{"3.5.0", true},
		{"v0.1.0", true},
		{"vV4.10.0", false},
		{"Vv4.10.0", false},
		{"vv4.10.0", false},
		{"VV4.10.0", false},
		{"v3.5.0-local-preview.1", false},
		{"v3.5.0-preview+abc123", false},
		{"v3.5.0-dev", false},
		{"v3.5.0+dirty", false},
		{"v03.4.0", false},
		{"v3.4", false},
		{"dev", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := IsOfficialReleaseVersion(tc.ver); got != tc.want {
			t.Fatalf("IsOfficialReleaseVersion(%q) = %v, want %v", tc.ver, got, tc.want)
		}
	}
}

func TestCodenameForVersionRejectsDoublePrefix(t *testing.T) {
	if name, quote := CodenameForVersion("vV4.10.0"); name != "" || quote != "" {
		t.Fatalf("CodenameForVersion(vV4.10.0) = (%q, %q), want empty", name, quote)
	}
	if name, quote := CodenameForVersion("Vv3.5.0"); name != "" || quote != "" {
		t.Fatalf("CodenameForVersion(Vv3.5.0) = (%q, %q), want empty", name, quote)
	}
	if name, _ := CodenameForVersion("V4.10.0"); name != Codename {
		t.Fatalf("CodenameForVersion(V4.10.0) = %q, want %q", name, Codename)
	}
	if name, _ := CodenameForVersion("v4.10.0"); name != Codename {
		t.Fatalf("CodenameForVersion(v4.10.0) = %q, want %q", name, Codename)
	}
}
