package main

import (
	"strings"
	"testing"
	"time"

	"github.com/CreativeBeastDesign/pokkum/internal/core"
	"github.com/CreativeBeastDesign/pokkum/internal/ports"
)

// TestDecideScanReuse pins the policy table: push never reuses, --rescan
// wins, --reuse-scan / POKKUM_REUSE_SCAN reuse silently, only an interactive
// terminal is asked, and everything else (CI, agents, pipes) scans fresh.
func TestDecideScanReuse(t *testing.T) {
	for _, tc := range []struct {
		name        string
		flags       buildFlags
		env         string
		mode        core.OutputMode
		format      ports.OutputFormat
		interactive bool
		want        core.ScanReuseMode
	}{
		{"push never, even with --reuse-scan", buildFlags{reuseScan: true}, "1", core.OutputPush, "", true, core.ScanReuseNever},
		{"rescan beats env", buildFlags{rescan: true}, "1", core.OutputLocal, "", true, core.ScanReuseNever},
		{"--reuse-scan", buildFlags{reuseScan: true}, "", core.OutputLocal, "", false, core.ScanReuseAllow},
		{"POKKUM_REUSE_SCAN=1", buildFlags{}, "1", core.OutputTarball, "", false, core.ScanReuseAllow},
		{"tty asks", buildFlags{}, "", core.OutputLocal, "", true, core.ScanReuseAsk},
		{"tty but JSON output", buildFlags{}, "", core.OutputLocal, ports.FormatJSON, true, core.ScanReuseNever},
		{"non-tty scans fresh", buildFlags{}, "", core.OutputLocal, "", false, core.ScanReuseNever},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("POKKUM_REUSE_SCAN", tc.env)
			flags := tc.flags
			got, confirm := decideScanReuse(&flags, tc.mode, tc.format, tc.interactive, strings.NewReader(""), &strings.Builder{})
			if got != tc.want {
				t.Errorf("mode = %q, want %q", got, tc.want)
			}
			if (got == core.ScanReuseAsk) != (confirm != nil) {
				t.Errorf("confirm callback presence %v does not match mode %q", confirm != nil, got)
			}
		})
	}
}

// TestPromptScanReuse: Enter and y mean yes (the default), anything else and
// EOF mean no, and the question names the age and summary.
func TestPromptScanReuse(t *testing.T) {
	offer := core.ScanReuseOffer{Age: 3*time.Hour + 12*time.Minute, Summary: "4 vulnerabilities"}
	for in, want := range map[string]bool{"\n": true, "y\n": true, "YES\n": true, "n\n": false, "nope\n": false, "": false} {
		var out strings.Builder
		if got := promptScanReuse(strings.NewReader(in), &out, offer); got != want {
			t.Errorf("answer %q: got %v, want %v", in, got, want)
		}
		if !strings.Contains(out.String(), "Base image unchanged since its scan 3h12m ago (4 vulnerabilities). Reuse that result? [Y/n]") {
			t.Errorf("prompt = %q", out.String())
		}
	}
}

// TestResolveFailOnUnfixed: flag > env > config, and an explicit env "0"
// overrides a config true.
func TestResolveFailOnUnfixed(t *testing.T) {
	yes, no := true, false
	cfg := func(v *bool) *ports.ProjectConfig {
		c := &ports.ProjectConfig{}
		c.Security.FailOnUnfixed = v
		return c
	}
	t.Setenv("POKKUM_FAIL_ON_UNFIXED", "")
	if resolveFailOnUnfixed(false, nil) {
		t.Error("default must be false (fixable-only)")
	}
	if !resolveFailOnUnfixed(true, cfg(&no)) {
		t.Error("the flag must turn it on")
	}
	if !resolveFailOnUnfixed(false, cfg(&yes)) {
		t.Error("security.fail_on_unfixed: true must turn it on")
	}
	t.Setenv("POKKUM_FAIL_ON_UNFIXED", "1")
	if !resolveFailOnUnfixed(false, nil) {
		t.Error("POKKUM_FAIL_ON_UNFIXED=1 must turn it on")
	}
	t.Setenv("POKKUM_FAIL_ON_UNFIXED", "0")
	if resolveFailOnUnfixed(false, cfg(&yes)) {
		t.Error("POKKUM_FAIL_ON_UNFIXED=0 must override the config")
	}
}
